// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"strings"
	"testing"

	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
)

const teamDestinationsResource = "muster_team_destinations.this"

// teamDestinationsConfig is a Team, two Mattermost Destinations of the demo Connection on channels of the fake
// server, a and b, and the Team's list with entries, none for "". Each Destination names the Team in a Mention entry,
// owner is the owning_team_id of a, and team the expression of the Team's id in the list and the Mention entries.
func teamDestinationsConfig(name, slug, owner, team, entries string) string {
	destination := func(key, channel, owning string) string {
		return fmt.Sprintf(`
resource "muster_mattermost_destination" %q {
  name            = "%s-%s"
  connection_id   = data.muster_connection.mm.id
  team_id         = %q
  channel_id      = %q
  owning_team_id  = %s
  mention_entries = [{ target = { kind = "team", team_id = %s } }]
}
`, key, slug, key, fakeMattermostTeam, channel, owning, team)
	}
	config := acctest.ProviderConfig + `
data "muster_connection" "mm" {
  name = "Example Mattermost"
}
` + teamHCL(name, slug, "") + destination("a", "ch-payments-critical", owner) +
		destination("b", "ch-payments-notice", "null")
	if entries == "" {
		return config
	}
	return config + fmt.Sprintf(`
resource "muster_team_destinations" "this" {
  team_id = %s
  entries = %s
}
`, team, entries)
}

// destinationEntriesText is the Destination entries of a Team as read, such as "DS…:critical DS…:any", in the order
// of their ids.
func destinationEntriesText(team map[string]any) string {
	var out []string
	for _, e := range team["destination_entries"].([]any) {
		entry := e.(map[string]any)
		out = append(out, fmt.Sprintf("%v:%v", entry["destination_id"], entry["severity_condition"]))
	}
	return strings.Join(out, " ")
}

// sortedEntries is destinationEntriesText of the entries id:condition.
func sortedEntries(entries ...string) string {
	out := append([]string{}, entries...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return strings.Join(out, " ")
}

// TestAccTeamDestinations_basic: a Mattermost Destination owned by the Team and named in the Team's list with the
// condition critical applies in one apply without a cycle; a Destination entry added to the Team through the API shows
// in the next plan and the apply removes it; the Team renamed with its list changed in the same apply keeps both; and
// destroying the list empties it and leaves the Team (C-33.FR-8, FR-16, AC-11).
func TestAccTeamDestinations_basic(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team, a, b string
	deleteTeamLater(t, c, &team)
	owner, ref := "muster_team.this.id", "muster_team.this.id"
	critical := `[{ destination_id = muster_mattermost_destination.a.id, severity_condition = "critical" }]`
	both := `[
    { destination_id = muster_mattermost_destination.a.id, severity_condition = "critical" },
    { destination_id = muster_mattermost_destination.b.id },
  ]`
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &team),
		Steps: []helperresource.TestStep{
			{
				Config: teamDestinationsConfig("tf-acc "+slug, slug, owner, ref, critical),
				Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
					captureID("muster_mattermost_destination.a", &a), captureID("muster_mattermost_destination.b", &b),
					checkTeam(t, c, &team, func(read map[string]any) error {
						if destinationEntriesText(read) != a+":critical" || read["managed_by"] != "terraform" {
							return fmt.Errorf("Team %v", read)
						}
						return nil
					}),
					checkDestination(t, c, &a, func(d map[string]any) error {
						if owningTeam(d) != team || mentionsText(d) != "team:"+team+"[all]" {
							return fmt.Errorf("Destination %v", d)
						}
						return nil
					}),
					helperresource.TestCheckResourceAttrPair(teamDestinationsResource, "team_id", teamResource, "id"),
					helperresource.TestCheckResourceAttr(teamDestinationsResource, "entries.#", "1"),
					helperresource.TestCheckResourceAttrSet(teamDestinationsResource, "etag")),
			},
			{
				PreConfig: func() {
					changeTeam(t, c, team, func(in map[string]any) {
						in["destination_entries"] = []any{
							map[string]any{"destination_id": a, "severity_condition": "critical"},
							map[string]any{"destination_id": b, "severity_condition": "below_critical"}}
					})
				},
				Config: teamDestinationsConfig("tf-acc "+slug, slug, owner, ref, critical),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(teamDestinationsResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction(teamResource, plancheck.ResourceActionNoop),
				}},
				Check: checkTeam(t, c, &team, func(read map[string]any) error {
					if destinationEntriesText(read) != a+":critical" {
						return fmt.Errorf("Team %v after the apply", read)
					}
					return nil
				}),
			},
			{
				Config: teamDestinationsConfig("tf-acc renamed "+slug, slug, owner, ref, both),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(teamDestinationsResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction(teamResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkTeam(t, c, &team, func(read map[string]any) error {
					if read["name"] != "tf-acc renamed "+slug ||
						destinationEntriesText(read) != sortedEntries(a+":critical", b+":any") {
						return fmt.Errorf("Team %v after the rename", read)
					}
					return nil
				}),
			},
			{
				Config: teamDestinationsConfig("tf-acc renamed "+slug, slug, owner, ref, ""),
				Check: checkTeam(t, c, &team, func(read map[string]any) error {
					if read["name"] != "tf-acc renamed "+slug || destinationEntriesText(read) != "" {
						return fmt.Errorf("Team %v after the list's destroy", read)
					}
					return nil
				}),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(teamDestinationsResource, plancheck.ResourceActionDestroy),
					plancheck.ExpectResourceAction(teamResource, plancheck.ResourceActionNoop),
				}},
			},
		},
	})
}

