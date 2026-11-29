// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"regexp"
	"testing"

	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
)

// The acceptance tests, against muster dev: the Destination's channel is ch-alerts of the team team-dev of the fake
// Mattermost servers, whose second bot is a member of it.

const (
	mattermostDestinationResource = "muster_mattermost_destination.this"
	fakeMattermostTeam            = "team-dev"
	fakeMattermostChannel         = "ch-alerts"
)

// mattermostDestinationConfig is a Mattermost Destination on a muster_mattermost_connection of the second fake
// Mattermost server and its second bot.
func mattermostDestinationConfig(name, body string) string {
	return mattermostConfig(name+"-bot", fmt.Sprintf("  bot_token = %q\n", mattermostTokenB)) + fmt.Sprintf(`
resource "muster_mattermost_destination" "this" {
  name          = %q
  connection_id = muster_mattermost_connection.this.id
  team_id       = %q
  channel_id    = %q
%s
}
`, name, fakeMattermostTeam, fakeMattermostChannel, body)
}

// mentionEntries is the Mention entries of the story: everyone in the chat for ack_timeout, the User user for
// storm_started.
func mentionEntries(user string) string {
	return fmt.Sprintf(`
  mention_entries = [
    { target = { kind = "everyone", everyone = "channel" }, events = ["ack_timeout"] },
    { target = { kind = "user", user_id = %q }, events = ["storm_started"] },
  ]
`, user)
}

// TestAccMattermostDestination_basic: a Mattermost Destination on a muster_mattermost_connection and the channel
// ch-alerts is created with its Mention entries, button set and limiter, updated with an owning Team, and returns to
// the defaults, each write marked managed_by terraform; each second plan shows no change, and the read-only fields
// are not attributes (C-33.FR-5, FR-7, FR-13, FR-19).
func TestAccMattermostDestination_basic(t *testing.T) {
	c := accTest(t)
	user, team := createUser(t, c, "tf-acc"), createTeam(t, c)
	name := "tf-acc-" + randomString(8)
	var id, connection string
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: mattermostDestinationConfig(name, mentionEntries(user)+`
  buttons = { source = "own", items = [{ button = "acknowledge" }, { button = "resolve" }] }
  limiter = { limit = 3, per_seconds = 1 }
`),
				Check: helperresource.ComposeTestCheckFunc(
					captureID(mattermostDestinationResource, &id), captureID(mattermostResource, &connection),
					checkDestination(t, c, &id, func(d map[string]any) error {
						if d["type"] != "mattermost" || d["name"] != name || d["connection_id"] != connection ||
							d["team_id"] != fakeMattermostTeam || d["channel_id"] != fakeMattermostChannel ||
							d["managed_by"] != "terraform" || limiterText(d) != "3/1" ||
							buttonsText(d) != "own acknowledge resolve" || mentionsText(d) !=
							"everyone:channel[ack_timeout] user:"+user+"[storm_started]" || owningTeam(d) != "" {
							return fmt.Errorf("Destination %v", d)
						}
						return nil
					}),
					noAttributes(mattermostDestinationResource, "mentions", "health", "mention_warnings", "routes",
						"teams", "type", "managed_by", "owning_team", "team_name", "channel_name"),
				),
			},
			{
				Config: mattermostDestinationConfig(name+"-b", fmt.Sprintf(`
  owning_team_id  = %q
  mention_entries = [{ target = { kind = "user", user_id = %q } }]
`, team, user)),
				Check: checkDestination(t, c, &id, func(d map[string]any) error {
					if d["name"] != name+"-b" || owningTeam(d) != team || mentionsText(d) != "user:"+user+"[all]" ||
						buttonsText(d) != "organization" || limiterText(d) != "5/1" || d["managed_by"] != "terraform" {
						return fmt.Errorf("Destination %v", d)
					}
					return nil
				}),
			},
			{
				Config: mattermostDestinationConfig(name, ""),
				Check: checkDestination(t, c, &id, func(d map[string]any) error {
					if mentionsText(d) != "" || owningTeam(d) != "" || buttonsText(d) != "organization" {
						return fmt.Errorf("Destination %v after the defaults", d)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccMattermostDestination_drift: a name, Mention entries, a button set, a limiter and an owning Team changed
// through the API show in the next plan, and the apply undoes them (C-33.FR-7, AC-5).
func TestAccMattermostDestination_drift(t *testing.T) {
	c := accTest(t)
	user, team := createUser(t, c, "tf-acc"), createTeam(t, c)
	name := "tf-acc-" + randomString(8)
	var id string
	config := mattermostDestinationConfig(name, mentionEntries(user))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(mattermostDestinationResource, &id)},
			{
				PreConfig: func() {
					changeDestination(t, c, id, func(in map[string]any) {
						in["name"] = name + "-by-hand"
						in["mention_entries"] = []any{}
						in["buttons"] = map[string]any{"source": "own", "items": []any{map[string]any{"button": "resolve"}}}
						in["limiter"] = map[string]any{"limit": 7, "per_seconds": 1}
						in["owning_team_id"] = team
					})
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(mattermostDestinationResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue(mattermostDestinationResource, tfjsonpath.New("name"),
						knownvalue.StringExact(name)),
					plancheck.ExpectKnownValue(mattermostDestinationResource, tfjsonpath.New("owning_team_id"),
						knownvalue.Null()),
					plancheck.ExpectKnownValue(mattermostDestinationResource, tfjsonpath.New("mention_entries"),
						knownvalue.ListSizeExact(2)),
				}},
				Check: checkDestination(t, c, &id, func(d map[string]any) error {
					if d["name"] != name || mentionsText(d) != "everyone:channel[ack_timeout] user:"+user+
						"[storm_started]" || buttonsText(d) != "organization" || limiterText(d) != "5/1" ||
						owningTeam(d) != "" {
						return fmt.Errorf("Destination %v after the apply", d)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccMattermostDestination_import: a Destination on the demo Connection "Example Mattermost", imported by its
// public_id, plans without changes; the id of a Destination of another type fails the import, naming its type
// (C-33.FR-9, AC-7).
func TestAccMattermostDestination_import(t *testing.T) {
	c := accTest(t)
	user, team := createUser(t, c, "tf-acc"), createTeam(t, c)
	hook := createWebhookDestination(t, c)
	var id string
	config := destinationConfig("mattermost", "Example Mattermost", "tf-acc-"+randomString(8), fmt.Sprintf(`
  team_id        = %q
  channel_id     = %q
  owning_team_id = %q
  buttons        = { source = "own", items = [{ button = "snooze", snooze_seconds = 3600 }] }
%s`, fakeMattermostTeam, fakeMattermostChannel, team, mentionEntries(user)))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(mattermostDestinationResource, &id)},
			{
				Config: config, ResourceName: mattermostDestinationResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID,
			},
			{Config: config, ResourceName: mattermostDestinationResource, ImportState: true, ImportStateVerify: true},
			{
				Config: config, ResourceName: mattermostDestinationResource, ImportState: true, ImportStateId: hook,
				ExpectError: regexp.MustCompile(`(?s)is not a Mattermost Destination.*"webhook".*muster_webhook_destination`),
			},
		},
	})
}
