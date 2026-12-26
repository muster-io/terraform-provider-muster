// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// TestDefaultRouteResource_lifecycle: the create adopts the Default route, writing the configured attributes onto
// the read with the ETag of that read and keeping the rest; the update sends the ETag of the state; the destroy
// writes the Default route back as read without the mark and warns that it stays in Muster.
func TestDefaultRouteResource_lifecycle(t *testing.T) {
	f := newFakeRouting(t)
	other := f.putRoute("Payments", nil)
	h := fakeHarness(t, "muster_default_route", f.fakeMuster)
	state, diags := h.create(map[string]any{"destination_entries": []any{map[string]any{"destination_id": "DS1"}}})
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPut)
	p := w.body["policy"].(map[string]any)
	if !strings.HasSuffix(w.path, "/routes/"+fakeDefaultRoute) || w.ifMatch != `"1"` ||
		w.body["managed_by"] != "terraform" || w.body["name"] != "Default" ||
		w.body["description"] != "Takes every Alert no other Route took." || jsonText(t, w.body["matchers"]) != "[]" ||
		jsonText(t, w.body["destination_entries"]) != `[{"destination_id":"DS1","severity_condition":"any"}]` ||
		jsonText(t, p) != jsonText(t, fakePolicy("paging")) || w.body["owning_team_id"] != nil {
		t.Fatalf("adopt %s", jsonText(t, w.body))
	}
	for _, k := range []string{"urgent", "destination_ids", "message_labels"} {
		if _, ok := w.body[k]; ok {
			t.Errorf("the adoption sent %s", k)
		}
	}
	if stringAt(t, state, path.Root("id")).ValueString() != fakeDefaultRoute ||
		stringAt(t, state, path.Root("etag")).ValueString() != `"2"` ||
		stringAt(t, state, path.Root("description")).ValueString() != "Takes every Alert no other Route took." ||
		attribute[types.Int64](t, state, path.Root("policy").AtName("storm_threshold")).ValueInt64() != 20 {
		t.Fatalf("state %v", state.Raw)
	}
	if f.objects[other]["managed_by"] != nil {
		t.Fatal("another Route was marked")
	}

	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v", refreshed.Raw)
	}
	plan, err := h.modifyPlan(state, map[string]any{})
	if err != nil || !plan.Raw.Equal(state.Raw) {
		t.Fatalf("a plan without changes %v: %v", plan.Raw, err)
	}
	state, diags = h.update(state, map[string]any{"own_message_labels": true, "message_labels": []any{"team"},
		"policy": map[string]any{"storm_threshold": 30}})
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	if w.ifMatch != `"2"` || jsonText(t, w.body["message_labels"]) != `["team"]` ||
		w.body["policy"].(map[string]any)["storm_threshold"] != 30.0 ||
		jsonText(t, w.body["destination_entries"]) != `[{"destination_id":"DS1","severity_condition":"any"}]` {
		t.Fatalf("update %s", jsonText(t, w.body))
	}

	diags = h.delete(state)
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	if v, ok := w.body["managed_by"]; !ok || v != nil || w.ifMatch != `"3"` ||
		jsonText(t, w.body["message_labels"]) != `["team"]` {
		t.Fatalf("release %s", jsonText(t, w.body))
	}
	if got := warningSummaries(diags); len(got) != 1 || got[0] != "Default route stays in Muster; Terraform no "+
		"longer manages it." || !strings.Contains(diags.Warnings()[0].Detail(), "takes every Alert that no other "+
		"Route takes and is never deleted") {
		t.Fatalf("warnings %v", diags)
	}
	if _, ok := f.objects[fakeDefaultRoute]; !ok {
		t.Fatal("the destroy deleted the Default route")
	}

	imported, diags := h.importAndRead("anything")
	mustOK(t, diags)
	if stringAt(t, imported, path.Root("id")).ValueString() != fakeDefaultRoute {
		t.Fatalf("imported %v", imported.Raw)
	}
}

