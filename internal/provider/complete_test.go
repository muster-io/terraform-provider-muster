// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/config"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/oapi-codegen/nullable"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// completeExample is the directory of the complete example, which the guides show.
const completeExample = "../../examples/complete"

// completeCollections are the API collections of the objects that the complete example creates, by resource type.
var completeCollections = map[string]string{
	"muster_message_profile": "message-profiles",
	"muster_integration":     "integrations", "muster_mattermost_connection": "connections",
	"muster_telegram_connection": "connections", "muster_bridge_connection": "connections",
	"muster_slack_connection": "connections", "muster_mattermost_destination": "destinations",
	"muster_telegram_destination": "destinations", "muster_bridge_destination": "destinations",
	"muster_slack_destination": "destinations", "muster_webhook_destination": "destinations",
	"muster_lookup_table": "lookup-tables", "muster_link_rule": "link-rules", "muster_team": "teams",
	"muster_schedule": "schedules", "muster_escalation_chain": "escalation-chains", "muster_route": "routes",
}

// completeObjects is how many objects of completeCollections the complete example creates.
const completeObjects = 20

// objectJSON is the object id of the API collection as Muster answers it, and the status of the answer, read with the
// client, which waits out Muster's rate limit.
func objectJSON(t *testing.T, c *client.Client, collection, id string) (map[string]any, int) {
	t.Helper()
	ctx := cleanupContext()
	var raw []byte
	var status int
	var err error
	answer := func(body []byte, code int) { raw, status = body, code }
	switch collection {
	case "integrations":
		var r *gen.GetIntegrationResponse
		if r, err = c.GetIntegrationWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "connections":
		var r *gen.GetConnectionResponse
		if r, err = c.GetConnectionWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "destinations":
		var r *gen.GetDestinationResponse
		if r, err = c.GetDestinationWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "lookup-tables":
		var r *gen.GetLookupTableResponse
		if r, err = c.GetLookupTableWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "link-rules":
		var r *gen.GetLinkRuleResponse
		if r, err = c.GetLinkRuleWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "teams":
		var r *gen.GetTeamResponse
		if r, err = c.GetTeamWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "schedules":
		var r *gen.GetScheduleResponse
		if r, err = c.GetScheduleWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "escalation-chains":
		var r *gen.GetEscalationChainResponse
		if r, err = c.GetEscalationChainWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "message-profiles":
		var r *gen.GetMessageProfileResponse
		if r, err = c.GetMessageProfileWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	case "routes":
		var r *gen.GetRouteResponse
		if r, err = c.GetRouteWithResponse(ctx, id); err == nil {
			answer(r.Body, r.StatusCode())
		}
	default:
		t.Fatalf("no collection %s", collection)
	}
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if status == http.StatusOK {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, status
}

func mark(n nullable.Nullable[string]) string {
	if !n.IsSpecified() || n.IsNull() {
		return ""
	}
	return n.MustGet()
}

// captureCreated keeps the collection and id of every object of the state that the example creates, by address.
func captureCreated(created map[string][2]string) helperresource.TestCheckFunc {
	return func(s *terraform.State) error {
		for address, r := range s.RootModule().Resources {
			if collection, ok := completeCollections[r.Type]; ok && !strings.HasPrefix(address, "data.") {
				created[address] = [2]string{collection, r.Primary.Attributes["id"]}
			}
		}
		if len(created) != completeObjects {
			return fmt.Errorf("%d objects created, want %d: %v", len(created), completeObjects, created)
		}
		return nil
	}
}

// checkCompleteApplied checks what the apply wrote: every object marked managed_by terraform, the two Routes in
// their order before those of others and the Default route, and the lists of a Team.
func checkCompleteApplied(t *testing.T, c *client.Client, created map[string][2]string,
	others []string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		for address, object := range created {
			read, status := objectJSON(t, c, object[0], object[1])
			if status != http.StatusOK || read["managed_by"] != "terraform" {
				return fmt.Errorf("%s answers %d, marked %v", address, status, read["managed_by"])
			}
		}
		order, _ := routeOrder(t, c)
		want := append([]string{created["muster_route.payments"][1], created["muster_route.notices"][1]}, others...)
		if strings.Join(order, " ") != strings.Join(want, " ") {
			return fmt.Errorf("the Routes stand in the order %v, want %v", order, want)
		}
		if err := checkOnce(t, c, "terraform"); err != nil {
			return err
		}
		payments, _ := readTeam(t, c, created["muster_team.payments"][1])
		if chainEntriesText(payments) != created["muster_escalation_chain.payments"][1]+":critical" ||
			destinationEntriesText(payments) != created["muster_mattermost_destination.payments"][1]+":critical" {
			return fmt.Errorf("Team payments %v", payments)
		}
		return nil
	}
}

