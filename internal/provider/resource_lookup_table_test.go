// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"encoding/json"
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
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

func lookupEntry(key, address, uid string) map[string]any {
	return map[string]any{"key": key, "values": stringMap(map[string]string{"address": address, "datasource_uid": uid})}
}

var lookupTableConfig = map[string]any{"name": "grafana", "columns": []any{"address", "datasource_uid"},
	"entries": []any{lookupEntry("prod", "https://grafana.example.org", "p1"),
		lookupEntry("dev", "https://grafana-dev.example.org", "d1")}}

func TestLookupTableResource_lifecycle(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_lookup_table", f)
	state, diags := h.create(lookupTableConfig)
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPost)
	if w.body["managed_by"] != "terraform" || w.body["description"] != "" || jsonText(t, w.body["columns"]) !=
		`["address","datasource_uid"]` || rowsText(map[string]any{"entries": w.body["entries"]}) != "prod=p1 dev=d1" &&
		rowsText(map[string]any{"entries": w.body["entries"]}) != "dev=d1 prod=p1" {
		t.Fatalf("create body %v", w.body)
	}
	// Muster keeps the rows in the order of their keys, which a set of rows does not see.
	id := stringAt(t, state, path.Root("id")).ValueString()
	if !strings.HasPrefix(id, "TB") || len(attribute[types.Set](t, state, path.Root("entries")).Elements()) != 2 {
		t.Fatalf("state %v", state.Raw)
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v, created %v", refreshed.Raw, state.Raw)
	}
	planned := h.state(lookupTableConfig)
	if !attribute[types.Set](t, planned, path.Root("entries")).Equal(attribute[types.Set](t, state,
		path.Root("entries"))) {
		t.Fatal("the rows as read differ from the configuration's")
	}

	// A row added in Muster shows in the state.
	f.change(id, func(o map[string]any) {
		o["entries"] = append([]any{map[string]any{"key": "a-new", "values": map[string]any{"address": "x",
			"datasource_uid": "y"}}}, o["entries"].([]any)...)
	})
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := attribute[types.Set](t, state, path.Root("entries")); len(got.Elements()) != 3 {
		t.Fatalf("entries %s", got)
	}

	state, diags = h.update(state, withConfig(lookupTableConfig, map[string]any{"description": "Grafana",
		"entries": []any{lookupEntry("stage", "s", "s1")}}))
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); w.ifMatch != `"2"` || w.body["description"] != "Grafana" ||
		len(w.body["entries"].([]any)) != 1 {
		t.Fatalf("update %+v", w)
	}

	// Left out, the description is empty and the table has no rows. The harness plans no defaults: a null stands
	// for one.
	state, diags = h.update(state, map[string]any{"name": "grafana", "columns": []any{"address"}, "description": nil,
		"entries": nil})
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); w.body["description"] != "" || jsonText(t, w.body["entries"]) != "[]" {
		t.Fatalf("update %+v", w)
	}

	// A table that a Link rule reads refuses its delete with Muster's code.
	f.failNext(http.MethodDelete, "/lookup-tables/", http.StatusConflict, "in_use", "")
	hasError(t, h.delete(state), "(in_use)")
	mustOK(t, h.delete(state))
	gone, diags := h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("a deleted Lookup table stayed in the state")
	}
	mustOK(t, h.delete(state))
}

func TestLookupTableResource_errors(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_lookup_table", f)
	// A row of a set has no index: the error names the pointer.
	f.failNext(http.MethodPost, "/lookup-tables", http.StatusUnprocessableEntity, "validation_failed",
		"/entries/1/values")
	_, diags := h.create(lookupTableConfig)
	hasError(t, diags, `invalid_format at "/entries/1/values"`)
	f.failNext(http.MethodPost, "/lookup-tables", http.StatusUnprocessableEntity, "validation_failed", "/columns")
	_, diags = h.create(lookupTableConfig)
	errorAt(t, diags, path.Root("columns"), "invalid_format")

	state, diags := h.create(lookupTableConfig)
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) { o["description"] = "by hand" })
	_, diags = h.update(state, lookupTableConfig)
	hasError(t, diags, `Lookup table "grafana" changed in Muster since Terraform last read it`)
	f.failNext(http.MethodGet, "/lookup-tables/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Lookup table "grafana"`)

	imported, diags := h.importAndRead(id)
	mustOK(t, diags)
	if stringAt(t, imported, path.Root("description")).ValueString() != "by hand" ||
		len(attribute[types.Set](t, imported, path.Root("entries")).Elements()) != 2 {
		t.Fatalf("imported %v", imported.Raw)
	}
}

// The acceptance tests, against muster dev.

const lookupTableResource = "muster_lookup_table.this"

