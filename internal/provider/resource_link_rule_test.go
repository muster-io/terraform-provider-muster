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
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var linkRuleConfig = map[string]any{"name": "Dashboard",
	"matchers":     []any{map[string]any{"label": "team", "op": "=", "value": "payments"}},
	"scope":        map[string]any{"type": "label_value", "label": "cluster"},
	"url_template": `{{ lookup "grafana" .Value "address" }}/d/payments`}

func TestLinkRuleResource_lifecycle(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_link_rule", f)
	state, diags := h.create(linkRuleConfig)
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPost)
	if w.body["managed_by"] != "terraform" || jsonText(t, w.body["matchers"]) !=
		`[{"label":"team","op":"=","value":"payments"}]` || jsonText(t, w.body["scope"]) !=
		`{"label":"cluster","type":"label_value"}` {
		t.Fatalf("create body %v", w.body)
	}
	id := stringAt(t, state, path.Root("id")).ValueString()
	if !strings.HasPrefix(id, "KR") {
		t.Fatalf("state %v", state.Raw)
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v, created %v", refreshed.Raw, state.Raw)
	}

	// Left out, the rule has no Matchers; the scope alert_group has no label. The harness plans no defaults: a null
	// stands for one.
	state, diags = h.update(state, map[string]any{"name": "Dashboard", "scope": map[string]any{"type": "alert_group"},
		"url_template": "https://grafana.example.org", "matchers": nil})
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); w.ifMatch != `"1"` || jsonText(t, w.body["matchers"]) != "[]" ||
		jsonText(t, w.body["scope"]) != `{"label":null,"type":"alert_group"}` {
		t.Fatalf("update %+v", w)
	}
	if got := stringAt(t, state, path.Root("scope").AtName("label")); !got.IsNull() {
		t.Errorf("label %s", got)
	}

	mustOK(t, h.delete(state))
	if w := f.lastWrite(http.MethodDelete); w.ifMatch != `"2"` {
		t.Errorf("delete sent If-Match %s", w.ifMatch)
	}
	if len(warningSummaries(h.delete(state))) != 0 {
		t.Error("a deleted rule warned")
	}
	gone, diags := h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("a deleted Link rule stayed in the state")
	}
}

// TestLinkRuleResource_builtin: the built-in rule is imported, takes a changed URL template, and its destroy only
// clears its mark with a warning that it stays (C-33.FR-14).
func TestLinkRuleResource_builtin(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_link_rule", f)
	f.put("KR00000000EXPL", map[string]any{"name": "Explore", "builtin": true, "matchers": []any{},
		"scope": map[string]any{"type": "alert_group", "label": nil}, "url_template": "{{ .Labels.x }}",
		"managed_by": nil, "created_at": "2026-11-29T10:00:00Z"})
	state, diags := h.importAndRead("KR00000000EXPL")
	mustOK(t, diags)
	state, diags = h.update(state, map[string]any{"name": "Explore", "scope": map[string]any{"type": "alert_group"},
		"url_template": "{{ .Labels.y }}"})
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); w.body["managed_by"] != "terraform" || w.body["url_template"] != "{{ .Labels.y }}" {
		t.Fatalf("update %+v", w)
	}

	// A new name is Muster's refusal.
	_, diags = h.update(state, map[string]any{"name": "Mine", "scope": map[string]any{"type": "alert_group"},
		"url_template": "{{ .Labels.y }}"})
	hasError(t, diags, "(builtin_immutable)")

	diags = h.delete(state)
	mustOK(t, diags)
	if got := warningSummaries(diags); len(got) != 1 || got[0] != "Link rule stays in Muster; Terraform no longer manages it." ||
		!strings.Contains(diags.Warnings()[0].Detail(), "Link rule is built in and cannot be deleted:") {
		t.Fatalf("warnings %q", diags)
	}
	w := f.lastWrite(http.MethodPut)
	if v, sent := w.body["managed_by"]; !sent || v != nil || w.body["url_template"] != "{{ .Labels.y }}" ||
		w.ifMatch != stringAt(t, state, path.Root("etag")).ValueString() {
		t.Fatalf("release %+v", w)
	}
	if len(f.writesTo(http.MethodDelete, "KR00000000EXPL")) != 0 {
		t.Fatal("the built-in rule was deleted")
	}
	if _, ok := f.objects["KR00000000EXPL"]; !ok {
		t.Fatal("the built-in rule is gone")
	}
}

