// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
)

func chainEntry(id, condition string) map[string]any {
	e := map[string]any{"chain_id": id}
	if condition != "" {
		e["severity_condition"] = condition
	}
	return e
}

// TestTeamEscalationChainsResource_lifecycle: the list replaces only the Team's chain entries, writing the Team as
// read with the ETag of that read, and the destroy empties them and leaves the Team (C-33.FR-16).
func TestTeamEscalationChainsResource_lifecycle(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_team_escalation_chains", f)
	if a := h.sch.Attributes["entries"]; a == nil || !a.IsRequired() ||
		!strings.Contains(h.sch.MarkdownDescription, "run_team_chains") {
		t.Fatal("schema")
	}
	team := f.putTeam(teamByHand)
	state, diags := h.create(map[string]any{"team_id": team, "entries": []any{chainEntry("EC2", "critical"),
		chainEntry("EC1", "")}})
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPut)
	if w.ifMatch != `"1"` || w.body["managed_by"] != "terraform" || w.body["name"] != "Payments" ||
		jsonText(t, w.body["chain_entries"]) != `[{"chain_id":"EC1","severity_condition":"any"},`+
			`{"chain_id":"EC2","severity_condition":"critical"}]` {
		t.Fatalf("create %+v", w)
	}
	for _, k := range []string{"destination_entries", "description", "matchers"} {
		if _, ok := w.body[k]; ok {
			t.Errorf("the create sent %s", k)
		}
	}
	if len(f.objects[team]["destination_entries"].([]any)) != 1 {
		t.Fatalf("the Destination entries changed: %v", f.objects[team])
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v", refreshed.Raw)
	}
	f.change(team, func(o map[string]any) { o["chain_entries"] = []any{chainEntry("EC3", "any")} })
	_, diags = h.update(state, map[string]any{"team_id": team, "entries": []any{}})
	hasError(t, diags, `Team "Payments" changed in Muster since Terraform last read it`)
	state, diags = h.read(state)
	mustOK(t, diags)
	mustOK(t, h.delete(state))
	if w := f.lastWrite(http.MethodPut); jsonText(t, w.body["chain_entries"]) != "[]" {
		t.Fatalf("delete %+v", w)
	}
	imported, diags := h.importAndRead(team)
	mustOK(t, diags)
	if got := attribute[types.Set](t, imported, path.Root("entries")); len(got.Elements()) != 0 {
		t.Fatalf("imported %s", got)
	}
}

// The acceptance tests, against muster dev.

const teamChainsResource = "muster_team_escalation_chains.this"

// teamChainsHCL are two Escalation chains, a owned by the Team this and b of no Team, and the Team's list of
// chains with entries, none for "", naming the Team by team.
func teamChainsHCL(slug, team, entries string) string {
	config := fmt.Sprintf(`
resource "muster_escalation_chain" "a" {
  name           = "%s-a"
  owning_team_id = muster_team.this.id
  steps          = [{ kind = "page_team" }]
}

resource "muster_escalation_chain" "b" {
  name  = "%s-b"
  steps = [{ kind = "wait", wait_seconds = 300 }, { kind = "page_team", everyone = "here" }]
}
`, slug, slug)
	if entries == "" {
		return config
	}
	return config + fmt.Sprintf(`
resource "muster_team_escalation_chains" "this" {
  team_id = %s
  entries = %s
}
`, team, entries)
}

// chainEntriesText is the chain entries of a Team as read, such as "EC…:critical EC…:any", in the order of their ids.
func chainEntriesText(team map[string]any) string {
	var out []string
	for _, e := range team["chain_entries"].([]any) {
		entry := e.(map[string]any)
		out = append(out, fmt.Sprintf("%v:%v", entry["chain_id"], entry["severity_condition"]))
	}
	return strings.Join(out, " ")
}