// lookupTableHCL is muster_lookup_table "this" with the columns address and datasource_uid and the rows of body.
func lookupTableHCL(name, body string) string {
	return fmt.Sprintf(`
resource "muster_lookup_table" "this" {
  name    = %q
  columns = ["address", "datasource_uid"]
%s
}
`, name, body)
}

// threeRows are three rows in an order that is not that of their keys.
const threeRows = `
  entries = [
    { key = "prod", values = { address = "https://grafana.example.org", datasource_uid = "p1" } },
    { key = "dev", values = { address = "https://grafana-dev.example.org", datasource_uid = "d1" } },
    { key = "stage", values = { address = "https://grafana-stage.example.org", datasource_uid = "s1" } },
  ]
`

func readLookupTable(t *testing.T, c *client.Client, id string) map[string]any {
	t.Helper()
	resp, err := c.GetLookupTableWithResponse(cleanupContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func checkLookupTable(t *testing.T, c *client.Client, id *string, check func(table map[string]any) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		return check(readLookupTable(t, c, *id))
	}
}

// rowsText is the rows of a table as Muster reads them, such as "dev=d1 prod=p1".
func rowsText(table map[string]any) string {
	var out []string
	for _, e := range table["entries"].([]any) {
		entry := e.(map[string]any)
		out = append(out, fmt.Sprintf("%v=%v", entry["key"], entry["values"].(map[string]any)["datasource_uid"]))
	}
	return strings.Join(out, " ")
}

// lookupTableGone is the CheckDestroy of the tests that keep the table's id in id.
func lookupTableGone(c *client.Client, id *string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		resp, err := c.GetLookupTableWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if *id != "" && resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Lookup table %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return nil
	}
}

// TestAccLookupTable_basic: a Lookup table with two columns and three rows applies, marked managed_by terraform, and
// a second plan shows no change although Muster keeps the rows in the order of their keys; a changed row, a new
// description and a row changed through the API are applied (C-33.FR-5, FR-7, FR-13, AC-5).
func TestAccLookupTable_basic(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	changed := strings.Replace(threeRows, `"s1"`, `"s2"`, 1) + `  description = "Grafana by environment"` + "\n"
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             lookupTableGone(c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: acctest.ProviderConfig + lookupTableHCL(name, threeRows),
				Check: helperresource.ComposeTestCheckFunc(captureID(lookupTableResource, &id),
					checkLookupTable(t, c, &id, func(table map[string]any) error {
						if table["name"] != name || table["managed_by"] != "terraform" || table["description"] != "" ||
							fmt.Sprint(table["columns"]) != "[address datasource_uid]" ||
							rowsText(table) != "dev=d1 prod=p1 stage=s1" {
							return fmt.Errorf("Lookup table %v", table)
						}
						return nil
					}),
					helperresource.TestCheckResourceAttr(lookupTableResource, "entries.#", "3"),
					noAttributes(lookupTableResource, "managed_by", "created_at")),
			},
			{
				Config: acctest.ProviderConfig + lookupTableHCL(name, changed),
				Check: checkLookupTable(t, c, &id, func(table map[string]any) error {
					if table["description"] != "Grafana by environment" || rowsText(table) != "dev=d1 prod=p1 stage=s2" {
						return fmt.Errorf("Lookup table %v", table)
					}
					return nil
				}),
			},
			{
				PreConfig: func() {
					resp, err := c.GetLookupTableWithResponse(cleanupContext(), id)
					if err != nil {
						t.Fatal(err)
					}
					checkResponse(t, resp.HTTPResponse, resp.Body)
					in := gen.LookupTableBase{Name: resp.JSON200.Name, Description: resp.JSON200.Description,
						Columns: resp.JSON200.Columns, Entries: resp.JSON200.Entries[:1]}
					update, err := c.UpdateLookupTableWithResponse(cleanupContext(), id,
						&gen.UpdateLookupTableParams{IfMatch: client.ETag(resp.HTTPResponse)}, in)
					if err != nil {
						t.Fatal(err)
					}
					checkResponse(t, update.HTTPResponse, update.Body)
				},
				Config: acctest.ProviderConfig + lookupTableHCL(name, changed),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(lookupTableResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkLookupTable(t, c, &id, func(table map[string]any) error {
					if rowsText(table) != "dev=d1 prod=p1 stage=s2" {
						return fmt.Errorf("Lookup table %v after the apply", table)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccLookupTable_import: imported by its public_id, the table plans without changes (C-33.FR-9, AC-7).
func TestAccLookupTable_import(t *testing.T) {
	c := accTest(t)
	var id string
	config := acctest.ProviderConfig + lookupTableHCL("tf-acc-"+randomString(8), threeRows+`  description = "d"`+"\n")
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             lookupTableGone(c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(lookupTableResource, &id)},
			{Config: config, ResourceName: lookupTableResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: lookupTableResource, ImportState: true, ImportStateVerify: true},
		},
	})
}