// TestAccTeamDestinations_parallel: ten applies each rename the Team by muster_team and change its list by
// muster_team_destinations, with Terraform's and OpenTofu's default -parallelism of 10. The list names the Team
// through data.muster_team, so that the two resources do not depend on each other and are written at the same time:
// each holds the provider's lock of the Team and writes after its own fresh read, and both changes are kept every time
// (C-33.FR-8, FR-16, AC-11).
func TestAccTeamDestinations_parallel(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team, a, b string
	deleteTeamLater(t, c, &team)
	lists := []string{
		`[{ destination_id = muster_mattermost_destination.a.id, severity_condition = "critical" }]`,
		`[
    { destination_id = muster_mattermost_destination.a.id, severity_condition = "below_critical" },
    { destination_id = muster_mattermost_destination.b.id, severity_condition = "critical" },
  ]`,
	}
	steps := []helperresource.TestStep{{
		Config: teamDestinationsConfig("tf-acc "+slug, slug, "null", "muster_team.this.id", lists[0]),
		Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
			captureID("muster_mattermost_destination.a", &a), captureID("muster_mattermost_destination.b", &b)),
	}}
	bySlug := fmt.Sprintf("\ndata \"muster_team\" \"by_slug\" {\n  slug = %q\n}\n", slug)
	for i := 1; i <= 10; i++ {
		name := fmt.Sprintf("tf-acc %s %d", slug, i)
		steps = append(steps, helperresource.TestStep{
			Config: teamDestinationsConfig(name, slug, "null", "data.muster_team.by_slug.id", lists[i%2]) + bySlug,
			ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(teamResource, plancheck.ResourceActionUpdate),
				plancheck.ExpectResourceAction(teamDestinationsResource, plancheck.ResourceActionUpdate),
			}},
			Check: func(*terraform.State) error {
				read, _ := readTeam(t, c, team)
				want := sortedEntries(a + ":critical")
				if i%2 == 1 {
					want = sortedEntries(a+":below_critical", b+":critical")
				}
				if read["name"] != name || destinationEntriesText(read) != want {
					return fmt.Errorf("apply %d: Team %q with %s, want %q with %s", i, read["name"],
						destinationEntriesText(read), name, want)
				}
				return nil
			},
		})
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &team),
		Steps:                    steps,
	})
}

// TestAccTeamDestinations_import: imported by the Team's public_id, the list plans without changes (C-33.FR-9,
// AC-7).
func TestAccTeamDestinations_import(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team string
	deleteTeamLater(t, c, &team)
	config := teamDestinationsConfig("tf-acc "+slug, slug, "muster_team.this.id", "muster_team.this.id", `[
    { destination_id = muster_mattermost_destination.a.id, severity_condition = "critical" },
    { destination_id = muster_mattermost_destination.b.id, severity_condition = "below_critical" },
  ]`)
	teamID := func(*terraform.State) (string, error) { return team, nil }
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &team),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(teamResource, &team)},
			{Config: config, ResourceName: teamDestinationsResource, ImportState: true, ImportStateIdFunc: teamID,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: teamDestinationsResource, ImportState: true, ImportStateIdFunc: teamID,
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "team_id"},
		},
	})
}