// TestAccTeamEscalationChains_basic: a chain owned by the Team and named in the Team's list with the condition
// critical applies in one apply without a cycle; a chain entry added to the Team through the API shows in the next
// plan and the apply removes it; and destroying the list empties it and leaves the Team (C-33.FR-8, FR-16, AC-11).
func TestAccTeamEscalationChains_basic(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team, a, b string
	deleteTeamLater(t, c, &team)
	base := acctest.ProviderConfig + teamHCL("tf-acc "+slug, slug, "")
	critical := `[{ chain_id = muster_escalation_chain.a.id, severity_condition = "critical" }]`
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             helperresource.ComposeTestCheckFunc(chainGone(c, &a), teamGone(c, &team)),
		Steps: []helperresource.TestStep{
			{
				Config: base + teamChainsHCL(slug, "muster_team.this.id", critical),
				Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
					captureID("muster_escalation_chain.a", &a), captureID("muster_escalation_chain.b", &b),
					checkTeam(t, c, &team, func(read map[string]any) error {
						if chainEntriesText(read) != a+":critical" || read["managed_by"] != "terraform" {
							return fmt.Errorf("Team %v", read)
						}
						return nil
					}),
					checkChain(t, c, &a, func(chain map[string]any) error {
						if chain["owning_team_id"] != team {
							return fmt.Errorf("Escalation chain %v", chain)
						}
						return nil
					}),
					helperresource.TestCheckResourceAttrPair(teamChainsResource, "team_id", teamResource, "id"),
					helperresource.TestCheckResourceAttr(teamChainsResource, "entries.#", "1"),
					helperresource.TestCheckResourceAttrSet(teamChainsResource, "etag")),
			},
			{
				PreConfig: func() {
					changeTeam(t, c, team, func(in map[string]any) {
						in["chain_entries"] = []any{
							map[string]any{"chain_id": a, "severity_condition": "critical"},
							map[string]any{"chain_id": b, "severity_condition": "below_critical"}}
					})
				},
				Config: base + teamChainsHCL(slug, "muster_team.this.id", critical),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(teamChainsResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction(teamResource, plancheck.ResourceActionNoop),
				}},
				Check: checkTeam(t, c, &team, func(read map[string]any) error {
					if chainEntriesText(read) != a+":critical" {
						return fmt.Errorf("Team %v after the apply", read)
					}
					return nil
				}),
			},
			{
				Config: base + teamChainsHCL(slug, "muster_team.this.id", ""),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(teamChainsResource, plancheck.ResourceActionDestroy),
					plancheck.ExpectResourceAction(teamResource, plancheck.ResourceActionNoop),
				}},
				Check: checkTeam(t, c, &team, func(read map[string]any) error {
					if chainEntriesText(read) != "" {
						return fmt.Errorf("Team %v after the list's destroy", read)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccTeamEscalationChains_parallel: ten applies each rename the Team by muster_team and change both its
// Destination entries by muster_team_destinations and its chains by muster_team_escalation_chains, with Terraform's
// and OpenTofu's -parallelism of 10. The lists name the Team through data.muster_team, so that the three resources do
// not depend on each other and are written at the same time: each holds the provider's lock of the Team and writes
// after its own fresh read, and all three changes are kept every time (C-33.FR-8, FR-16, AC-11).
func TestAccTeamEscalationChains_parallel(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team, destA, destB, chainA, chainB string
	deleteTeamLater(t, c, &team)
	destinations := []string{
		`[{ destination_id = muster_mattermost_destination.a.id, severity_condition = "critical" }]`,
		`[
    { destination_id = muster_mattermost_destination.a.id, severity_condition = "below_critical" },
    { destination_id = muster_mattermost_destination.b.id, severity_condition = "critical" },
  ]`,
	}
	chains := []string{
		`[{ chain_id = muster_escalation_chain.a.id, severity_condition = "critical" }]`,
		`[
    { chain_id = muster_escalation_chain.a.id, severity_condition = "below_critical" },
    { chain_id = muster_escalation_chain.b.id },
  ]`,
	}
	config := func(name, team string, i int) string {
		return teamDestinationsConfig(name, slug, "null", team, destinations[i%2]) +
			teamChainsHCL(slug, team, chains[i%2])
	}
	steps := []helperresource.TestStep{{
		Config: config("tf-acc "+slug, "muster_team.this.id", 0),
		Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
			captureID("muster_mattermost_destination.a", &destA), captureID("muster_mattermost_destination.b", &destB),
			captureID("muster_escalation_chain.a", &chainA), captureID("muster_escalation_chain.b", &chainB)),
	}}
	bySlug := fmt.Sprintf("\ndata \"muster_team\" \"by_slug\" {\n  slug = %q\n}\n", slug)
	for i := 1; i <= 10; i++ {
		name := fmt.Sprintf("tf-acc %s %d", slug, i)
		steps = append(steps, helperresource.TestStep{
			Config: config(name, "data.muster_team.by_slug.id", i) + bySlug,
			ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(teamResource, plancheck.ResourceActionUpdate),
				plancheck.ExpectResourceAction(teamDestinationsResource, plancheck.ResourceActionUpdate),
				plancheck.ExpectResourceAction(teamChainsResource, plancheck.ResourceActionUpdate),
			}},
			Check: func(*terraform.State) error {
				read, _ := readTeam(t, c, team)
				wantDestinations, wantChains := sortedEntries(destA+":critical"), sortedEntries(chainA+":critical")
				if i%2 == 1 {
					wantDestinations = sortedEntries(destA+":below_critical", destB+":critical")
					wantChains = sortedEntries(chainA+":below_critical", chainB+":any")
				}
				if read["name"] != name || destinationEntriesText(read) != wantDestinations ||
					chainEntriesText(read) != wantChains {
					return fmt.Errorf("apply %d: Team %q with %s and %s, want %q with %s and %s", i, read["name"],
						destinationEntriesText(read), chainEntriesText(read), name, wantDestinations, wantChains)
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

// TestAccTeamEscalationChains_import: imported by the Team's public_id, the list plans without changes (C-33.FR-9,
// AC-7).
func TestAccTeamEscalationChains_import(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team string
	deleteTeamLater(t, c, &team)
	config := acctest.ProviderConfig + teamHCL("tf-acc "+slug, slug, "") + teamChainsHCL(slug, "muster_team.this.id", `[
    { chain_id = muster_escalation_chain.a.id, severity_condition = "critical" },
    { chain_id = muster_escalation_chain.b.id, severity_condition = "below_critical" },
  ]`)
	teamID := func(*terraform.State) (string, error) { return team, nil }
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &team),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(teamResource, &team)},
			{Config: config, ResourceName: teamChainsResource, ImportState: true, ImportStateIdFunc: teamID,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: teamChainsResource, ImportState: true, ImportStateIdFunc: teamID,
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "team_id"},
		},
	})
}
