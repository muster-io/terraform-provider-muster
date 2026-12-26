// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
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
	req := profilePlanRequest(t, h, "muster_default_route", h.nullState(), map[string]any{"message_profile": map[string]any{"inherit": true}})
	plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	checkProfileDiagnostics(t, plan.Diagnostics, "terraform import muster_default_route.this")
	if routes.writeCount() != 0 || calls.preview.Load() != 0 || calls.apply.Load() != 0 {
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

func TestMessageProfileOwnerAdoption(t *testing.T) {
	routes := newFakeRouting(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/routes", routes.listRoutes)
	mux.HandleFunc("PUT /api/v1/routes/{id}", routes.routeObject)
	f := profileServer(t, mux)
	h := fakeHarness(t, "muster_default_route", f)
	cfg := map[string]any{"owning_team_id": "TM1"}
	req := profilePlanRequest(t, h, "muster_default_route", h.nullState(), cfg)
	plan := func(want string) *tfprotov6.PlanResourceChangeResponse {
		t.Helper()
		resp, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		checkProfileDiagnostics(t, resp.Diagnostics, want)
		return resp
	}

	// On an active server a missing document may mean missing rights.
	plan("Cannot read the Route's Message profile")
	f.failNext(http.MethodGet, "/message-profile-upgrade", http.StatusForbidden, "forbidden", "")
	plan("403")
	f.failNext(http.MethodGet, "/message-profile-upgrade", http.StatusNotFound, "not_found", "")
	legacy := plan("")
	applyProfilePlan(t, f, req, legacy, "terraform import muster_default_route.this")
	if routes.writeCount() != 0 {
		t.Fatal("a legacy plan changed the owner after activation")
	}
	f.failNext(http.MethodGet, "/message-profile-upgrade", http.StatusNotFound, "not_found", "")
	legacy = plan("")
	f.failNext(http.MethodGet, "/message-profile-upgrade", http.StatusNotImplemented, "not_implemented", "")
	applyProfilePlan(t, f, req, legacy, "")
	if routes.writeCount() != 1 || routes.lastWrite(http.MethodPut).body["owning_team_id"] != "TM1" {
		t.Fatal("legacy adoption did not set the owner")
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
	adopt := profilePlanRequest(t, h, "muster_organization", h.nullState(), map[string]any{"default_message_profile_id": "MP2"})
	refused, err := profileProtocol(t, f).PlanResourceChange(t.Context(), adopt)
	if err != nil {
		t.Fatal(err)
	}
	checkProfileDiagnostics(t, refused.Diagnostics, "terraform import muster_organization.this")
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
	if calls.preview.Load() != 0 || calls.apply.Load() != 0 {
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

func TestMessageProfileSafeAdoption(t *testing.T) {
	for _, name := range []string{"muster_default_route", "muster_organization"} {
		for _, drift := range []bool{false, true} {
			t.Run(name+map[bool]string{true: "-drift", false: "-unchanged"}[drift], func(t *testing.T) {
				mux := http.NewServeMux()
				cfg := map[string]any{"default_message_profile_id": "MP2"}
				op := map[string]any{"action": "change_default", "default_profile_id": "MP2", "managed_by": "terraform"}
				impact := map[string]any{"action": "change_default", "etag": `"1"`, "complete": true, "confirmation": "opaque-test-review",
					"routes": []any{map[string]any{"id": "RT1", "effect": "follow"}}}
				obj := organizationObject()
				obj["default_message_profile_id"] = "MP1"
				read, write := "/api/v1/organization", "/api/v1/organization"
				if name == "muster_default_route" {
					routes := newFakeRouting(t)
					obj = routes.objects[fakeDefaultRoute]
					obj["message_profile"] = map[string]any{"profile_id": "MP1"}
					cfg = map[string]any{"message_profile": map[string]any{"profile_id": "MP2"}}
					op = map[string]any{"action": "assign_route", "route_id": fakeDefaultRoute, "profile_id": "MP2", "managed_by": "terraform"}
					impact["action"] = "assign_route"
					impact["routes"] = []any{map[string]any{"id": fakeDefaultRoute, "effect": "replace", "before": obj["message_profile"]}}
					read, write = "/api/v1/routes", "/api/v1/routes/"+fakeDefaultRoute
				}
				var changed atomic.Bool
				var writes atomic.Int32
				mux.HandleFunc("GET "+read, func(w http.ResponseWriter, _ *http.Request) {
					item := maps.Clone(obj)
					item["etag"] = `"1"`
					if changed.Load() {
						item["etag"] = `"2"`
						if name == "muster_default_route" {
							item["message_profile"] = map[string]any{"profile_id": "MP3"}
						} else {
							item["default_message_profile_id"] = "MP3"
						}
					}
					if name == "muster_default_route" {
						item = map[string]any{"items": []any{item}}
					}
					fakeJSON(w, http.StatusOK, "", item)
				})
				mux.HandleFunc("PUT "+write, func(w http.ResponseWriter, r *http.Request) {
					writes.Add(1)
					if r.Header.Get("If-Match") != `"1"` {
						t.Error("adoption used a fresh ETag")
					}
					if changed.Load() {
						fakeProblem(w, http.StatusPreconditionFailed, "changed", "")
						return
					}
					var input map[string]any
					if json.NewDecoder(r.Body).Decode(&input) != nil || input["managed_by"] != "terraform" {
						t.Error("missing adoption mark")
					}
					result := maps.Clone(obj)
					for key, value := range cfg {
						if jsonValue(input[key]) != jsonValue(value) {
							t.Error("missing proposed assignment")
						}
						result[key] = value
					}
					result["managed_by"], result["etag"] = "terraform", `"2"`
					fakeJSON(w, http.StatusOK, `"2"`, result)
				})
				var calls profileCalls
				calls.handlers(t, mux, op, impact, http.StatusOK, func() {})
				f := profileServer(t, mux)
				h := fakeHarness(t, name, f)
				req := profilePlanRequest(t, h, name, h.nullState(), cfg)
				plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				checkProfileDiagnostics(t, plan.Diagnostics, "terraform import "+name+".this")
				if name == "muster_default_route" {
					cfg["message_profile"] = map[string]any{"inherit": true}
					req = profilePlanRequest(t, h, name, h.nullState(), cfg)
					plan, err = profileProtocol(t, f).PlanResourceChange(t.Context(), req)
					if err != nil {
						t.Fatal(err)
					}
					checkProfileDiagnostics(t, plan.Diagnostics, "terraform import "+name+".this")
				}
				if calls.preview.Load() != 0 || writes.Load() != 0 {
					t.Fatal("adoption analyzed or changed an assignment")
				}
				for key := range cfg {
					cfg[key] = obj[key]
				}
				req = profilePlanRequest(t, h, name, h.nullState(), cfg)
				plan, err = profileProtocol(t, f).PlanResourceChange(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				checkProfileDiagnostics(t, plan.Diagnostics, "")
				changed.Store(drift)
				want := ""
				if drift {
					want = "changed in Muster"
				}
				result := applyProfilePlan(t, f, req, plan, want)
				value, err := result.NewState.Unmarshal(h.typ)
				if err != nil || value.IsNull() != drift || writes.Load() != 1 || calls.preview.Load() != 0 || calls.apply.Load() != 0 {
					t.Fatal("incorrect adoption state, repeated analysis or unexpected write")
				}
			})
		}
	}
}

func TestMessageProfileReadAccess(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/organization", func(w http.ResponseWriter, _ *http.Request) {
		fakeJSON(w, http.StatusOK, `"1"`, organizationObject())
	})
	mux.HandleFunc("PUT /api/v1/organization", func(http.ResponseWriter, *http.Request) {
		t.Error("hidden presentation was written")
	})
	f := profileServer(t, mux)
	h := fakeHarness(t, "muster_organization", f)
	for _, cfg := range []map[string]any{
		{"message_status_styles": map[string]any{}},
		{"message_label_exclusions": []any{}},
	} {
		req := profilePlanRequest(t, h, "muster_organization", h.nullState(), cfg)
		plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		checkProfileDiagnostics(t, plan.Diagnostics, "message-profiles:read")
		_, diags := h.create(cfg)
		hasError(t, diags, "message-profiles:read")
	}
}