func TestLinkRuleResource_errors(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_link_rule", f)
	f.failNext(http.MethodPost, "/link-rules", http.StatusUnprocessableEntity, "validation_failed", "/url_template")
	_, diags := h.create(linkRuleConfig)
	errorAt(t, diags, path.Root("url_template"), "invalid_format")

	state, diags := h.create(linkRuleConfig)
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) { o["url_template"] = "by hand" })
	_, diags = h.update(state, linkRuleConfig)
	hasError(t, diags, `Link rule "Dashboard" changed in Muster since Terraform last read it`)

	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("url_template")); got.ValueString() != "by hand" {
		t.Errorf("url_template %s", got)
	}
	f.failNext(http.MethodGet, "/link-rules/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Link rule "Dashboard"`)
	f.failNext(http.MethodGet, "/link-rules/", http.StatusForbidden, "forbidden", "")
	hasError(t, h.delete(state), `Cannot read Link rule "Dashboard"`)
	f.failNext(http.MethodDelete, "/link-rules/", http.StatusForbidden, "forbidden", "")
	hasError(t, h.delete(state), `Cannot delete Link rule "Dashboard"`)

	imported, diags := h.importAndRead(id)
	mustOK(t, diags)
	if got := attribute[types.List](t, imported, path.Root("matchers")); len(got.Elements()) != 1 {
		t.Errorf("matchers %s", got)
	}
}

// The acceptance tests, against muster dev.

const linkRuleResource = "muster_link_rule.this"

// linkRuleHCL is a Lookup table and muster_link_rule "this" with body, whose URL template may read the table as
// ${muster_lookup_table.this.name}.
func linkRuleHCL(name, body string) string {
	return acctest.ProviderConfig + lookupTableHCL(name, threeRows) + fmt.Sprintf(`
resource "muster_link_rule" "this" {
  name = %q
%s
}
`, name, body)
}

func readLinkRule(t *testing.T, c *client.Client, id string) (*gen.LinkRule, string) {
	t.Helper()
	resp, err := c.GetLinkRuleWithResponse(cleanupContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	return resp.JSON200, client.ETag(resp.HTTPResponse)
}

func checkLinkRule(t *testing.T, c *client.Client, id *string, check func(r *gen.LinkRule) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		r, _ := readLinkRule(t, c, *id)
		return check(r)
	}
}

func matchersText(r *gen.LinkRule) string {
	var out []string
	for _, m := range r.Matchers {
		out = append(out, m.Label+string(m.Op)+m.Value)
	}
	return strings.Join(out, ",")
}

func scopeText(r *gen.LinkRule) string {
	if l := r.Scope.Label; l.IsSpecified() && !l.IsNull() {
		return string(r.Scope.Type) + ":" + l.MustGet()
	}
	return string(r.Scope.Type)
}