// checkOnce checks the four objects that exist once: the settings that the example writes, and their mark.
func checkOnce(t *testing.T, c *client.Client, want string) error {
	defaultRoute, _ := readRoute(t, c, defaultRouteID(t, c))
	organization, _ := readOrganization(t, c)
	policy, _ := readOutboundPolicy(t, c)
	oidc, _ := readOidcSettings(t, c)
	routeMark, _ := defaultRoute["managed_by"].(string)
	switch {
	case routeMark != want || defaultRoute["deliver_to_teams"] != true:
		return fmt.Errorf("Default route %v, want the mark %q", defaultRoute, want)
	case mark(organization.ManagedBy) != want || organization.Name != "Example Org":
		return fmt.Errorf("Organization %+v, want the mark %q", organization, want)
	case mark(policy.ManagedBy) != want || !slices.Contains(policy.Denied, "*.untrusted.example.org"):
		return fmt.Errorf("Outbound address policy %+v, want the mark %q", policy, want)
	case mark(oidc.ManagedBy) != want || oidc.DisplayName == nil || *oidc.DisplayName != "Example Org SSO":
		return fmt.Errorf("OIDC settings %+v, want the mark %q", oidc, want)
	}
	return nil
}

// TestAccComplete: examples/complete/main.tf — the provider block, the Organization, the Outbound address policy, the
// OIDC settings, an Integration with its token, one Connection and Destination of each type, a Lookup table and a
// Link rule, two Teams with their people, Destinations and chains, a Schedule, Escalation chains, two Routes, the
// Default route, the Route order and the four data sources — applies, every object marked managed_by terraform; a
// second plan shows no change; and the destroy deletes every object it created and leaves the four objects that
// exist once with their settings and without managed_by. Run alone, it starts from an empty muster dev; with the
// other tests, its order keeps the Routes they left after its own (C-33.AC-2).
func TestAccComplete(t *testing.T) {
	c := accTest(t)
	keepOrganization(t, c)
	keepOutboundPolicy(t, c)
	keepOidcSettings(t, c)
	keepDefaultRoute(t, c)
	others := keepRouteOrder(t, c)
	ids := make([]config.Variable, 0, len(others))
	for _, id := range others {
		ids = append(ids, config.StringVariable(id))
	}
	variables := config.Variables{"other_route_ids": config.ListVariable(ids...)}
	created := map[string][2]string{}
	// The example has its own provider block, so the provider factories are the steps', not the test case's.
	helperresource.Test(t, helperresource.TestCase{
		CheckDestroy: func(*terraform.State) error {
			for address, object := range created {
				if _, status := objectJSON(t, c, object[0], object[1]); status != http.StatusNotFound {
					return fmt.Errorf("%s (%s) answers %d after the destroy", address, object[1], status)
				}
			}
			return checkOnce(t, c, "")
		},
		Steps: []helperresource.TestStep{
			{
				ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
				ConfigDirectory:          config.StaticDirectory(completeExample),
				ConfigVariables:          variables,
				Check: helperresource.ComposeTestCheckFunc(captureCreated(created),
					checkCompleteApplied(t, c, created, others),
					helperresource.TestCheckResourceAttrPair("muster_route.payments", "message_profile.profile_id", "data.muster_message_profile_builtin.compact", "id"),
					stateLacks("muster-dev-mattermost-token-b"),
					helperresource.TestCheckResourceAttrSet("muster_integration_token.alertmanager",
						"alertmanager_snippet"),
					func(s *terraform.State) error {
						root := s.RootModule()
						receiver := root.Outputs["alertmanager_receiver"]
						snippet := root.Resources["muster_integration_token.alertmanager"].Primary.Attributes["alertmanager_snippet"]
						if receiver == nil || !receiver.Sensitive || snippet == "" || receiver.Value != snippet {
							return fmt.Errorf("alertmanager_receiver must expose the sensitive receiver snippet")
						}
						return nil
					}),
			},
			{
				// Import runs in a fresh directory with only this profile in state.
				// The complete configuration also declares an output from a token
				// that this isolated import cannot read.
				ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
				ResourceName:             "muster_message_profile.operations",
				ImportState:              true,
				ImportStateVerify:        true,
				Config:                   acctest.ProviderConfig + readRepoFile(t, "examples/resources/muster_message_profile/resource.tf"),
			},
			{
				ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
				ConfigDirectory:          config.StaticDirectory(completeExample),
				ConfigVariables:          variables,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}
