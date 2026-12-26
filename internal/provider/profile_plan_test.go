// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/muster-io/terraform-provider-muster/internal/provider"
)

func profileDynamic(t *testing.T, v tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	d, err := tfprotov6.NewDynamicValue(v.Type(), v)
	if err != nil {
		t.Fatal(err)
	}
	return &d
}

func profileProtocol(t *testing.T, f *fakeMuster) tfprotov6.ProviderServer {
	t.Helper()
	server := providerserver.NewProtocol6(provider.New("test")())()
	typ := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"endpoint": tftypes.String, "token": tftypes.String}}
	cfg := profileDynamic(t, tfValue(t, typ, map[string]any{"endpoint": f.srv.URL, "token": "mstr_sat_test"}))
	resp, err := server.ConfigureProvider(t.Context(), &tfprotov6.ConfigureProviderRequest{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	checkProfileDiagnostics(t, resp.Diagnostics, "")
	return server
}

func checkProfileDiagnostics(t *testing.T, ds []*tfprotov6.Diagnostic, want string) string {
	t.Helper()
	var errors, report string
	for _, d := range ds {
		text := d.Summary + " " + d.Detail
		if strings.Contains(text, "opaque-test-review") {
			t.Fatal("confirmation leaked")
		}
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			errors += text
		} else {
			report += text
		}
	}
	if want == "" && errors != "" || want != "" && !strings.Contains(errors, want) {
		t.Fatalf("expected %q, got %q", want, errors)
	}
	return report
}

func profilePlanRequest(t *testing.T, h *harness, name string, state tfsdk.State, cfg map[string]any) *tfprotov6.PlanResourceChangeRequest {
	t.Helper()
	config, proposed := h.nullState().Raw, h.nullState().Raw
	if cfg != nil {
		config = h.config(cfg).Raw
		var prior map[string]tftypes.Value
		if !state.Raw.IsNull() {
			if err := state.Raw.As(&prior); err != nil {
				t.Fatal(err)
			}
		}
		proposed = planOf(t, h.sch.Attributes, h.typ, cfg, prior)
	}
	return &tfprotov6.PlanResourceChangeRequest{TypeName: name, PriorState: profileDynamic(t, state.Raw),
		Config: profileDynamic(t, config), ProposedNewState: profileDynamic(t, proposed)}
}