func TestDefaultRouteResource_errors(t *testing.T) {
	f := newFakeRouting(t)
	h := fakeHarness(t, "muster_default_route", f.fakeMuster)
	f.failNext(http.MethodGet, "/routes", http.StatusForbidden, "forbidden", "")
	_, diags := h.create(map[string]any{})
	hasError(t, diags, `Cannot read Default route ""`)
	f.failNext(http.MethodPut, "/routes/", http.StatusUnprocessableEntity, "validation_failed", "/policy/language")
	_, diags = h.create(map[string]any{"policy": map[string]any{"language": "de"}})
	errorAt(t, diags, path.Root("policy").AtName("language"), "invalid_format")
	state, diags := h.create(map[string]any{})
	mustOK(t, diags)
	f.failNext(http.MethodGet, "/routes", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, "Muster answered 403")
	// A list without the items' ETags: the Default route is read on its own.
	f.mu.Lock()
	delete(f.objects[fakeDefaultRoute], "etag")
	f.mu.Unlock()
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v", refreshed.Raw)
	}
	f.change(fakeDefaultRoute, func(o map[string]any) { o["description"] = "by hand" })
	_, diags = h.update(state, map[string]any{"description": "mine"})
	hasError(t, diags, `Default route "Default" changed in Muster since Terraform last read it`)

	errorAt(t, h.validate(map[string]any{"message_labels": []any{"team"}}, true), path.Root("message_labels"),
		"only with own_message_labels = true")
	mustOK(t, h.validate(map[string]any{"own_message_labels": true}, true))

	f.mu.Lock()
	f.objects[fakeDefaultRoute]["is_default"] = false
	f.mu.Unlock()
	_, diags = h.importAndRead("x")
	hasError(t, diags, "muster has no Default route in its Route list")
}

// The acceptance tests, against muster dev.

const defaultRouteResource = "muster_default_route.this"

// defaultRouteID is the public_id of the Default route of muster dev.
func defaultRouteID(t *testing.T, c *client.Client) string {
	t.Helper()
	resp, err := c.ListRoutesWithResponse(cleanupContext(), &gen.ListRoutesParams{})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	for _, r := range resp.JSON200.Items {
		if r.IsDefault {
			return r.Id
		}
	}
	t.Fatal("muster dev has no Default route")
	return ""
}

// keepDefaultRoute puts the Default route back as it is now, without a mark, when the test ends, and returns it.
func keepDefaultRoute(t *testing.T, c *client.Client) map[string]any {
	t.Helper()
	id := defaultRouteID(t, c)
	before, _ := readRoute(t, c, id)
	t.Cleanup(func() {
		changeRoute(t, c, id, func(in map[string]any) {
			for k := range in {
				in[k] = before[k]
			}
			in["managed_by"] = nil
		})
	})
	return before
}