// changeLinkRule changes a Link rule behind Terraform's back, keeping its mark.
func changeLinkRule(t *testing.T, c *client.Client, id string, change func(in *gen.LinkRuleBase)) {
	t.Helper()
	r, etag := readLinkRule(t, c, id)
	in := gen.LinkRuleBase{Name: r.Name, Matchers: r.Matchers, Scope: r.Scope, UrlTemplate: r.UrlTemplate,
		ManagedBy: r.ManagedBy}
	change(&in)
	resp, err := c.UpdateLinkRuleWithResponse(cleanupContext(), id, &gen.UpdateLinkRuleParams{IfMatch: etag}, in)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

// linkRuleGone is the CheckDestroy of the tests that keep the rule's id in id, and the table's in table.
func linkRuleGone(c *client.Client, id, table *string) helperresource.TestCheckFunc {
	return func(s *terraform.State) error {
		resp, err := c.GetLinkRuleWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if *id != "" && resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Link rule %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return lookupTableGone(c, table)(s)
	}
}

// TestAccLinkRule_basic: a Link rule with Matchers, the scope label_value and a URL template that reads a Lookup
// table applies, marked managed_by terraform; it changes to the scope alert_group without Matchers, a URL template
// changed through the API is undone, and the destroy deletes the rule before its table (C-33.FR-5, FR-7, FR-13).
func TestAccLinkRule_basic(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id, table string
	first := `
  matchers     = [{ label = "team", op = "=", value = "payments" }, { label = "env", op = "=~", value = "prod|stage" }]
  scope        = { type = "label_value", label = "cluster" }
  url_template = "https://grafana.example.org/d/{{ lookup \"${muster_lookup_table.this.name}\" .Value \"datasource_uid\" }}?var-cluster={{ .Value }}"
`
	second := `
  scope        = { type = "alert_group" }
  url_template = "https://grafana.example.org/d/{{ lookup \"${muster_lookup_table.this.name}\" .Labels.env \"datasource_uid\" }}"
`
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             linkRuleGone(c, &id, &table),
		Steps: []helperresource.TestStep{
			{
				Config: linkRuleHCL(name, first),
				Check: helperresource.ComposeTestCheckFunc(captureID(linkRuleResource, &id),
					captureID(lookupTableResource, &table),
					checkLinkRule(t, c, &id, func(r *gen.LinkRule) error {
						if r.Name != name || r.Builtin || markedBy(r.ManagedBy) != "terraform" ||
							matchersText(r) != "team=payments,env=~prod|stage" || scopeText(r) != "label_value:cluster" ||
							!strings.Contains(r.UrlTemplate, `lookup "`+name+`" .Value "datasource_uid"`) {
							return fmt.Errorf("Link rule %+v", r)
						}
						return nil
					}),
					noAttributes(linkRuleResource, "builtin", "managed_by", "created_at")),
			},
			{
				Config: linkRuleHCL(name, second),
				Check: checkLinkRule(t, c, &id, func(r *gen.LinkRule) error {
					if matchersText(r) != "" || scopeText(r) != "alert_group" ||
						!strings.Contains(r.UrlTemplate, ".Labels.env") {
						return fmt.Errorf("Link rule %+v", r)
					}
					return nil
				}),
			},
			{
				PreConfig: func() {
					changeLinkRule(t, c, id, func(in *gen.LinkRuleBase) { in.UrlTemplate = "https://by-hand.example.org" })
				},
				Config: linkRuleHCL(name, second),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(linkRuleResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkLinkRule(t, c, &id, func(r *gen.LinkRule) error {
					if !strings.Contains(r.UrlTemplate, ".Labels.env") {
						return fmt.Errorf("Link rule %+v after the apply", r)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccLinkRule_import: imported by its public_id, the rule plans without changes (C-33.FR-9, AC-7).
func TestAccLinkRule_import(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id, table string
	config := linkRuleHCL(name, `
  matchers     = [{ label = "team", op = "!=", value = "search" }]
  scope        = { type = "label_value", label = "env" }
  url_template = "https://grafana.example.org/d/x?var-env={{ .Value }}"
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             linkRuleGone(c, &id, &table),
		Steps: []helperresource.TestStep{
			{Config: config, Check: helperresource.ComposeTestCheckFunc(captureID(linkRuleResource, &id),
				captureID(lookupTableResource, &table))},
			{Config: config, ResourceName: linkRuleResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: linkRuleResource, ImportState: true, ImportStateVerify: true},
		},
	})
}

// exploreRule is the built-in Link rule "Explore" of muster dev; its settings are put back when the test ends.
func exploreRule(t *testing.T, c *client.Client) *gen.LinkRule {
	t.Helper()
	limit := 500
	resp, err := c.ListLinkRulesWithResponse(t.Context(), &gen.ListLinkRulesParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	for _, r := range resp.JSON200.Items {
		if r.Builtin {
			before := r
			t.Cleanup(func() {
				changeLinkRule(t, c, before.Id, func(in *gen.LinkRuleBase) {
					in.Matchers, in.UrlTemplate, in.ManagedBy = before.Matchers, before.UrlTemplate, before.ManagedBy
				})
			})
			return &before
		}
	}
	t.Fatal("no built-in Link rule")
	return nil
}

// TestAccLinkRule_builtin: the built-in rule "Explore", imported into muster_link_rule with an import block, takes a
// changed URL template marked managed_by terraform; its destroy leaves it in Muster with the template, and clears its
// mark (C-33.FR-14); the warning's text is TestLinkRuleResource_builtin's.
func TestAccLinkRule_builtin(t *testing.T) {
	c := accTest(t)
	explore := exploreRule(t, c)
	template := "https://grafana.example.org/explore?env={{ .Labels.environment }}&tf-acc=" + randomString(8)
	config := acctest.ProviderConfig + fmt.Sprintf(`
import {
  to = muster_link_rule.this
  id = %q
}

resource "muster_link_rule" "this" {
  name         = %q
  scope        = { type = "alert_group" }
  url_template = %q
}
`, explore.Id, explore.Name, template)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(linkRuleResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkLinkRule(t, c, &explore.Id, func(r *gen.LinkRule) error {
					if !r.Builtin || r.UrlTemplate != template || markedBy(r.ManagedBy) != "terraform" {
						return fmt.Errorf("Link rule %+v", r)
					}
					return nil
				}),
			},
		},
		CheckDestroy: func(*terraform.State) error {
			r, _ := readLinkRule(t, c, explore.Id)
			if !r.Builtin || r.UrlTemplate != template || markedBy(r.ManagedBy) != "null" || r.Name != explore.Name {
				return fmt.Errorf("Link rule %+v after the destroy", r)
			}
			return nil
		},
	})
}
