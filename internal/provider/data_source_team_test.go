// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
)

func TestTeamDataSource(t *testing.T) {
	f := newFakeTeams(t)
	f.pageSize = 1
	f.putTeam(map[string]any{"name": "Payments EU", "slug": "payments-eu", "own_working_hours": false})
	payments := f.putTeam(map[string]any{"name": "Payments", "slug": "payments", "own_working_hours": false,
		"description": "The payments team"})
	d := newDataHarness(t, "muster_team", f.client())
	for _, cfg := range []map[string]any{{"slug": "payments"}, {"id": payments}} {
		state, diags := d.read(cfg)
		mustOK(t, diags)
		if stringAt(t, state, path.Root("id")).ValueString() != payments ||
			stringAt(t, state, path.Root("slug")).ValueString() != "payments" ||
			stringAt(t, state, path.Root("name")).ValueString() != "Payments" ||
			stringAt(t, state, path.Root("description")).ValueString() != "The payments team" {
			t.Fatalf("%v: state %v", cfg, state.Raw)
		}
	}
	_, diags := d.read(map[string]any{"slug": "pay"})
	errorAt(t, diags, path.Root("slug"), `No Team has the slug "pay"`)
	_, diags = d.read(map[string]any{"id": "TM00000000NONE"})
	errorAt(t, diags, path.Root("id"), `No Team has the id "TM00000000NONE"`)
	f.failNext(http.MethodGet, "/teams", http.StatusForbidden, "forbidden", "")
	_, diags = d.read(map[string]any{"slug": "payments"})
	hasError(t, diags, "Muster answered 403")
	f.failNext(http.MethodGet, "/teams/", http.StatusForbidden, "forbidden", "")
	_, diags = d.read(map[string]any{"id": payments})
	hasError(t, diags, "Muster answered 403")
}

func TestTeamDataSource_validate(t *testing.T) {
	d := newDataHarness(t, "muster_team", nil)
	for _, cfg := range []map[string]any{{}, {"slug": "a", "id": "TM1"}} {
		errorAt(t, d.validate(cfg), path.Root("slug"), "set exactly one of them")
	}
	for _, cfg := range []map[string]any{{"slug": "a"}, {"id": "TM1"},
		{"slug": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}} {
		mustOK(t, d.validate(cfg))
	}
}

// TestAccDataSourceTeam: data.muster_team finds a Team made through the API by its slug and by its id; a slug or an
// id that matches nothing is an error that names it (C-33.FR-6).
func TestAccDataSourceTeam(t *testing.T) {
	c := accTest(t)
	team := createTeam(t, c)
	read, _ := readTeam(t, c, team)
	slug := read["slug"].(string)
	missing := "tf-acc-nothing-" + randomString(8)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config:      acctest.ProviderConfig + fmt.Sprintf("data \"muster_team\" \"x\" {\n  slug = %q\n}\n", missing),
				ExpectError: spaced(fmt.Sprintf(`No Team has the slug "%s"`, missing)),
			},
			{
				Config:      acctest.ProviderConfig + "data \"muster_team\" \"x\" {\n  id = \"TM000000000000\"\n}\n",
				ExpectError: spaced(`No Team has the id "TM000000000000"`),
			},
			{
				Config: acctest.ProviderConfig + fmt.Sprintf(
					"data \"muster_team\" \"x\" {\n  slug = %q\n  id = %q\n}\n", slug, team),
				ExpectError: regexp.MustCompile(`Set slug or id`),
			},
			{
				Config: acctest.ProviderConfig + fmt.Sprintf(`
data "muster_team" "by_slug" {
  slug = %q
}

data "muster_team" "by_id" {
  id = data.muster_team.by_slug.id
}
`, slug),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("data.muster_team.by_slug", tfjsonpath.New("id"),
						knownvalue.StringExact(team)),
					statecheck.ExpectKnownValue("data.muster_team.by_slug", tfjsonpath.New("name"),
						knownvalue.StringExact(slug)),
					statecheck.ExpectKnownValue("data.muster_team.by_id", tfjsonpath.New("slug"),
						knownvalue.StringExact(slug)),
					statecheck.ExpectKnownValue("data.muster_team.by_id", tfjsonpath.New("description"),
						knownvalue.StringExact("")),
				},
			},
		},
	})
}
