// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestMessageProfileSavedDestroy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{
		{"atomic", http.StatusOK, ""},
		{"new-dependent", http.StatusConflict, "409"},
		{"incomplete", http.StatusUnprocessableEntity, "needs replacements"},
		{"missing-review", http.StatusBadRequest, "no matching confirmation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			var calls profileCalls
			op := map[string]any{"action": "delete_profile", "profile_id": "MP1", "default_profile_id": "MP2",
				"replacements":    []any{map[string]any{"route_id": "RT1", "profile_id": nil}, map[string]any{"route_id": "RT2", "profile_id": "MP2"}},
				"reset_route_ids": []any{"RT3"}}
			impact := map[string]any{"etag": `"1"`, "action": "delete_profile", "target_id": "MP1", "complete": true,
				"new_default_profile_id": "MP2", "confirmation": "opaque-test-review", "routes": []any{
					map[string]any{"id": "RT1", "effect": "replace"}, map[string]any{"id": "RT2", "effect": "replace"}, map[string]any{"id": "RT3", "effect": "reset"}}}
			if tc.name == "incomplete" {
				impact["complete"] = false
				delete(impact, "confirmation")
			}
			calls.handlers(t, mux, op, impact, tc.status, func() {})
			f := profileServer(t, mux)
			h := fakeHarness(t, "muster_message_profile", f)
			state := h.state(map[string]any{"id": "MP1", "etag": `"1"`, "name": "Operations", "managed_by": "terraform",
				"default_profile_id": "MP2", "reset_route_ids": []any{"RT3"},
				"replacements": []any{map[string]any{"route_id": "RT1", "inherit": true}, map[string]any{"route_id": "RT2", "profile_id": "MP2"}}})
			req := profilePlanRequest(t, h, "muster_message_profile", state, nil)
			plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "incomplete" {
				checkProfileDiagnostics(t, plan.Diagnostics, tc.want)
				if calls.apply.Load() != 0 {
					t.Fatal("incomplete analysis changed a profile")
				}
				return
			}
			report := checkProfileDiagnostics(t, plan.Diagnostics, "")
			for _, s := range []string{"MP2", "RT1", "RT2", "RT3"} {
				if !strings.Contains(report, s) {
					t.Fatalf("missing %s", s)
				}
			}
			var confirmations int32 = 1
			if tc.name == "missing-review" {
				plan.PlannedPrivate = nil
				confirmations = 0
			}
			resp := applyProfilePlan(t, f, req, plan, tc.want)
			if calls.preview.Load() != 1 || calls.apply.Load() != confirmations {
				t.Fatal("unexpected number of writes or analyses")
			}
			raw, err := resp.NewState.Unmarshal(h.typ)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && !raw.IsNull() || tc.want != "" && !raw.Equal(state.Raw) {
				t.Error("incorrect destroy state")
			}
		})
	}
}