// Carry the exact byte strings across protocol servers. Neither an in-memory
// cache nor the original resource implementation can participate in apply.
func applyProfilePlan(t *testing.T, f *fakeMuster, req *tfprotov6.PlanResourceChangeRequest,
	plan *tfprotov6.PlanResourceChangeResponse, want string) *tfprotov6.ApplyResourceChangeResponse {
	t.Helper()
	resp, err := profileProtocol(t, f).ApplyResourceChange(t.Context(), &tfprotov6.ApplyResourceChangeRequest{
		TypeName: req.TypeName, PriorState: req.PriorState, Config: req.Config, PlannedState: plan.PlannedState, PlannedPrivate: plan.PlannedPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	checkProfileDiagnostics(t, resp.Diagnostics, want)
	return resp
}

type profileCalls struct {
	preview, apply atomic.Int32
	rateLimit      bool
}

func (c *profileCalls) handlers(t *testing.T, mux *http.ServeMux, op map[string]any, impact map[string]any, status int, commit func()) {
	t.Helper()
	check := func(r *http.Request, confirm bool) {
		if r.Header.Get("If-Match") != `"1"` {
			t.Error("changed If-Match")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if confirm {
			if body["confirmation"] != "opaque-test-review" {
				t.Error("missing saved confirmation")
			}
			body, _ = body["change"].(map[string]any)
		}
		if jsonValue(body) != jsonValue(op) {
			t.Errorf("operation %v, want %v", body, op)
		}
	}
	mux.HandleFunc("POST /api/v1/message-profile-changes/preview", func(w http.ResponseWriter, r *http.Request) {
		c.preview.Add(1)
		check(r, false)
		fakeJSON(w, http.StatusOK, `"1"`, impact)
	})
	var first atomic.Pointer[[]byte]
	mux.HandleFunc("POST /api/v1/message-profile-changes", func(w http.ResponseWriter, r *http.Request) {
		n := c.apply.Add(1)
		if c.rateLimit {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error("cannot read the submitted confirmation")
			}
			if n == 1 {
				first.Store(&raw)
			} else if saved := first.Load(); saved == nil || !bytes.Equal(*saved, raw) {
				t.Error("rate limit changed the request body")
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		check(r, true)
		if c.rateLimit && n == 1 {
			w.Header().Set("Retry-After", "0")
			fakeProblem(w, http.StatusTooManyRequests, "rate_limited", "")
			return
		}
		if status == http.StatusForbidden {
			routeProblem(w, status, "forbidden", "opaque-test-review", nil)
			return
		}
		if status != http.StatusOK {
			fakeProblem(w, status, "profile_change_refused", "")
			return
		}
		commit()
		fakeJSON(w, http.StatusOK, `"1"`, map[string]any{"action": op["action"], "applied": true, "etag": `"1"`})
	})
}

func TestMessageProfileOwnerProjection(t *testing.T) {
	routes := newFakeRouting(t)
	presentation := map[string]any{"profile_id": "MP1", "route_override": map[string]any{
		"changes": []any{map[string]any{"id": "MB1", "settings": map[string]any{"labels": []string{"zone"}}}}}}
	obj := routes.objects[fakeDefaultRoute]
	obj["message_profile"], obj["own_message_labels"], obj["message_labels"] = presentation, true, []string{"zone"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/routes", routes.listRoutes)
	mux.HandleFunc("GET /api/v1/routes/{id}", routes.routeObject)
	mux.HandleFunc("GET /api/v1/message-profiles/MP1", func(w http.ResponseWriter, _ *http.Request) {
		fakeJSON(w, http.StatusOK, `"1"`, map[string]any{"id": "MP1", "document": map[string]any{
			"blocks": []any{map[string]any{"id": "MB1", "kind": "labels", "settings": map[string]any{}}},
		}})
	})
	op := map[string]any{"action": "change_route_owner", "route_id": fakeDefaultRoute, "owning_team_id": "TM1", "managed_by": "terraform"}
	after := map[string]any{"profile_id": "MP1", "route_override": presentation["route_override"], "message_labels": []string{"pod"}, "owning_team_id": "TM1"}
	impact := map[string]any{"action": op["action"], "etag": `"1"`, "complete": true, "confirmation": "opaque-test-review",
		"routes": []any{map[string]any{"id": fakeDefaultRoute, "effect": "owner", "after": after}}}
	var calls profileCalls
	calls.handlers(t, mux, op, impact, http.StatusOK, func() {
		routes.change(fakeDefaultRoute, func(o map[string]any) {
			o["owning_team_id"], o["managed_by"] = "TM1", "terraform"
		})
	})
	f := profileServer(t, mux)
	h := fakeHarness(t, "muster_default_route", f)
	state, d := h.importAndRead("default")
	mustOK(t, d)
	cfg := map[string]any{"owning_team_id": "TM1"}
	req := profilePlanRequest(t, h, "muster_default_route", state, cfg)
	plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	report := checkProfileDiagnostics(t, plan.Diagnostics, "")
	if !strings.Contains(report, "pod") || !strings.Contains(report, "zone") {
		t.Fatal("the plan warning hid a stored or projected selection")
	}
	result := applyProfilePlan(t, f, req, plan, "")
	planned, err := plan.PlannedState.Unmarshal(h.typ)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := result.NewState.Unmarshal(h.typ)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []tftypes.Value{planned, raw} {
		got := tfsdk.State{Raw: value, Schema: h.sch}
		if !attribute[types.Bool](t, got, path.Root("own_message_labels")).ValueBool() ||
			stringAt(t, got, path.Root("message_labels").AtListIndex(0)).ValueString() != "zone" ||
			!attribute[types.Object](t, state, path.Root("message_profile")).Equal(attribute[types.Object](t, got, path.Root("message_profile"))) {
			t.Fatal("owner-only change altered the Route's read representation")
		}
	}
	if calls.preview.Load() != 1 || calls.apply.Load() != 1 || routes.writeCount() != 0 {
		t.Fatal("owner change did not use a single confirmed operation")
	}
}

func TestMessageProfileSavedRoutePlan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{
		{"committed", http.StatusOK, ""},
		{"rate-limited", http.StatusOK, ""},
		{"server-error", http.StatusInternalServerError, "500"},
		{"target", http.StatusPreconditionFailed, "changed in Muster"},
		{"default", http.StatusConflict, "409"},
		{"permission", http.StatusForbidden, "403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := newFakeRouting(t)
			assignment := map[string]any{"profile_id": "MP1", "route_override": map[string]any{
				"order": []string{"MB1"}, "thread": map[string]any{"limit": 2}}}
			routes.objects[fakeDefaultRoute]["message_profile"] = assignment
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/routes", routes.listRoutes)
			mux.HandleFunc("GET /api/v1/routes/{id}", routes.routeObject)
			op := map[string]any{"action": "assign_route", "route_id": fakeDefaultRoute, "profile_id": nil, "managed_by": "terraform"}
			before := map[string]any{"profile_id": "MP1", "route_override": assignment["route_override"],
				"legacy": map[string]bool{"labels": true}, "legacy_positions": map[string]any{"labels": map[string]any{"order": []string{"MB1"}}},
				"message_labels": []string{"app"}, "message_layout": map[string]any{"show_labels": true}}
			impact := map[string]any{"etag": `"1"`, "target_id": fakeDefaultRoute, "action": "assign_route", "complete": true,
				"confirmation": "opaque-test-review", "routes": []any{map[string]any{"id": fakeDefaultRoute, "effect": "replace", "before": before,
					"after": map[string]any{"profile_id": nil, "effective_profile_id": "MP2"}}}}
			calls := profileCalls{rateLimit: tc.name == "rate-limited"}
			calls.handlers(t, mux, op, impact, tc.status, func() {
				routes.change(fakeDefaultRoute, func(o map[string]any) {
					o["message_profile"] = map[string]any{"profile_id": nil}
					o["managed_by"] = "terraform"
					o["etag"] = `"2"`
				})
			})
			f := profileServer(t, mux)
			h := fakeHarness(t, "muster_default_route", f)
			state, d := h.importAndRead("default")
			mustOK(t, d)
			if calls.apply.Load() != 0 || !stringAt(t, state, path.Root("managed_by")).IsNull() {
				t.Fatal("import wrote a mark")
			}
			omitted, err := h.modifyPlan(state, map[string]any{})
			if err != nil || omitted.Raw.Equal(state.Raw) {
				t.Fatalf("unmarked import needs an apply: %v", err)
			}
			cfg := map[string]any{"message_profile": map[string]any{"inherit": true}}
			req := profilePlanRequest(t, h, "muster_default_route", state, cfg)
			plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			report := checkProfileDiagnostics(t, plan.Diagnostics, "")
			for _, loss := range []string{"order", "legacy_positions", "thread", "message_labels", "message_layout", "MP1", "MP2"} {
				if !strings.Contains(report, loss) {
					t.Errorf("missing %s in review", loss)
				}
			}
			if len(plan.PlannedPrivate) == 0 {
				t.Fatal("no saved confirmation")
			}
			if tc.status == http.StatusOK {
				req.PriorPrivate = plan.PlannedPrivate
				plan, err = profileProtocol(t, f).PlanResourceChange(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				checkProfileDiagnostics(t, plan.Diagnostics, "")
			}
			result := applyProfilePlan(t, f, req, plan, tc.want)
			attempts := int32(1)
			if calls.rateLimit {
				attempts++
			}
			if calls.preview.Load() != 1 || calls.apply.Load() != attempts {
				t.Fatalf("analyses %d, writes %d, expected 1 and %d", calls.preview.Load(), calls.apply.Load(), attempts)
			}
			raw, err := result.NewState.Unmarshal(h.typ)
			if err != nil {
				t.Fatal(err)
			}
			if tc.status != http.StatusOK {
				if !raw.Equal(state.Raw) {
					t.Fatal("failed confirmation changed state")
				}
				return
			}
			committed := tfsdk.State{Raw: raw, Schema: h.sch}
			if stringAt(t, committed, path.Root("etag")).ValueString() != `"2"` || stringAt(t, committed, path.Root("managed_by")).ValueString() != "terraform" {
				t.Fatal("stored the analysis instead of the committed Route")
			}
			empty, err := h.modifyPlan(committed, cfg)
			if err != nil || !empty.Raw.Equal(raw) {
				t.Fatalf("second plan: %v", err)
			}
		})
	}
}