// defaultRouteConfig is a Mattermost Destination of the demo Connection and muster_default_route with body.
func defaultRouteConfig(slug, body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
data "muster_connection" "mm" {
  name = "Example Mattermost"
}

resource "muster_mattermost_destination" "this" {
  name          = %q
  connection_id = data.muster_connection.mm.id
  team_id       = %q
  channel_id    = %q
}
`, slug, fakeMattermostTeam, fakeMattermostChannel) + defaultRouteHCL(body)
}

func defaultRouteHCL(body string) string {
	if body == "" {
		return ""
	}
	return fmt.Sprintf("\nresource \"muster_default_route\" \"this\" {\n%s\n}\n", body)
}

// unchangedBut fails when the Route read differs from before in a field other than those named and its etag.
func unchangedBut(t *testing.T, before, read map[string]any, fields ...string) error {
	t.Helper()
	return sameJSON(t, "the Default route", before, read, append([]string{"etag", "managed_by", "destinations",
		"destination_ids"}, fields...)...)
}

// TestAccDefaultRoute_basic: muster_default_route adopts the Default route, marks it managed_by terraform, sets its
// Destination entries and keeps every setting the configuration leaves out, reading them into the state; a second
// attribute changes only that; and its destroy changes nothing but the mark, leaving the Default route in Muster
// (C-33.FR-14, AC-2).
func TestAccDefaultRoute_basic(t *testing.T) {
	c := accTest(t)
	before := keepDefaultRoute(t, c)
	id := before["id"].(string)
	slug := "tf-acc-" + randomString(8)
	var destination string
	entries := "  destination_entries = [{ destination_id = muster_mattermost_destination.this.id }]"
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: defaultRouteConfig(slug, entries),
				Check: helperresource.ComposeTestCheckFunc(
					captureID("muster_mattermost_destination.this", &destination),
					checkRoute(t, c, &id, func(r map[string]any) error {
						if r["managed_by"] != "terraform" || jsonValue(r["destination_entries"]) !=
							fmt.Sprintf(`[{"destination_id":%q,"severity_condition":"any"}]`, destination) {
							return fmt.Errorf("Default route %v", r)
						}
						return unchangedBut(t, before, r, "destination_entries")
					}),
					helperresource.TestCheckResourceAttr(defaultRouteResource, "id", id),
					helperresource.TestCheckResourceAttr(defaultRouteResource, "description",
						before["description"].(string)),
					helperresource.TestCheckResourceAttr(defaultRouteResource, "policy.storm_threshold",
						fmt.Sprint(before["policy"].(map[string]any)["storm_threshold"])),
					noAttributes(defaultRouteResource, "name", "matchers", "profile", "position", "is_default",
						"urgent", "destination_ids")),
			},
			{
				Config: defaultRouteConfig(slug, entries+"\n  minimum_severity = \"warning\""),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(defaultRouteResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: defaultRouteResource, attributes: []string{"minimum_severity"}},
				}},
				Check: checkRoute(t, c, &id, func(r map[string]any) error {
					if r["minimum_severity"] != "warning" {
						return fmt.Errorf("Default route %v", r)
					}
					return unchangedBut(t, before, r, "destination_entries", "minimum_severity")
				}),
			},
			{
				// The destroy leaves the Default route with its settings and without the mark.
				Config: defaultRouteConfig(slug, ""),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(defaultRouteResource, plancheck.ResourceActionDestroy),
				}},
				Check: checkRoute(t, c, &id, func(r map[string]any) error {
					if r["managed_by"] != nil || r["minimum_severity"] != "warning" || jsonValue(r["destination_entries"]) !=
						fmt.Sprintf(`[{"destination_id":%q,"severity_condition":"any"}]`, destination) {
						return fmt.Errorf("Default route %v after the destroy", r)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccDefaultRoute_import: imported by any id, the Default route plans without changes (C-33.FR-9, AC-7).
func TestAccDefaultRoute_import(t *testing.T) {
	c := accTest(t)
	keepDefaultRoute(t, c)
	slug := "tf-acc-" + randomString(8)
	config := defaultRouteConfig(slug, `
  destination_entries = [{ destination_id = muster_mattermost_destination.this.id, severity_condition = "critical" }]
  deliver_to_teams    = true
  policy = {
    storm_threshold = 30
    reminders       = { enabled = false }
  }`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: config},
			{Config: config, ResourceName: defaultRouteResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID, ImportStateId: "anything"},
			{Config: config, ResourceName: defaultRouteResource, ImportState: true, ImportStateId: "default",
				ImportStateVerify: true},
		},
	})
}

func builtinProfileID(t *testing.T, c *client.Client, key string) string {
	t.Helper()
	params := &gen.ListMessageProfilesParams{}
	for {
		page, err := c.ListMessageProfilesWithResponse(cleanupContext(), params)
		if err != nil {
			t.Fatal(err)
		}
		checkResponse(t, page.HTTPResponse, page.Body)
		for _, p := range page.JSON200.Items {
			if mark(p.SystemKey) == key {
				return p.Id
			}
		}
		next := mark(page.JSON200.NextCursor)
		if next == "" {
			t.Fatalf("no built-in profile %q", key)
		}
		params.Cursor = &next
	}
}

// Configure a real assignment, outside the provider, before importing it.
// Import must leave the ETag unchanged. A marker-only apply preserves all layers.
func TestAccMessageProfileDefaultRoute(t *testing.T) {
	c := accTest(t)
	before := keepDefaultRoute(t, c)
	id := before["id"].(string)
	compact := builtinProfileID(t, c, "compact")
	detailed := builtinProfileID(t, c, "detailed")
	t.Cleanup(func() {
		changeRoute(t, c, id, func(in map[string]any) {
			in["message_profile"] = map[string]any{"route_override": map[string]any{}, "route_channels": map[string]any{}}
		})
		changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = before["message_profile"] })
	})
	changeRoute(t, c, id, func(in map[string]any) {
		in["managed_by"] = nil
		in["message_profile"] = map[string]any{"profile_id": compact,
			"route_override": map[string]any{"thread": map[string]any{"limit": 3}},
			"route_channels": map[string]any{"telegram": map[string]any{"thread": map[string]any{"limit": 1}}}}
	})
	configured, etag := readRoute(t, c, id)
	audit := latestProfileAudit(t, c, id)
	if configured["managed_by"] != nil {
		t.Fatal("fixture has a management mark")
	}
	omitted := acctest.ProviderConfig + defaultRouteHCL(" ")
	reset := acctest.ProviderConfig + defaultRouteHCL("  message_profile = { inherit = true }")
	explicit := acctest.ProviderConfig + defaultRouteHCL(fmt.Sprintf("  message_profile = { profile_id = %q }", compact))
	empty := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	changed := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(defaultRouteResource, plancheck.ResourceActionUpdate)}}
	edit := func() {
		changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = map[string]any{"profile_id": detailed} })
	}
	var released map[string]any
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: omitted, ResourceName: defaultRouteResource, ImportState: true, ImportStateId: "default", ImportStatePersist: true},
			{PreConfig: func() {
				got, tag := readRoute(t, c, id)
				if tag != etag || got["managed_by"] != nil || latestProfileAudit(t, c, id) != audit {
					t.Fatal("import wrote the Default route")
				}
			}, Config: omitted, ConfigPlanChecks: changed, Check: checkRoute(t, c, &id, func(r map[string]any) error {
				if r["managed_by"] != "terraform" {
					return fmt.Errorf("missing terraform mark")
				}
				return unchangedBut(t, configured, r)
			})},
			{Config: omitted, ConfigPlanChecks: empty},
			{Config: reset, ConfigPlanChecks: changed, Check: checkRoute(t, c, &id, func(r map[string]any) error {
				p := r["message_profile"].(map[string]any)
				if p["profile_id"] != nil || p["route_override"] != nil || p["route_channels"] != nil {
					return fmt.Errorf("local differences survived reset: %v", p)
				}
				return unchangedBut(t, configured, r, "message_profile")
			})},
			{Config: reset, ConfigPlanChecks: empty},
			{Config: explicit, ConfigPlanChecks: changed},
			{PreConfig: edit, Config: explicit, ConfigPlanChecks: changed, Check: helperresource.TestCheckResourceAttr(defaultRouteResource, "message_profile.profile_id", compact)},
			{PreConfig: edit, Config: omitted, ConfigPlanChecks: empty, Check: checkRoute(t, c, &id, func(r map[string]any) error {
				released = r
				if r["managed_by"] != "terraform" || r["message_profile"].(map[string]any)["profile_id"] != detailed {
					return fmt.Errorf("omission undid drift")
				}
				return nil
			})},
			{Config: acctest.ProviderConfig, Check: checkRoute(t, c, &id, func(r map[string]any) error {
				if r["managed_by"] != nil {
					return fmt.Errorf("mark survived destroy")
				}
				return unchangedBut(t, released, r)
			})},
		},
	})
}

func latestProfileAudit(t *testing.T, c *client.Client, id string) string {
	t.Helper()
	r, err := c.ListAuditLogWithResponse(cleanupContext(), &gen.ListAuditLogParams{
		ResourceId: &id, Limit: new(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, r.HTTPResponse, r.Body)
	if len(r.JSON200.Items) != 1 || mark(r.JSON200.Items[0].ResourceId) != id {
		t.Fatalf("missing Audit log entry for %s", id)
	}
	return r.JSON200.Items[0].Id
}

// Take a separate API review while the same change and dependencies are
// current. The CLI's private data never leaves its plan file.
func reviewedAssignment(t *testing.T, c *client.Client, id, etag, target string) gen.ConfirmedProfileChange {
	t.Helper()
	op := gen.ProfileChange{Action: gen.AssignRoute, RouteId: &id}
	if target == "" {
		op.ProfileId.SetNull()
	} else {
		op.ProfileId.Set(target)
	}
	return reviewedRouteChange(t, c, etag, op)
}

func reviewedRouteChange(t *testing.T, c *client.Client, etag string, op gen.ProfileChange) gen.ConfirmedProfileChange {
	t.Helper()
	op.ManagedBy.Set("terraform")
	r, err := c.AnalyzeMessageProfileChangeWithResponse(cleanupContext(), &gen.AnalyzeMessageProfileChangeParams{IfMatch: &etag}, op)
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != http.StatusOK || r.JSON200 == nil || !r.JSON200.Complete || r.JSON200.Etag != etag || r.JSON200.Confirmation == nil {
		t.Fatalf("incomplete Route analysis, status %d", r.StatusCode())
	}
	return gen.ConfirmedProfileChange{Change: op, Confirmation: r.JSON200.Confirmation}
}

func checkRefusedAssignment(t *testing.T, c *client.Client, before map[string]any, tag, audit string) {
	t.Helper()
	id := before["id"].(string)
	got, current := readRoute(t, c, id)
	if current != tag || got["managed_by"] != before["managed_by"] || jsonValue(got) != jsonValue(before) || latestProfileAudit(t, c, id) != audit {
		t.Fatal("a refused operation changed the Route, its ETag, management mark or Audit log")
	}
}

func applyRefusedAssignment(t *testing.T, c *client.Client, etag string, review gen.ConfirmedProfileChange, status int) {
	t.Helper()
	r, err := c.ApplyMessageProfileChangeWithResponse(cleanupContext(), &gen.ApplyMessageProfileChangeParams{IfMatch: etag}, review)
	if err != nil {
		t.Fatal("request to confirm the saved assignment failed")
	}
	if r.StatusCode() != status {
		t.Fatalf("confirming the saved assignment returned %d, want %d", r.StatusCode(), status)
	}
}

// This exercises a second identity. The separate saved-plan check withdraws
// the original Service account's rights between CLI processes in muster dev.
func TestAccMessageProfileDeniedApply(t *testing.T) {
	c := accTest(t)
	responder, err := client.New(client.Config{Endpoint: c.Endpoint, Token: acctest.ResponderToken(), Version: "acc"})
	if err != nil {
		t.Fatal(err)
	}
	id := createRoute(t, c, "tf-acc-"+randomString(8))
	before, tag := readRoute(t, c, id)
	audit := latestProfileAudit(t, c, id)
	review := reviewedAssignment(t, c, id, tag, builtinProfileID(t, c, "compact"))
	applyRefusedAssignment(t, responder, tag, review, http.StatusForbidden)
	checkRefusedAssignment(t, c, before, tag, audit)
	changeRoute(t, c, id, func(in map[string]any) { in["description"] = "Changed after review" })
	edited, current := readRoute(t, c, id)
	if current == tag {
		t.Fatal("fixture did not change the ETag")
	}
	audit = latestProfileAudit(t, c, id)
	applyRefusedAssignment(t, c, tag, review, http.StatusPreconditionFailed)
	checkRefusedAssignment(t, c, edited, current, audit)
}

// A Route review includes the Organization revision. No Route write between
// plan and apply means that the Route ETag alone cannot protect this change.
func TestAccMessageProfileStaleDefault(t *testing.T) {
	c := accTest(t)
	org := keepOrganization(t, c)
	route := keepDefaultRoute(t, c)
	id := route["id"].(string)
	next := builtinProfileID(t, c, "detailed")
	if next == *org.DefaultMessageProfileId {
		next = builtinProfileID(t, c, "compact")
	}
	t.Cleanup(func() {
		changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = route["message_profile"] })
	})
	changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = map[string]any{"profile_id": next} })
	omitted := acctest.ProviderConfig + defaultRouteHCL(" ")
	reset := acctest.ProviderConfig + defaultRouteHCL("  message_profile = { inherit = true }")
	var original, audit string
	var before map[string]any
	var review gen.ConfirmedProfileChange
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: omitted},
			{Config: reset, ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				changeBetweenPlanAndApply(func() {
					before, original = readRoute(t, c, id)
					audit = latestProfileAudit(t, c, id)
					review = reviewedAssignment(t, c, id, original, "")
					changeOrganization(t, c, func(in *gen.OrganizationInput) { in.DefaultMessageProfileId = &next })
				}),
			}}, ExpectError: regexp.MustCompile(`(?s)Provider\s+produced\s+inconsistent\s+final\s+plan.*\.profile_change_id`)},
			{PreConfig: func() {
				checkRefusedAssignment(t, c, before, original, audit)
				applyRefusedAssignment(t, c, original, review, http.StatusConflict)
				checkRefusedAssignment(t, c, before, original, audit)
			}, Config: reset, Check: checkRoute(t, c, &id, func(r map[string]any) error {
				if r["message_profile"].(map[string]any)["profile_id"] != nil || r["managed_by"] != "terraform" {
					return fmt.Errorf("fresh plan did not restore inheritance and the mark")
				}
				return nil
			})},
			{Config: reset, ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
	})
}