func TestMessageProfileAdoptDefaultRoute(t *testing.T) {
	routes := newFakeRouting(t)
	routes.objects[fakeDefaultRoute]["message_profile"] = map[string]any{"profile_id": "MP1",
		"route_override": map[string]any{"thread": map[string]any{"limit": 2}}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/routes", routes.listRoutes)
	mux.HandleFunc("PUT /api/v1/routes/{id}", routes.routeObject)
	var calls profileCalls
	calls.handlers(t, mux, map[string]any{"action": "assign_route", "route_id": fakeDefaultRoute, "profile_id": nil, "managed_by": "terraform"},
		map[string]any{"action": "assign_route", "target_id": fakeDefaultRoute, "etag": `"1"`, "complete": true, "confirmation": "opaque-test-review",
			"routes": []any{map[string]any{"id": fakeDefaultRoute, "effect": "replace", "before": routes.objects[fakeDefaultRoute]["message_profile"]}}}, http.StatusOK, func() {})
	f := profileServer(t, mux)
	h := fakeHarness(t, "muster_default_route", f)
	_, d := h.create(map[string]any{"message_profile": map[string]any{"inherit": true}})
	hasError(t, d, "terraform import muster_default_route.this")
	if routes.writeCount() != 0 || calls.apply.Load() != 0 {
		t.Fatal("destructive adoption wrote before import")
	}
	state, d := h.create(map[string]any{"description": "adopted"})
	mustOK(t, d)
	if routes.lastWrite(http.MethodPut).body["message_profile"] != nil || stringAt(t, state, path.Root("message_profile").AtName("profile_id")).ValueString() != "MP1" {
		t.Error("adoption overwrote the server assignment")
	}
	mustOK(t, h.delete(state))
	if _, ok := routes.lastWrite(http.MethodPut).body["message_profile"]; ok {
		t.Error("singleton destroy wrote an assignment")
	}
}

func TestMessageProfileOrganizationAdoption(t *testing.T) {
	org := organizationObject()
	org["default_message_profile_id"] = "MP1"
	org["message_label_exclusions"] = []string{"k8s.*"}
	org["etag"] = `"1"`
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/organization", func(w http.ResponseWriter, _ *http.Request) { fakeJSON(w, http.StatusOK, `"1"`, org) })
	var calls profileCalls
	calls.handlers(t, mux, map[string]any{"action": "change_default", "default_profile_id": "MP2", "managed_by": "terraform"},
		map[string]any{"action": "change_default", "target_id": "RG1", "etag": `"1"`, "complete": true, "confirmation": "opaque-test-review",
			"routes": []any{map[string]any{"id": "RT1", "effect": "pin"}}}, http.StatusOK, func() {})
	f := profileServer(t, mux)
	h := fakeHarness(t, "muster_organization", f)
	_, d := h.create(map[string]any{"default_message_profile_id": "MP2"})
	hasError(t, d, "terraform import muster_organization.this")
	if calls.apply.Load() != 0 {
		t.Fatal("adoption pinned Routes")
	}
	state, d := h.importAndRead("default")
	mustOK(t, d)
	if got := attribute[types.List](t, state, path.Root("message_label_exclusions")); len(got.Elements()) != 1 {
		t.Fatalf("lost exclusions %v", got)
	}
	cfg := map[string]any{"default_message_profile_id": "MP2", "name": "new name"}
	req := profilePlanRequest(t, h, "muster_organization", state, cfg)
	plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	checkProfileDiagnostics(t, plan.Diagnostics, "one Message profile operation")
	if calls.preview.Load() != 1 || calls.apply.Load() != 0 {
		t.Fatal("combined proposal reached the server")
	}
}

func TestMessageProfileTransfer(t *testing.T) {
	mux := http.NewServeMux()
	var calls profileCalls
	calls.handlers(t, mux, map[string]any{"action": "transfer_profile", "profile_id": "MP1", "owning_team_id": "TM1", "managed_by": "terraform"},
		map[string]any{"action": "transfer_profile", "target_id": "MP1", "etag": `"1"`, "complete": true, "confirmation": "opaque-test-review"}, http.StatusOK, func() {})
	f := profileServer(t, mux)
	h := fakeHarness(t, "muster_message_profile", f)
	cfg := map[string]any{"name": "Operations", "document": profileDocumentConfig(), "owning_team_id": "TM1"}
	state := h.state(map[string]any{"id": "MP1", "etag": `"1"`, "name": "Operations", "document": profileDocumentConfig(), "managed_by": "terraform"})
	req := profilePlanRequest(t, h, "muster_message_profile", state, cfg)
	plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	checkProfileDiagnostics(t, plan.Diagnostics, "")
	if calls.preview.Load() != 1 {
		t.Fatal("transfer not analyzed")
	}
	var values map[string]tftypes.Value
	if err := state.Raw.As(&values); err != nil {
		t.Fatal(err)
	}
	values["etag"] = tftypes.NewValue(tftypes.String, `"2"`)
	req.PriorState = profileDynamic(t, tftypes.NewValue(h.typ, values))
	applyProfilePlan(t, f, req, plan, "no matching confirmation")
	if calls.apply.Load() != 0 {
		t.Fatal("changed target ETag accepted")
	}
}
