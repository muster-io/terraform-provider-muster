// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// fakeRouting is a fakeMuster that serves the Routes with the order and the ETag of their list, the Default route
// among them, the Route profiles and the Escalation chains, as muster dev answers them.
type fakeRouting struct {
	*fakeMuster
	// order is the Routes but the Default route, in evaluation order; listVersion the ETag of the list.
	order       []string
	listVersion int
}

const fakeDefaultRoute = "RT0000000000DF"

var fakeGroupKey = []any{"alertname", "severity", "cluster"}

// fakePolicy is the policy of a profile as muster dev reads it.
func fakePolicy(profile string) map[string]any {
	p := map[string]any{"ack_timeout": map[string]any{"enabled": true, "first_interval_seconds": 900.0},
		"auto_unacknowledge": false, "grace_period_seconds": 900.0, "language": "en",
		"reminders":             map[string]any{"cap_seconds": 86400.0, "enabled": true, "first_interval_seconds": 14400.0},
		"reopen_window_seconds": 900.0, "snooze_durations_seconds": []any{3600.0, 14400.0, 86400.0},
		"storm_threshold": 20.0, "templates": map[string]any{"ack_timeout_notice": nil, "line": nil, "root_message": nil},
		"thread_batching_window_seconds": 60.0, "urgent_rise_removes_ack": true}
	if profile == "informational" {
		p["ack_timeout"].(map[string]any)["enabled"] = false
		p["reminders"].(map[string]any)["enabled"] = false
		p["snooze_durations_seconds"] = []any{86400.0, 259200.0, 604800.0}
	}
	return p
}

func newFakeRouting(t *testing.T) *fakeRouting {
	t.Helper()
	f := &fakeRouting{fakeMuster: &fakeMuster{t: t, objects: map[string]map[string]any{}, version: map[string]int{},
		tokens: map[string][]map[string]any{}}, listVersion: 1}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/routes", f.listRoutes)
	mux.HandleFunc("POST /api/v1/routes", f.createRoute)
	mux.HandleFunc("/api/v1/routes/{id}", f.routeObject)
	mux.HandleFunc("PUT /api/v1/route-order", f.reorder)
	mux.HandleFunc("GET /api/v1/route-profiles", f.profiles)
	mux.HandleFunc("POST /api/v1/escalation-chains", f.createChain)
	mux.HandleFunc("/api/v1/escalation-chains/{id}", f.chainObject)
	f.srv = httptest.NewServer(f.failing(mux))
	t.Cleanup(f.srv.Close)
	o := map[string]any{"id": fakeDefaultRoute, "is_default": true, "created_at": "2026-11-29T10:00:00Z"}
	applyRouteWrite(o, map[string]any{"name": "Default", "description": "Takes every Alert no other Route took.",
		"matchers": []any{}, "group_key": fakeGroupKey, "policy": fakePolicy("paging")}, true)
	f.objects[fakeDefaultRoute], f.version[fakeDefaultRoute] = o, 1
	o["etag"] = f.etag(fakeDefaultRoute)
	return f
}

// applyRouteWrite stores a write of a Route as Muster reads it back: an omitted field keeps the stored one, or takes
// Muster's default on create; a template left out keeps the stored one, or is the built-in one on create; the entries
// are in the order of their ids, any without a condition; and the labels in the message are computed without labels
// of the Route's own.
func applyRouteWrite(o, body map[string]any, creating bool) {
	for _, k := range []string{"name", "matchers", "group_key"} {
		if v, ok := body[k]; ok {
			o[k] = v
		}
	}
	defaults := map[string]any{"description": "", "minimum_severity": "none", "destination_entries": []any{},
		"chain_entries": []any{}, "deliver_to_teams": false, "run_team_chains": true, "owning_team_id": nil,
		"own_message_labels": false, "managed_by": nil}
	for k, empty := range defaults {
		if v, ok := body[k]; ok {
			o[k] = v
		} else if creating {
			o[k] = empty
		}
	}
	for list, key := range map[string]string{"destination_entries": "destination_id", "chain_entries": "chain_id"} {
		entries := o[list].([]any)
		for _, e := range entries {
			if entry := e.(map[string]any); entry["severity_condition"] == nil {
				entry["severity_condition"] = "any"
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].(map[string]any)[key].(string) < entries[j].(map[string]any)[key].(string)
		})
	}
	if p, ok := body["policy"].(map[string]any); ok {
		stored, _ := o["policy"].(map[string]any)
		templates := map[string]any{"ack_timeout_notice": nil, "line": nil, "root_message": nil}
		if stored != nil {
			templates = stored["templates"].(map[string]any)
		}
		in, _ := p["templates"].(map[string]any)
		for k, v := range in {
			templates[k] = v
		}
		p["templates"] = templates
		o["policy"] = p
	}
	if o["own_message_labels"] == true {
		if labels, ok := body["message_labels"]; ok {
			o["message_labels"] = labels
		}
	} else {
		o["message_labels"] = []any{"cluster", "team", "namespace"}
	}
	o["urgent"] = o["minimum_severity"] == "critical"
	ids := []any{}
	for _, e := range o["destination_entries"].([]any) {
		ids = append(ids, e.(map[string]any)["destination_id"])
	}
	o["destination_ids"], o["destinations"], o["chains"] = ids, []any{}, []any{}
	o["owning_team"], o["storm_active"] = nil, false
	if o["open_alert_group_count"] == nil {
		o["open_alert_group_count"] = 0
	}
}

func (f *fakeRouting) listETag() string {
	return `"` + strconv.Itoa(f.listVersion) + `"`
}

// list is the Routes in evaluation order, the Default route last, each with its position.
func (f *fakeRouting) list() map[string]any {
	items := []any{}
	for i, id := range append(append([]string{}, f.order...), fakeDefaultRoute) {
		o := f.objects[id]
		o["position"] = i
		items = append(items, o)
	}
	return map[string]any{"items": items}
}

func (f *fakeRouting) listRoutes(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fakeJSON(w, http.StatusOK, f.listETag(), f.list())
}

func (f *fakeRouting) createRoute(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.body(r)
	id := f.newID("RT")
	o := map[string]any{"id": id, "is_default": false, "created_at": "2026-11-29T10:00:00Z"}
	applyRouteWrite(o, body, true)
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	f.order = append(f.order, id)
	f.listVersion++
	f.list()
	fakeJSON(w, http.StatusCreated, f.etag(id), o)
}

// routeProblem answers a problem of the type name, with the members of extra.
func routeProblem(w http.ResponseWriter, status int, name, detail string, extra map[string]any) {
	p := map[string]any{"type": "https://muster-io.github.io/muster/problems/" + name, "title": http.StatusText(status),
		"status": status, "detail": detail}
	for k, v := range extra {
		p[k] = v
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

// routeObject serves the reads, updates and deletes of a Route: the Default route has no Matchers and is never
// deleted, and a Route with open Alert Groups refuses its delete.
func (f *fakeRouting) routeObject(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	o, ok := f.objects[id]
	if !ok || !strings.HasPrefix(id, "RT") {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	f.list()
	ifMatch := r.Header.Get("If-Match")
	switch r.Method {
	case http.MethodGet:
		fakeJSON(w, http.StatusOK, f.etag(id), o)
	case http.MethodPut:
		body := f.body(r)
		if ifMatch != f.etag(id) {
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		}
		if matchers, _ := body["matchers"].([]any); o["is_default"] == true && len(matchers) > 0 {
			fakeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "/matchers")
			return
		}
		applyRouteWrite(o, body, false)
		f.version[id]++
		o["etag"] = f.etag(id)
		fakeJSON(w, http.StatusOK, f.etag(id), o)
	case http.MethodDelete:
		f.body(r)
		switch {
		case o["is_default"] == true:
			routeProblem(w, http.StatusConflict, "default-route-immutable", "The Default route is always last.", nil)
			return
		case ifMatch != "" && ifMatch != f.etag(id):
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		case o["open_alert_group_count"] != 0:
			routeProblem(w, http.StatusConflict, "route-has-open-alert-groups", "The Route still has open Alert "+
				"Groups; move them to the Default route first.",
				map[string]any{"open_alert_group_count": o["open_alert_group_count"]})
			return
		}
		delete(f.objects, id)
		f.order = slices.DeleteFunc(f.order, func(other string) bool { return other == id })
		f.listVersion++
		w.WriteHeader(http.StatusNoContent)
	default:
		fakeProblem(w, http.StatusMethodNotAllowed, "method", "")
	}
}

// reorder serves reorderRoutes: the ETag of the list, every Route but the Default route, each once.
func (f *fakeRouting) reorder(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.body(r)
	if r.Header.Get("If-Match") != f.listETag() {
		fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
		return
	}
	var ids []string
	for _, id := range body["route_ids"].([]any) {
		ids = append(ids, id.(string))
	}
	if slices.Contains(ids, fakeDefaultRoute) {
		routeProblem(w, http.StatusConflict, "default-route-immutable", "The Default route is always last.", nil)
		return
	}
	if strings.Join(slices.Sorted(slices.Values(ids)), " ") != strings.Join(slices.Sorted(slices.Values(f.order)), " ") {
		p := map[string]any{"type": "https://muster-io.github.io/muster/problems/validation-failed",
			"title": "Validation failed", "status": 422, "errors": []map[string]any{{"pointer": "/route_ids",
				"code": "route_set_mismatch"}}}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(p)
		return
	}
	f.order = ids
	f.listVersion++
	fakeJSON(w, http.StatusOK, f.listETag(), f.list())
}

func (f *fakeRouting) profiles(w http.ResponseWriter, _ *http.Request) {
	items := []any{}
	for _, id := range []string{"paging", "informational"} {
		items = append(items, map[string]any{"id": id, "name": id, "minimum_severity": "none", "urgent": false,
			"group_key": fakeGroupKey, "policy": fakePolicy(id)})
	}
	fakeJSON(w, http.StatusOK, "", map[string]any{"items": items})
}

// putRoute stores a Route as the web UI made it, last before the Default route.
func (f *fakeRouting) putRoute(name string, body map[string]any) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.newID("RT")
	o := map[string]any{"id": id, "is_default": false, "created_at": "2026-11-29T10:00:00Z"}
	in := map[string]any{"name": name, "matchers": []any{}, "group_key": fakeGroupKey,
		"policy": fakePolicy("informational")}
	for k, v := range body {
		in[k] = v
	}
	applyRouteWrite(o, in, true)
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	f.order = append(f.order, id)
	f.listVersion++
	return id
}

// changeOrder moves the Routes in Muster.
func (f *fakeRouting) changeOrder(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = ids
	f.listVersion++
}

func routeConfig(name string, extra map[string]any) map[string]any {
	cfg := map[string]any{"name": name, "matchers": []any{map[string]any{"label": "team", "op": "=",
		"value": "payments"}}, "profile": "paging"}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func TestRouteResource_schema(t *testing.T) {
	h := fakeHarness(t, "muster_route", newFakeRouting(t).fakeMuster)
	for _, name := range []string{"name", "matchers"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsRequired() {
			t.Errorf("%s is not required", name)
		}
	}
	for _, name := range []string{"description", "minimum_severity", "group_key", "destination_entries",
		"chain_entries", "deliver_to_teams", "run_team_chains", "own_message_labels", "policy", "profile"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsOptional() || !a.IsComputed() {
			t.Errorf("%s is not optional with a default", name)
		}
	}
	for _, name := range []string{"position", "urgent", "destination_ids", "chains", "destinations", "storm",
		"storm_active", "open_alert_group_count", "template_error", "is_default", "owning_team"} {
		if _, ok := h.sch.Attributes[name]; ok {
			t.Errorf("%s is an attribute", name)
		}
	}
	if !strings.Contains(h.sch.MarkdownDescription, "moveOpenAlertGroups") {
		t.Error("the documentation does not name moveOpenAlertGroups")
	}
	d := fakeHarness(t, "muster_default_route", newFakeRouting(t).fakeMuster)
	for _, sch := range []schema.Schema{h.sch, d.sch} {
		for _, key := range []string{"managed_by", "profile_change_id"} {
			if a := sch.Attributes[key]; a == nil || !a.IsComputed() || a.IsOptional() {
				t.Errorf("%s must be read-only", key)
			}
		}
	}
	for name, a := range d.sch.Attributes {
		if name != "id" && name != "etag" && name != "managed_by" && name != "profile_change_id" && (!a.IsOptional() || !a.IsComputed()) {
			t.Errorf("%s of the Default route is not optional and computed", name)
		}
	}
	for _, name := range []string{"name", "matchers", "profile", "position"} {
		if _, ok := d.sch.Attributes[name]; ok {
			t.Errorf("%s is an attribute of the Default route", name)
		}
	}
}

func TestRouteResource_noncanonicalOwner(t *testing.T) {
	for _, name := range []string{"muster_route", "muster_default_route"} {
		t.Run(name, func(t *testing.T) {
			f := newFakeRouting(t)
			h := fakeHarness(t, name, f.fakeMuster)
			cfg := map[string]any{}
			if name == "muster_route" {
				cfg = routeConfig("Payments", nil)
			}
			state, d := h.create(cfg)
			mustOK(t, d)
			writes := f.writeCount()
			cfg["owning_team_id"] = "tm000000000001"
			errorAt(t, h.validate(cfg, true), path.Root("owning_team_id"), "Noncanonical owning Team ID")
			_, d = h.update(state, cfg)
			errorAt(t, d, path.Root("owning_team_id"), "Noncanonical owning Team ID")
			if writes != f.writeCount() {
				t.Fatal("invalid owner reached the Route update")
			}
		})
	}
}

func TestRouteResource_profileReadAfterWrite(t *testing.T) {
	for _, resourceName := range []string{"muster_route", "muster_default_route"} {
		for _, failed := range []string{"/message-profiles", "/message-profiles/MP1"} {
			t.Run(resourceName+failed, func(t *testing.T) {
				routes := newFakeRouting(t)
				mux := http.NewServeMux()
				mux.HandleFunc("GET /api/v1/route-profiles", routes.profiles)
				mux.HandleFunc("GET /api/v1/message-profiles", func(w http.ResponseWriter, _ *http.Request) {
					fakeJSON(w, http.StatusOK, "", map[string]any{"items": []any{}, "default_message_profile_id": "MP1"})
				})
				mux.HandleFunc("GET /api/v1/message-profiles/MP1", func(w http.ResponseWriter, _ *http.Request) {
					fakeJSON(w, http.StatusOK, `"1"`, map[string]any{"id": "MP1", "document": map[string]any{
						"blocks": []any{map[string]any{"id": "MB1", "kind": "labels", "settings": map[string]any{}}},
					}})
				})
				legacy := map[string]any{"own_message_labels": true, "message_labels": []any{"service"}}
				cfg := legacy
				id := fakeDefaultRoute
				var writes atomic.Int32
				if resourceName == "muster_route" {
					cfg = routeConfig("Payments", legacy)
					id = "RT1"
				}
				route := maps.Clone(routes.objects[fakeDefaultRoute])
				route["id"], route["is_default"], route["etag"] = id, id == fakeDefaultRoute, `"2"`
				route["own_message_labels"], route["message_labels"], route["managed_by"] = true, legacy["message_labels"], "terraform"
				p := map[string]any{"profile_id": nil, "route_override": map[string]any{
					"thread":  map[string]any{"limit": 4},
					"changes": []any{map[string]any{"id": "MB1", "settings": map[string]any{"labels": []any{"service"}}}},
				}}
				if failed == "/message-profiles/MP1" {
					p["profile_id"] = "MP1"
				}
				route["message_profile"] = p
				if id != fakeDefaultRoute {
					route["name"], route["matchers"] = cfg["name"], cfg["matchers"]
					mux.HandleFunc("POST /api/v1/routes", func(w http.ResponseWriter, _ *http.Request) {
						writes.Add(1)
						fakeJSON(w, http.StatusCreated, `"2"`, route)
					})
					mux.HandleFunc("GET /api/v1/routes/"+id, func(w http.ResponseWriter, _ *http.Request) {
						fakeJSON(w, http.StatusOK, `"2"`, route)
					})
				} else {
					mux.HandleFunc("GET /api/v1/routes", func(w http.ResponseWriter, r *http.Request) {
						if writes.Load() == 0 {
							routes.listRoutes(w, r)
							return
						}
						fakeJSON(w, http.StatusOK, `"2"`, map[string]any{"items": []any{route}})
					})
					mux.HandleFunc("PUT /api/v1/routes/"+id, func(w http.ResponseWriter, _ *http.Request) {
						writes.Add(1)
						fakeJSON(w, http.StatusOK, `"2"`, route)
					})
				}
				f := profileServer(t, mux)
				h := fakeHarness(t, resourceName, f)
				failRead := func() {
					for range 1 + client.MaxReadRetries {
						f.failNext(http.MethodGet, failed, http.StatusServiceUnavailable, "temporarily_unavailable", "")
					}
				}
				failRead()
				state, d := h.create(cfg)
				mustOK(t, d)
				if len(d.Warnings()) != 1 || !strings.Contains(d.Warnings()[0].Detail(), "503") {
					t.Fatal("missing 503 warning after successful Route write")
				}
				if state.Raw.IsNull() || stringAt(t, state, path.Root("id")).ValueString() != id ||
					stringAt(t, state, path.Root("etag")).ValueString() != `"2"` || stringAt(t, state, path.Root("managed_by")).ValueString() != "terraform" {
					t.Fatal("lost committed Route identity, ETag or management mark after failed lookup")
				}
				failRead()
				stale, d := h.read(state)
				hasError(t, d, "503")
				if !stale.Raw.Equal(state.Raw) {
					t.Fatal("a failed refresh discarded the saved Route")
				}
				fresh, d := h.read(stale)
				mustOK(t, d)
				layer := path.Root("message_profile").AtName("route_override")
				if writes.Load() != 1 || stringAt(t, fresh, path.Root("id")).ValueString() != id || stringAt(t, fresh, path.Root("etag")).ValueString() != `"2"` ||
					stringAt(t, fresh, layer.AtName("thread")).ValueString() != `{"limit":4}` || !attribute[types.List](t, fresh, layer.AtName("changes")).IsNull() {
					t.Fatal("refresh did not recover the committed assignment in one write")
				}
			})
		}
	}
}

// TestRouteResource_lifecycle: the create sends the policy and the Group key of the profile under the fields of the
// configuration, marked managed_by terraform; an update sends the template of the configuration and resets those it
// leaves out; the delete sends the ETag of the state.
func TestRouteResource_lifecycle(t *testing.T) {
	f := newFakeRouting(t)
	h := fakeHarness(t, "muster_route", f.fakeMuster)
	state, diags := h.create(routeConfig("Payments", nil))
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPost)
	if w.body["managed_by"] != "terraform" || jsonText(t, w.body["policy"]) != jsonText(t, fakePolicy("paging")) ||
		jsonText(t, w.body["group_key"]) != jsonText(t, fakeGroupKey) || w.body["owning_team_id"] != nil {
		t.Fatalf("create %+v", w.body)
	}
	id := stringAt(t, state, path.Root("id")).ValueString()
	if stringAt(t, state, path.Root("profile")).ValueString() != "paging" ||
		stringAt(t, state, path.Root("etag")).ValueString() != `"1"` || !attribute[types.List](t, state,
		path.Root("message_labels")).IsNull() || f.order[0] != id {
		t.Fatalf("state %v", state.Raw)
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v", refreshed.Raw)
	}

	full := routeConfig("Payments", map[string]any{"description": "Checkout", "minimum_severity": "critical",
		"group_key": []any{"alertname", "team"}, "destination_entries": []any{
			map[string]any{"destination_id": "DS2", "severity_condition": "critical"},
			map[string]any{"destination_id": "DS1"}},
		"chain_entries": []any{map[string]any{"chain_id": "EC1"}}, "deliver_to_teams": true,
		"run_team_chains": false, "owning_team_id": "TM1", "own_message_labels": true,
		"message_labels": []any{"team", "namespace"},
		"policy": map[string]any{"reopen_window_seconds": 600, "language": "ru", "snooze_durations_seconds": []any{60},
			"templates": map[string]any{"root_message": "{{ .AlertGroup.Summary }}"},
			"reminders": map[string]any{"cap_seconds": 43200}}})
	h2 := fakeHarness(t, "muster_route", f.fakeMuster)
	created, diags := h2.create(full)
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPost)
	p := w.body["policy"].(map[string]any)
	if w.body["description"] != "Checkout" || w.body["minimum_severity"] != "critical" ||
		jsonText(t, w.body["destination_entries"]) != `[{"destination_id":"DS1","severity_condition":"any"},`+
			`{"destination_id":"DS2","severity_condition":"critical"}]` ||
		jsonText(t, w.body["chain_entries"]) != `[{"chain_id":"EC1","severity_condition":"any"}]` ||
		w.body["deliver_to_teams"] != true || w.body["run_team_chains"] != false || w.body["owning_team_id"] != "TM1" ||
		jsonText(t, w.body["message_labels"]) != `["team","namespace"]` || p["reopen_window_seconds"] != 600.0 ||
		p["language"] != "ru" || jsonText(t, p["snooze_durations_seconds"]) != "[60]" ||
		jsonText(t, p["templates"]) != `{"ack_timeout_notice":null,"line":null,"root_message":"{{ .AlertGroup.Summary }}"}` ||
		jsonText(t, p["reminders"]) != `{"cap_seconds":43200,"enabled":true,"first_interval_seconds":14400}` ||
		p["storm_threshold"] != 20.0 {
		t.Fatalf("create %s", jsonText(t, w.body))
	}
	if got := attribute[types.List](t, created, path.Root("message_labels")); len(got.Elements()) != 2 {
		t.Fatalf("message_labels %s", got)
	}

	// An update without the template resets it to the built-in one; the profile informational changes only the values
	// left to it.
	updated := routeConfig("Payments", map[string]any{"profile": "informational", "policy": map[string]any{
		"reopen_window_seconds": 600}})
	createdID := stringAt(t, created, path.Root("id")).ValueString()
	state, diags = h2.update(created, updated)
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	p = w.body["policy"].(map[string]any)
	if w.ifMatch != `"1"` || !strings.HasSuffix(w.path, createdID) || p["reopen_window_seconds"] != 600.0 ||
		jsonText(t, p["templates"]) != `{"ack_timeout_notice":null,"line":null,"root_message":null}` ||
		jsonText(t, p["snooze_durations_seconds"]) != "[86400,259200,604800]" || w.body["managed_by"] != "terraform" {
		t.Fatalf("update %s", jsonText(t, w.body))
	}
	if stringAt(t, state, path.Root("profile")).ValueString() != "informational" {
		t.Fatalf("state %v", state.Raw)
	}

	mustOK(t, h2.delete(state))
	if w := f.lastWrite(http.MethodDelete); w.ifMatch != `"2"` || slices.Contains(f.order, createdID) {
		t.Fatalf("delete %+v, order %v", w, f.order)
	}
	gone, diags := h2.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("a deleted Route stayed in the state")
	}
	mustOK(t, h2.delete(state))
}

// TestRouteResource_modifyPlan: a plan takes the Group key and the policy fields that the configuration leaves out
// from the profile; one that puts back a policy field changed in Muster plans the etag unknown, and one without a
// change keeps it.
func TestRouteResource_modifyPlan(t *testing.T) {
	f := newFakeRouting(t)
	h := fakeHarness(t, "muster_route", f.fakeMuster)
	policyOf := func(plan tfsdk.Plan) string {
		var v types.Object
		plan.GetAttribute(t.Context(), path.Root("policy"), &v)
		return v.String()
	}
	plan, err := h.modifyPlan(h.nullState(), routeConfig("Payments", map[string]any{"policy": map[string]any{
		"storm_threshold": 5, "ack_timeout": map[string]any{"enabled": false}}}))
	if err != nil {
		t.Fatal(err)
	}
	got := policyOf(plan)
	if !strings.Contains(got, `"storm_threshold":5`) || !strings.Contains(got, `"reopen_window_seconds":900`) ||
		!strings.Contains(got, `"ack_timeout":{"enabled":false,"first_interval_seconds":900}`) {
		t.Fatalf("policy %s", got)
	}
	var key types.List
	plan.GetAttribute(t.Context(), path.Root("group_key"), &key)
	if key.String() != `["alertname","severity","cluster"]` {
		t.Fatalf("group_key %s", key)
	}

	cfg := routeConfig("Payments", nil)
	state, diags := h.create(cfg)
	mustOK(t, diags)
	plan, err = h.modifyPlan(state, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Raw.Equal(state.Raw) {
		t.Fatalf("a plan without changes %v, state %v", plan.Raw, state.Raw)
	}
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) { o["policy"].(map[string]any)["storm_threshold"] = 99.0 })
	state, diags = h.read(state)
	mustOK(t, diags)
	plan, err = h.modifyPlan(state, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var etag types.String
	plan.GetAttribute(t.Context(), path.Root("etag"), &etag)
	if !strings.Contains(policyOf(plan), `"storm_threshold":20`) || !etag.IsUnknown() {
		t.Fatalf("plan of the drift: policy %s, etag %s", policyOf(plan), etag)
	}

	// Without a known profile or a client, the plan is left as it is; the apply takes the profile's values.
	unknownProfile := routeConfig("Payments", map[string]any{"profile": unknownString})
	plan, err = h.modifyPlan(h.nullState(), unknownProfile)
	if err != nil || !strings.Contains(policyOf(plan), "<unknown>") {
		t.Fatalf("plan %v, %v", policyOf(plan), err)
	}
	f.failNext(http.MethodGet, "/route-profiles", http.StatusForbidden, "forbidden", "")
	if _, err := h.modifyPlan(h.nullState(), cfg); err == nil || !strings.Contains(err.Error(),
		`Cannot read the profiles of Route "Payments"`) {
		t.Fatalf("plan error %v", err)
	}
}

// TestRouteResource_openAlertGroups: Muster's refusal of a Route with open Alert Groups is an error with its type,
// the count and moveOpenAlertGroups, and the Route stays.
func TestRouteResource_openAlertGroups(t *testing.T) {
	f := newFakeRouting(t)
	h := fakeHarness(t, "muster_route", f.fakeMuster)
	state, diags := h.create(routeConfig("Payments", nil))
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()
	for count, text := range map[int]string{1: "1 open Alert Group,", 3: "3 open Alert Groups,"} {
		f.mu.Lock()
		f.objects[id]["open_alert_group_count"] = count
		f.mu.Unlock()
		diags = h.delete(state)
		hasError(t, diags, `Cannot delete Route "Payments"`)
		hasError(t, diags, "(route-has-open-alert-groups)")
		hasError(t, diags, text)
		hasError(t, diags, "moveOpenAlertGroups (POST /api/v1/routes/"+id+"/move-open-alert-groups")
	}
	if _, ok := f.objects[id]; !ok {
		t.Fatal("the Route was deleted")
	}
	// The Default route is refused as Muster gives it.
	hasError(t, h.delete(h.state(map[string]any{"id": fakeDefaultRoute, "name": "Default"})), "Muster answered 409")
}

func TestRouteResource_errors(t *testing.T) {
	f := newFakeRouting(t)
	h := fakeHarness(t, "muster_route", f.fakeMuster)
	f.failNext(http.MethodPost, "/routes", http.StatusUnprocessableEntity, "validation_failed",
		"/policy/templates/root_message")
	_, diags := h.create(routeConfig("Payments", nil))
	errorAt(t, diags, path.Root("policy").AtName("templates").AtName("root_message"), "invalid_format")
	f.failNext(http.MethodGet, "/route-profiles", http.StatusForbidden, "forbidden", "")
	_, diags = h.create(routeConfig("Payments", nil))
	hasError(t, diags, `Cannot read the profiles of Route "Payments"`)

	state, diags := h.create(routeConfig("Payments", nil))
	mustOK(t, diags)
	f.failNext(http.MethodGet, "/routes/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Route "Payments"`)
	f.change(stringAt(t, state, path.Root("id")).ValueString(), func(o map[string]any) { o["name"] = "by hand" })
	_, diags = h.update(state, routeConfig("Payments", nil))
	hasError(t, diags, `Route "Payments" changed in Muster since Terraform last read it`)
	f.failNext(http.MethodDelete, "/routes/", http.StatusForbidden, "forbidden", "")
	hasError(t, h.delete(state), "Muster answered 403")

	for _, tc := range []struct {
		cfg  map[string]any
		path path.Path
		text string
	}{
		{routeConfig("a", map[string]any{"message_labels": []any{"team"}}), path.Root("message_labels"),
			"only with own_message_labels = true"},
		{routeConfig("a", map[string]any{"own_message_labels": true}), path.Root("message_labels"),
			"needs its message_labels"},
	} {
		errorAt(t, h.validate(tc.cfg, true), tc.path, tc.text)
	}
	mustOK(t, h.validate(routeConfig("a", map[string]any{"own_message_labels": true,
		"message_labels": []any{"team"}}), true))
	mustOK(t, h.validate(routeConfig("a", map[string]any{"own_message_labels": unknownBool}), true))
}

var unknownBool = tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue)

// TestRouteResource_import: imported by its public_id, a Route reads as created, with the profile whose values it
// shares most; informational on a tie.
func TestRouteResource_import(t *testing.T) {
	f := newFakeRouting(t)
	h := fakeHarness(t, "muster_route", f.fakeMuster)
	for _, profile := range []string{"paging", "informational"} {
		created, diags := h.create(routeConfig("Payments "+profile, map[string]any{"profile": profile,
			"policy": map[string]any{"storm_threshold": 7}}))
		mustOK(t, diags)
		imported, diags := h.importAndRead(stringAt(t, created, path.Root("id")).ValueString())
		mustOK(t, diags)
		if !imported.Raw.Equal(created.Raw) {
			t.Fatalf("imported %v, created %v", imported.Raw, created.Raw)
		}
	}
	// A Route with informational's Snooze durations and paging's Ack timeout and Reminders is paging's; one whose
	// Reminders are neither's is a tie, informational.
	policy := fakePolicy("paging")
	policy["snooze_durations_seconds"] = []any{86400.0, 259200.0, 604800.0}
	most := f.putRoute("most", map[string]any{"policy": policy})
	imported, diags := h.importAndRead(most)
	mustOK(t, diags)
	if got := stringAt(t, imported, path.Root("profile")).ValueString(); got != "paging" {
		t.Fatalf("profile %s of a Route with most of paging's values", got)
	}
	policy["reminders"].(map[string]any)["cap_seconds"] = 3600.0
	other := f.putRoute("other", map[string]any{"policy": policy})
	imported, diags = h.importAndRead(other)
	mustOK(t, diags)
	if got := stringAt(t, imported, path.Root("profile")).ValueString(); got != "informational" {
		t.Fatalf("profile %s of a Route that shares as much with both", got)
	}
	f.failNext(http.MethodGet, "/route-profiles", http.StatusForbidden, "forbidden", "")
	_, diags = h.importAndRead(other)
	hasError(t, diags, "Muster answered 403")
	imported, diags = h.importAndRead("RT00000000NONE")
	mustOK(t, diags)
	if !imported.Raw.IsNull() {
		t.Fatalf("imported %v", imported.Raw)
	}
}

// The acceptance tests, against muster dev and its fake servers.

const routeResource = "muster_route.this"

// routeTargets are a Team, a Mattermost Destination of the demo Connection and an Escalation chain owned by the
// Team, which a Route names.
func routeTargets(slug string) string {
	return acctest.ProviderConfig + teamHCL("tf-acc "+slug, slug, "") + fmt.Sprintf(`
data "muster_connection" "mm" {
  name = "Example Mattermost"
}

resource "muster_mattermost_destination" "this" {
  name          = %q
  connection_id = data.muster_connection.mm.id
  team_id       = %q
  channel_id    = %q
}

resource "muster_escalation_chain" "this" {
  name           = %q
  owning_team_id = muster_team.this.id
  steps          = [{ kind = "page_team" }]
}
`, slug, fakeMattermostTeam, fakeMattermostChannel, "tf-acc "+slug)
}

// routeHCL is muster_route "this" with the name, the Matchers of the label tf_acc on slug and severity, and the
// attributes of body.
func routeHCL(name, slug, body string) string {
	return fmt.Sprintf(`
resource "muster_route" "this" {
  name = %q
  matchers = [
    { label = "tf_acc", op = "=", value = %q },
    { label = "severity", op = "=~", value = "critical|warning" },
  ]
%s
}
`, name, slug, body)
}

// fullRoute is every attribute of AC-14 but the policy fields that it leaves to the profile paging.
const fullRoute = `
  description         = "Checkout"
  minimum_severity    = "critical"
  group_key           = ["alertname", "tf_acc"]
  destination_entries = [{ destination_id = muster_mattermost_destination.this.id, severity_condition = "critical" }]
  chain_entries       = [{ chain_id = muster_escalation_chain.this.id }]
  deliver_to_teams    = true
  owning_team_id      = muster_team.this.id
  own_message_labels  = true
  message_labels      = ["tf_acc", "namespace"]
  profile             = "paging"
  policy = {
    reopen_window_seconds = 600
    templates = {
      root_message = "{{ .AlertGroup.Summary }}"
    }
    reminders = { cap_seconds = 43200 }
  }
`

func readRoute(t *testing.T, c *client.Client, id string) (map[string]any, string) {
	t.Helper()
	resp, err := c.GetRouteWithResponse(cleanupContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatal(err)
	}
	return out, client.ETag(resp.HTTPResponse)
}

func checkRoute(t *testing.T, c *client.Client, id *string, check func(route map[string]any) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		route, _ := readRoute(t, c, *id)
		return check(route)
	}
}

// changeRoute changes a Route behind Terraform's back: change edits the request body that writes the read back.
func changeRoute(t *testing.T, c *client.Client, id string, change func(in map[string]any)) {
	t.Helper()
	read, etag := readRoute(t, c, id)
	in := map[string]any{}
	for _, k := range []string{"name", "description", "matchers", "minimum_severity", "group_key",
		"destination_entries", "chain_entries", "deliver_to_teams", "run_team_chains", "owning_team_id",
		"own_message_labels", "policy"} {
		in[k] = read[k]
	}
	if read["own_message_labels"] == true {
		in["message_labels"] = read["message_labels"]
	}
	change(in)
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.UpdateRouteWithBodyWithResponse(cleanupContext(), id, &gen.UpdateRouteParams{IfMatch: etag},
		"application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

// routeProfiles are the profiles of muster dev by id.
func routeProfiles(t *testing.T, c *client.Client) map[string]map[string]any {
	t.Helper()
	resp, err := c.ListRouteProfilesWithResponse(cleanupContext())
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &page); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, p := range page.Items {
		out[p["id"].(string)] = p
	}
	return out
}

func routeGone(c *client.Client, id *string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if *id == "" {
			return nil
		}
		resp, err := c.GetRouteWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Route %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return nil
	}
}

// deleteRouteLater deletes the Route id when the test ends, for a test that stops before its destroy.
func deleteRouteLater(t *testing.T, c *client.Client, id *string) {
	t.Cleanup(func() {
		if *id != "" {
			_, _ = c.DeleteRouteWithResponse(cleanupContext(), *id, &gen.DeleteRouteParams{})
		}
	})
}

func jsonValue(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// TestAccRoute_basic: a Route with Matchers, the Minimum severity critical, a Group key, a Destination entry, a chain
// entry, deliver_to_teams, an owning Team, labels in the message of its own and a root_message template applies
// after the Destination and the chain it names, marked managed_by terraform; the policy fields it leaves out take the
// values of its profile paging; the next plan shows no change; urgent, destination_ids, position and the computed
// state are not attributes; a change of the profile changes only the values left to it, and the defaults return
// with the profile informational (C-33.FR-5, FR-7, FR-13, AC-14).
func TestAccRoute_basic(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team, destination, chain, id string
	deleteTeamLater(t, c, &team)
	deleteRouteLater(t, c, &id)
	profiles := routeProfiles(t, c)
	paging, informational := profiles["paging"]["policy"].(map[string]any), profiles["informational"]["policy"].(map[string]any)
	wantPolicy := maps.Clone(informational)
	targets := routeTargets(slug)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             helperresource.ComposeTestCheckFunc(routeGone(c, &id), teamGone(c, &team)),
		Steps: []helperresource.TestStep{
			{
				Config: targets + routeHCL("tf-acc "+slug, slug, fullRoute),
				Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
					captureID("muster_mattermost_destination.this", &destination),
					captureID("muster_escalation_chain.this", &chain), captureID(routeResource, &id),
					checkRoute(t, c, &id, func(r map[string]any) error {
						p := r["policy"].(map[string]any)
						// Muster sets Loud events at creation. Changing the provider's
						// Route profile must preserve that original choice.
						if p["loud_events"] == nil || jsonValue(p["loud_events"]) != jsonValue(paging["loud_events"]) {
							return fmt.Errorf("initial Loud events %v, want %v", p["loud_events"], paging["loud_events"])
						}
						wantPolicy["loud_events"] = p["loud_events"]
						entries := jsonValue(r["destination_entries"]) + jsonValue(r["chain_entries"])
						wantEntries := fmt.Sprintf(`[{"destination_id":%q,"severity_condition":"critical"}]`+
							`[{"chain_id":%q,"severity_condition":"any"}]`, destination, chain)
						switch {
						case r["managed_by"] != "terraform" || r["minimum_severity"] != "critical" ||
							r["description"] != "Checkout" || r["deliver_to_teams"] != true ||
							r["run_team_chains"] != true || r["owning_team_id"] != team ||
							r["own_message_labels"] != true || jsonValue(r["message_labels"]) != `["tf_acc","namespace"]` ||
							jsonValue(r["group_key"]) != `["alertname","tf_acc"]` || len(r["matchers"].([]any)) != 2:
							return fmt.Errorf("Route %v", r)
						case entries != wantEntries:
							return fmt.Errorf("entries %s, want %s", entries, wantEntries)
						case p["reopen_window_seconds"] != 600.0 ||
							jsonValue(p["templates"]) != `{"ack_timeout_notice":null,"line":null,`+
								`"root_message":"{{ .AlertGroup.Summary }}"}` ||
							jsonValue(p["reminders"]) != `{"cap_seconds":43200,"enabled":true,"first_interval_seconds":14400}`:
							return fmt.Errorf("configured policy %v", p)
						}
						for _, k := range []string{"grace_period_seconds", "urgent_rise_removes_ack",
							"snooze_durations_seconds", "thread_batching_window_seconds", "storm_threshold", "language",
							"ack_timeout", "auto_unacknowledge"} {
							if jsonValue(p[k]) != jsonValue(paging[k]) {
								return fmt.Errorf("policy %s is %v, the profile paging's %v", k, p[k], paging[k])
							}
						}
						return nil
					}),
					helperresource.TestCheckResourceAttr(routeResource, "profile", "paging"),
					helperresource.TestCheckResourceAttr(routeResource, "policy.ack_timeout.enabled", "true"),
					noAttributes(routeResource, "urgent", "destination_ids", "position", "is_default", "chains",
						"destinations", "storm", "storm_active", "open_alert_group_count", "template_error",
						"owning_team", "created_at")),
			},
			{
				Config: targets + routeHCL("tf-acc "+slug, slug, fullRoute),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				// The profile informational: only the values left to the profile change.
				Config: targets + routeHCL("tf-acc "+slug, slug, strings.Replace(fullRoute, `"paging"`,
					`"informational"`, 1)),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(routeResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: routeResource, attributes: []string{"profile", "policy"}},
				}},
				Check: checkRoute(t, c, &id, func(r map[string]any) error {
					p := r["policy"].(map[string]any)
					if jsonValue(p["loud_events"]) != jsonValue(wantPolicy["loud_events"]) ||
						jsonValue(p["snooze_durations_seconds"]) != jsonValue(informational["snooze_durations_seconds"]) ||
						jsonValue(p["ack_timeout"]) != jsonValue(informational["ack_timeout"]) ||
						jsonValue(p["reminders"]) != `{"cap_seconds":43200,"enabled":false,"first_interval_seconds":14400}` ||
						p["reopen_window_seconds"] != 600.0 || r["minimum_severity"] != "critical" {
						return fmt.Errorf("policy %v with the profile informational", p)
					}
					return nil
				}),
			},
			{
				// An inheriting Route still needs an owner review, separately
				// from the policy and legacy label resets.
				Config:      targets + routeHCL("tf-acc "+slug, slug, ""),
				PlanOnly:    true,
				ExpectError: spaced("Plan one Message profile operation at a time"),
			},
			{
				Config: targets + routeHCL("tf-acc "+slug, slug, "  owning_team_id = muster_team.this.id"),
				Check: checkRoute(t, c, &id, func(r map[string]any) error {
					if r["owning_team_id"] != team || r["own_message_labels"] != false {
						return fmt.Errorf("reset changed the owner or retained Route labels")
					}
					return nil
				}),
			},
			{
				// Clear the owner and verify the preceding reset kept the original Loud events.
				Config: targets + routeHCL("tf-acc "+slug, slug, ""),
				Check: checkRoute(t, c, &id, func(r map[string]any) error {
					if r["description"] != "" || r["minimum_severity"] != "none" || r["deliver_to_teams"] != false ||
						r["owning_team_id"] != nil || r["own_message_labels"] != false ||
						jsonValue(r["destination_entries"]) != "[]" || jsonValue(r["chain_entries"]) != "[]" ||
						jsonValue(r["group_key"]) != jsonValue(profiles["informational"]["group_key"]) ||
						jsonValue(r["policy"]) != jsonValue(wantPolicy) {
						return fmt.Errorf("Route %v returned to the defaults", r)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccRoute_drift: a Route renamed through the API, a Matcher added to it and a policy field that its profile
// gives changed through the API show in the next plan, and the apply undoes them (C-33.FR-7, FR-8, AC-5).
func TestAccRoute_drift(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var id string
	deleteRouteLater(t, c, &id)
	config := acctest.ProviderConfig + routeHCL("tf-acc "+slug, slug, `  profile = "paging"`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             routeGone(c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(routeResource, &id)},
			{
				PreConfig: func() {
					changeRoute(t, c, id, func(in map[string]any) {
						in["name"] = "renamed by hand " + slug
						in["matchers"] = append(in["matchers"].([]any),
							map[string]any{"label": "namespace", "op": "=", "value": "by-hand"})
						in["policy"].(map[string]any)["storm_threshold"] = 99
					})
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(routeResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: routeResource, attributes: []string{"name", "matchers", "policy"}},
				}},
				Check: checkRoute(t, c, &id, func(r map[string]any) error {
					if r["name"] != "tf-acc "+slug || len(r["matchers"].([]any)) != 2 ||
						r["policy"].(map[string]any)["storm_threshold"] != 20.0 {
						return fmt.Errorf("Route %v after the apply", r)
					}
					return nil
				}),
			},
		},
	})
}

// alertWebhook is an Alertmanager webhook of one firing Alert with the labels.
func alertWebhook(labels map[string]string) []byte {
	alert := map[string]any{"status": "firing", "labels": labels, "annotations": map[string]string{},
		"startsAt": time.Now().UTC().Format(time.RFC3339), "endsAt": "0001-01-01T00:00:00Z",
		"generatorURL": "http://prometheus.example.org", "fingerprint": randomString(16)}
	raw, _ := json.Marshal(map[string]any{"version": "4", "groupKey": "{}:{tf_acc=\"" + labels["tf_acc"] + "\"}",
		"truncatedAlerts": 0, "status": "firing", "receiver": "muster", "groupLabels": map[string]string{},
		"commonLabels": labels, "commonAnnotations": map[string]string{}, "externalURL": "http://alertmanager",
		"alerts": []any{alert}})
	return raw
}

// openAlertGroup ingests a firing Alert that the Route id takes, with the token of an Integration, and waits until
// the Route counts it as an open Alert Group: ingestion is asynchronous.
func openAlertGroup(t *testing.T, c *client.Client, id, url, token string, labels map[string]string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(alertWebhook(labels)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("ingestion answered %d", resp.StatusCode)
	}
	for range 100 {
		if route, _ := readRoute(t, c, id); route["open_alert_group_count"] != 0.0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the Route %s has no open Alert Group 10 s after the ingestion", id)
}

// resolveAlertGroups resolves the open Alert Groups of the Route id through the API.
func resolveAlertGroups(t *testing.T, c *client.Client, id string) {
	resp, err := c.ListAlertGroupsWithResponse(cleanupContext(), &gen.ListAlertGroupsParams{Route: &[]string{id}})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	for _, g := range resp.JSON200.Items {
		answer, err := c.ResolveAlertGroupWithResponse(cleanupContext(), g.Id, gen.ResolveRequest{})
		if err != nil {
			t.Fatal(err)
		}
		checkResponse(t, answer.HTTPResponse, answer.Body)
	}
}

// TestAccRoute_openAlertGroups: destroying a Route that has an open Alert Group fails with Muster's
// route-has-open-alert-groups and its count, and the Route stays in the state; once the Alert Group is resolved,
// the destroy deletes it (C-33.FR-17).
func TestAccRoute_openAlertGroups(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var id, value, url string
	deleteRouteLater(t, c, &id)
	t.Cleanup(func() {
		if id != "" {
			resolveAlertGroups(t, c, id)
		}
	})
	integration := tokenConfig("tf-acc-"+slug, "route", "")
	route := routeHCL("tf-acc "+slug, slug, `  profile = "paging"`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             routeGone(c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: integration + route,
				Check: helperresource.ComposeTestCheckFunc(captureID(routeResource, &id),
					captureToken(&value, &url)),
			},
			{
				PreConfig: func() {
					openAlertGroup(t, c, id, url, value, map[string]string{"alertname": "TfAccRoute",
						"tf_acc": slug, "severity": "critical"})
				},
				Config: integration,
				ExpectError: regexp.MustCompile(`(?s)Cannot delete Route.*route-has-open-alert-groups.*` +
					`1 open Alert\s+Group.*moveOpenAlertGroups`),
			},
			{
				Config: integration + route,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				Check: helperresource.TestCheckResourceAttrPtr(routeResource, "id", &id),
			},
			{
				PreConfig: func() { resolveAlertGroups(t, c, id) },
				Config:    integration,
				Check: func(*terraform.State) error {
					return routeGone(c, &id)(nil)
				},
			},
		},
	})
}

// TestAccRoute_import: imported by its public_id, a Route plans without changes, the profile taken from its values
// (C-33.FR-9, AC-7).
func TestAccRoute_import(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team, id string
	deleteTeamLater(t, c, &team)
	deleteRouteLater(t, c, &id)
	config := routeTargets(slug) + routeHCL("tf-acc "+slug, slug, fullRoute)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             routeGone(c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
				captureID(routeResource, &id))},
			{Config: config, ResourceName: routeResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: routeResource, ImportState: true, ImportStateVerify: true},
		},
	})
}

// Start both types of Route without an owner. An explicit assignment on
// the Default route must exist before the provider adopts it.
func ownerTestRoute(t *testing.T, c *client.Client, address string, profile any, id *string) func(string) string {
	t.Helper()
	if address == routeResource {
		deleteRouteLater(t, c, id)
		slug := "tf-acc-" + randomString(8)
		return func(body string) string { return acctest.ProviderConfig + routeHCL(slug, slug, body) }
	}
	before := keepDefaultRoute(t, c)
	*id = before["id"].(string)
	set := func(choice any) {
		// The server checks the existing differences before accepting a
		// direct assignment. Clear the fixture's layers under its old choice.
		changeRoute(t, c, *id, func(in map[string]any) {
			in["description"] = "Owner review fixture"
			in["owning_team_id"], in["managed_by"], in["own_message_labels"] = nil, nil, false
			in["message_profile"] = map[string]any{"route_override": map[string]any{}, "route_channels": map[string]any{}}
		})
		changeRoute(t, c, *id, func(in map[string]any) {
			in["message_profile"] = map[string]any{"profile_id": choice}
		})
	}
	t.Cleanup(func() {
		set(nil)
		changeRoute(t, c, *id, func(in map[string]any) {
			in["owning_team_id"], in["message_profile"] = before["owning_team_id"], before["message_profile"]
		})
	})
	set(profile)
	return func(body string) string { return acctest.ProviderConfig + defaultRouteHCL(body) }
}

func TestAccMessageProfileInheritedOwner(t *testing.T) {
	for _, address := range []string{routeResource, defaultRouteResource} {
		t.Run(address, func(t *testing.T) {
			c := accTest(t)
			org := keepOrganization(t, c)
			first, second := createTeam(t, c), createTeam(t, c)
			next := builtinProfileID(t, c, "detailed")
			if next == *org.DefaultMessageProfileId {
				next = builtinProfileID(t, c, "compact")
			}
			var id, etag, audit string
			var before map[string]any
			var review gen.ConfirmedProfileChange
			config := ownerTestRoute(t, c, address, nil, &id)
			owner := func(team string) string { return fmt.Sprintf("  owning_team_id = %q\n", team) }
			const local = `  message_profile = { inherit = true, route_override = { thread = jsonencode({limit = 2}) } }`
			empty := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
			snapshot := func() {
				before, etag = readRoute(t, c, id)
				audit = latestProfileAudit(t, c, id)
			}
			check := func(team, layer string) helperresource.TestCheckFunc {
				return helperresource.ComposeTestCheckFunc(
					helperresource.TestCheckResourceAttrSet(address, "profile_change_id"),
					checkRoute(t, c, &id, func(r map[string]any) error {
						p := r["message_profile"].(map[string]any)
						if r["owning_team_id"] != team || r["managed_by"] != "terraform" || p["profile_id"] != nil || jsonValue(p["route_override"]) != layer {
							return fmt.Errorf("owner review changed inheritance or Route differences on %s", id)
						}
						return nil
					}))
			}
			var steps []helperresource.TestStep
			if address == defaultRouteResource {
				steps = append(steps, helperresource.TestStep{PreConfig: snapshot, Config: config(owner(first)),
					PlanOnly: true, ExpectError: spaced("terraform import muster_default_route.this")})
			}
			steps = append(steps,
				helperresource.TestStep{PreConfig: func() {
					if address == defaultRouteResource {
						checkRefusedAssignment(t, c, before, etag, audit)
					}
				}, Config: config(" "), Check: captureID(address, &id)},
				helperresource.TestStep{Config: config(owner(first)), ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					changeBetweenPlanAndApply(func() {
						snapshot()
						op := gen.ProfileChange{Action: gen.ChangeRouteOwner, RouteId: &id}
						op.OwningTeamId.Set(first)
						review = reviewedRouteChange(t, c, etag, op)
						changeOrganization(t, c, func(in *gen.OrganizationInput) { in.DefaultMessageProfileId = &next })
						// The clean inheritor immediately projects the new layout.
						// Compare both refusals with that complete post-edit read.
						projected, tag := readRoute(t, c, id)
						if tag != etag || latestProfileAudit(t, c, id) != audit || projected["own_message_layout"] != false ||
							jsonValue(projected["message_layout"]) == jsonValue(before["message_layout"]) {
							t.Fatal("default switch failed to change only the inherited presentation")
						}
						if err := sameJSON(t, "inheriting Route", before, projected, "message_layout"); err != nil {
							t.Fatal(err)
						}
						before = projected
					}),
				}}, ExpectError: regexp.MustCompile(`(?s)Provider\s+produced\s+inconsistent\s+final\s+plan.*\.profile_change_id`)},
				helperresource.TestStep{PreConfig: func() {
					checkRefusedAssignment(t, c, before, etag, audit)
					applyRefusedAssignment(t, c, etag, review, http.StatusConflict)
					checkRefusedAssignment(t, c, before, etag, audit)
				}, Config: config(owner(first)), Check: check(first, "null")},
				helperresource.TestStep{Config: config(owner(first)), ConfigPlanChecks: empty},
				helperresource.TestStep{Config: config(owner(first) + local)},
				helperresource.TestStep{Config: config(owner(second) + local), Check: check(second, `{"thread":{"limit":2}}`)},
				helperresource.TestStep{Config: config(owner(second) + local), ConfigPlanChecks: empty})
			helperresource.Test(t, helperresource.TestCase{ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories, Steps: steps})
		})
	}
}

func TestAccMessageProfileOwnerLabels(t *testing.T) {
	for _, address := range []string{routeResource, defaultRouteResource} {
		for _, declared := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/declared=%t", address, declared), func(t *testing.T) {
				c := accTest(t)
				team := createTeam(t, c)
				compact := builtinProfileID(t, c, "compact")
				reply, err := c.GetMessageProfileWithResponse(cleanupContext(), compact)
				if err != nil {
					t.Fatal(err)
				}
				checkResponse(t, reply.HTTPResponse, reply.Body)
				var block, id string
				for _, b := range reply.JSON200.Document.Blocks {
					if b.Kind == "labels" {
						block = b.Id
					}
				}
				if block == "" {
					t.Fatal("Compact has no Labels block")
				}
				config := ownerTestRoute(t, c, address, compact, &id)
				selection := func(label string) string {
					body := fmt.Sprintf("  own_message_labels = true\n  message_labels = [%q]\n", label)
					if address == defaultRouteResource && label == "zone" {
						body = ""
					}
					layer := ""
					if declared {
						layer = fmt.Sprintf(`, route_override = {changes = [{id = %q, settings = jsonencode({labels = [%q]})}]}`, block, label)
					}
					return body + fmt.Sprintf("  message_profile = {profile_id = %q%s}\n", compact, layer)
				}
				changed := config(selection("zone") + fmt.Sprintf("  owning_team_id = %q", team))
				var before map[string]any
				empty := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
				helperresource.Test(t, helperresource.TestCase{
					ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
					Steps: []helperresource.TestStep{
						{Config: config(selection("pod")), Check: captureID(address, &id)},
						{PreConfig: func() {
							changeRoute(t, c, id, func(in map[string]any) {
								delete(in, "own_message_labels")
								delete(in, "message_labels")
								in["message_profile"] = map[string]any{"route_override": map[string]any{
									"changes": []any{map[string]any{"id": block, "settings": map[string]any{"labels": []string{"zone"}}}}}}
							})
							before, _ = readRoute(t, c, id)
							if jsonValue(before["message_labels"]) != `["zone"]` {
								t.Fatal("Route read did not project the changed Labels selection")
							}
						}, Config: changed, Check: helperresource.ComposeTestCheckFunc(
							helperresource.TestCheckResourceAttr(address, "message_labels.0", "zone"),
							helperresource.TestCheckResourceAttrSet(address, "profile_change_id"),
							checkRoute(t, c, &id, func(r map[string]any) error {
								if r["owning_team_id"] != team || r["managed_by"] != "terraform" {
									return fmt.Errorf("owner or mark not saved")
								}
								return sameJSON(t, "owner change", before, r, "owning_team_id", "owning_team", "etag")
							}))},
						{Config: changed, ConfigPlanChecks: empty},
					},
				})
			})
		}
	}
}

// Old label writes change the profile projection under the same assignment.
// Verify the imported projection, an explicit channel and a later layer reset.
func TestAccMessageProfileLegacyLabels(t *testing.T) {
	for _, address := range []string{routeResource, defaultRouteResource} {
		t.Run(address, func(t *testing.T) {
			c := accTest(t)
			slug := "tf-acc-" + randomString(8)
			compact := builtinProfileID(t, c, "compact")
			var id string
			if address == defaultRouteResource {
				before := keepDefaultRoute(t, c)
				id = before["id"].(string)
				changeRoute(t, c, id, func(in map[string]any) {
					in["message_profile"] = map[string]any{"profile_id": compact}
				})
				t.Cleanup(func() {
					changeRoute(t, c, id, func(in map[string]any) {
						in["own_message_labels"] = false
						in["message_profile"] = map[string]any{"route_override": map[string]any{}, "route_channels": map[string]any{}}
					})
					changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = before["message_profile"] })
				})
			} else {
				deleteRouteLater(t, c, &id)
			}
			config := func(body string) string {
				if address == defaultRouteResource {
					return acctest.ProviderConfig + defaultRouteHCL(body)
				}
				return acctest.ProviderConfig + routeHCL(slug, slug, body)
			}
			presentation := fmt.Sprintf(`
  message_profile = {
    profile_id = %q
    route_channels = {
      telegram = { thread = jsonencode({ limit = 2 }) }
    }
  }
`, compact)
			// Only direct adoption has a prior review that an import cannot reconstruct.
			var reviewed []string
			if address == defaultRouteResource {
				reviewed = []string{"profile_change_id"}
			}
			labels := config(presentation + `
  own_message_labels = true
  message_labels = ["namespace"]
`)
			edited := config(`
  own_message_labels = true
  message_labels = ["service"]
`)
			reset := config(presentation + "  own_message_labels = false")
			local := config(`
  message_profile = {
    route_override = { thread = jsonencode({ limit = 3 }) }
  }
`)
			clearLayers := config(`
  message_profile = { route_override = {}, route_channels = {} }
`)
			check := func(label string) helperresource.TestCheckFunc {
				return checkRoute(t, c, &id, func(r map[string]any) error {
					p := r["message_profile"].(map[string]any)
					if p["profile_id"] != compact || r["own_message_labels"] != (label != "") {
						return fmt.Errorf("wrong assignment or label ownership on %s", id)
					}
					if jsonValue(p["route_channels"]) != `{"telegram":{"thread":{"limit":2}}}` {
						return fmt.Errorf("label edit changed the Telegram Thread")
					}
					if label != "" {
						if jsonValue(r["message_labels"]) != jsonValue([]string{label}) || p["route_override"] == nil {
							return fmt.Errorf("missing projected labels on %s", id)
						}
					} else if p["route_override"] != nil {
						return fmt.Errorf("the common layer retained the old labels")
					}
					return nil
				})
			}
			empty := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
			helperresource.Test(t, helperresource.TestCase{
				ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
				Steps: []helperresource.TestStep{
					{Config: config(presentation), Check: captureID(address, &id)},
					{Config: labels, Check: check("namespace")},
					{Config: labels, ResourceName: address, ImportState: true, ImportStateVerify: true,
						ImportStateVerifyIgnore: reviewed,
						ImportStateCheck: func(states []*terraform.InstanceState) error {
							if len(states) != 1 || states[0].Attributes["profile_change_id"] != "" {
								return fmt.Errorf("import synthesized a Message profile review")
							}
							return nil
						}},
					{Config: edited, Check: check("service")},
					{Config: edited, ConfigPlanChecks: empty},
					{Config: reset, Check: check("")},
					{Config: reset, ConfigPlanChecks: empty},
					{Config: local, Check: helperresource.ComposeTestCheckFunc(
						helperresource.TestCheckResourceAttr(address, "message_profile.route_override.thread", `{"limit":3}`),
						helperresource.TestCheckResourceAttr(address, "message_profile.route_channels.telegram.thread", `{"limit":2}`))},
					{Config: clearLayers, Check: checkRoute(t, c, &id, func(r map[string]any) error {
						p := r["message_profile"].(map[string]any)
						if p["profile_id"] != compact || p["route_override"] != nil || p["route_channels"] != nil {
							return fmt.Errorf("clear did not preserve only the explicit assignment")
						}
						return nil
					})},
					{Config: clearLayers, ConfigPlanChecks: empty},
				},
			})
		})
	}
}

func TestAccMessageProfileRouteLayers(t *testing.T) {
	for _, address := range []string{routeResource, defaultRouteResource} {
		t.Run(address, func(t *testing.T) {
			c := accTest(t)
			slug := "tf-acc-" + randomString(8)
			compact := builtinProfileID(t, c, "compact")
			profile, err := c.GetMessageProfileWithResponse(cleanupContext(), compact)
			if err != nil {
				t.Fatal(err)
			}
			checkResponse(t, profile.HTTPResponse, profile.Body)
			heading := profile.JSON200.Document.Blocks[0].Id
			var id string
			if address == defaultRouteResource {
				before := keepDefaultRoute(t, c)
				id = before["id"].(string)
				changeRoute(t, c, id, func(in map[string]any) {
					in["message_profile"] = map[string]any{"profile_id": compact}
				})
				t.Cleanup(func() {
					changeRoute(t, c, id, func(in map[string]any) {
						in["own_message_labels"] = false
						in["message_profile"] = map[string]any{"route_override": map[string]any{}, "route_channels": map[string]any{}}
					})
					changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = before["message_profile"] })
				})
			} else {
				deleteRouteLater(t, c, &id)
			}
			config := func(body string) string {
				if address == defaultRouteResource {
					return acctest.ProviderConfig + defaultRouteHCL(body)
				}
				return acctest.ProviderConfig + routeHCL(slug, slug, body)
			}
			withLabels := func(label string, limit int) string {
				return config(fmt.Sprintf(`
  own_message_labels = true
  message_labels = [%q]
  message_profile = {
    profile_id = %q
    route_override = { thread = jsonencode({limit = %d}) }
  }
`, label, compact, limit))
			}
			legacy := func(label string, limit int) helperresource.TestCheckFunc {
				return checkRoute(t, c, &id, func(r map[string]any) error {
					p := r["message_profile"].(map[string]any)
					layer := p["route_override"].(map[string]any)
					labels := jsonValue([]string{label})
					if p["profile_id"] != compact || r["own_message_labels"] != true || jsonValue(r["message_labels"]) != labels ||
						jsonValue(layer["thread"]) != fmt.Sprintf(`{"limit":%d}`, limit) ||
						!strings.Contains(jsonValue(layer["changes"]), `"labels":`+labels) {
						return fmt.Errorf("label projection and explicit Thread differ on %s", id)
					}
					return nil
				})
			}
			layer := func(extraThread, extraHeading string) string {
				return config(fmt.Sprintf(`
  own_message_labels = false
  message_profile = {
    route_override = {
      thread = jsonencode({limit = 2%s})
      changes = [{id = %q, settings = jsonencode({show_number = false%s})}]
    }
    route_channels = {
      telegram = {thread = jsonencode({allow = []%s})}
    }
  }
`, extraThread, heading, extraHeading, extraThread))
			}
			both := layer(`, format = "a"`, ", show_title = true")
			reset := layer("", "")
			empty := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
			helperresource.Test(t, helperresource.TestCase{
				ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
				Steps: []helperresource.TestStep{
					{Config: withLabels("service", 3), Check: helperresource.ComposeTestCheckFunc(captureID(address, &id), legacy("service", 3))},
					{Config: withLabels("service", 3), ConfigPlanChecks: empty},
					{Config: withLabels("namespace", 3), Check: legacy("namespace", 3)},
					{Config: withLabels("namespace", 3), ConfigPlanChecks: empty, Check: legacy("namespace", 3)},
					{Config: withLabels("namespace", 4), Check: legacy("namespace", 4)},
					{Config: withLabels("namespace", 4), ConfigPlanChecks: empty},
					{Config: both, Check: helperresource.ComposeTestCheckFunc(
						helperresource.TestCheckResourceAttr(address, "message_profile.route_override.thread", `{"format":"a","limit":2}`),
						helperresource.TestCheckResourceAttr(address, "message_profile.route_override.changes.0.settings", `{"show_number":false,"show_title":true}`))},
					{Config: reset, Check: checkRoute(t, c, &id, func(r map[string]any) error {
						p := r["message_profile"].(map[string]any)
						expected := fmt.Sprintf(`{"changes":[{"id":%q,"settings":{"show_number":false}}],"thread":{"limit":2}}`, heading)
						if r["own_message_labels"] != false || p["profile_id"] != compact ||
							jsonValue(p["route_override"]) != expected || jsonValue(p["route_channels"]) != `{"telegram":{"thread":{"allow":[]}}}` {
							return fmt.Errorf("individual resets changed another setting: %v", p)
						}
						return nil
					})},
					{Config: reset, ConfigPlanChecks: empty},
					{Config: config("  message_profile = { route_channels = { telegram = {} } }"), ExpectError: spaced("Empty Route channel")},
					{Config: reset, ConfigPlanChecks: empty},
				},
			})
		})
	}
}

// The legacy list belongs to Labels. An identical list on Alerts must
// remain independently visible and removable, even after a parent edit.
func TestAccMessageProfileSeparateLabels(t *testing.T) {
	for _, address := range []string{routeResource, defaultRouteResource} {
		t.Run(address, func(t *testing.T) {
			c := accTest(t)
			slug := "tf-acc-" + randomString(8)
			var id, profileID string
			var selectProfile func()
			route := func(body string) string { return routeHCL(slug, slug, body) }
			if address == defaultRouteResource {
				before := keepDefaultRoute(t, c)
				id = before["id"].(string)
				route = defaultRouteHCL
				selectProfile = func() {
					changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = map[string]any{"profile_id": profileID} })
				}
				t.Cleanup(func() {
					changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = before["message_profile"] })
				})
			} else {
				deleteRouteLater(t, c, &id)
			}
			parent := func(label string) string {
				return operationsProfileConfig(slug, fmt.Sprintf(`
      { id = "MB000000000002", kind = "labels", settings = jsonencode({source = "group", labels = ["namespace"]}) },
      { id = "MB000000000003", kind = "alerts", settings = jsonencode({labels = [%q]}) },
`, label))
			}
			layers := func(body, channels string) string {
				return route(fmt.Sprintf(`
  own_message_labels = true
  message_labels = ["service"]
  message_profile = {
    profile_id = muster_message_profile.this.id
    route_override = {%s}
    %s
  }
`, body, channels))
			}
			layer := func(body string) string { return layers(body, "") }
			check := func(wantParent string, wantAlerts bool) helperresource.TestCheckFunc {
				return checkRoute(t, c, &id, func(r map[string]any) error {
					p := r["message_profile"].(map[string]any)
					local, _ := p["route_override"].(map[string]any)
					changes := map[string]any{}
					entries, _ := local["changes"].([]any)
					for _, entry := range entries {
						edit := entry.(map[string]any)
						changes[edit["id"].(string)] = edit["settings"]
					}
					settings := map[string]any{"labels": []string{"service"}}
					want := map[string]any{"MB000000000002": settings}
					if wantAlerts {
						want["MB000000000003"] = settings
					}
					if p["profile_id"] != profileID || r["own_message_labels"] != true || jsonValue(r["message_labels"]) != `["service"]` || jsonValue(changes) != jsonValue(want) {
						return fmt.Errorf("unexpected stored label selections on %s: %v", id, changes)
					}
					doc, err := c.GetMessageProfileWithResponse(cleanupContext(), profileID)
					if err != nil {
						return err
					}
					checkResponse(t, doc.HTTPResponse, doc.Body)
					if jsonValue(doc.JSON200.Document.Blocks[1].Settings["labels"]) != `["namespace"]` {
						return fmt.Errorf("wrong Labels selection on parent")
					}
					if jsonValue(doc.JSON200.Document.Blocks[2].Settings["labels"]) != jsonValue([]string{wantParent}) {
						return fmt.Errorf("wrong Alerts labels on parent")
					}
					return nil
				})
			}
			initial := parent("namespace")
			both := initial + layer(`changes = [{id = "MB000000000003", settings = jsonencode({labels = ["service"]})}]`)
			reset := initial + layer("")
			const sameLabels = `changes = [{id = "MB000000000002", settings = jsonencode({labels = ["service"]})}]`
			channel := func(body string) string { return "route_channels = {telegram = {" + body + "}}" }
			explicit := initial + layer(sameLabels)
			explicitChannel := initial + layers("", channel(sameLabels))
			emptyLabels := strings.Replace(sameLabels, `["service"]`, "[]", 1)
			emptyCommon := initial + layer(emptyLabels)
			emptyChannel := initial + layers("", channel(emptyLabels))
			withoutOwnership := func(cfg string) string {
				return strings.Replace(cfg, `  own_message_labels = true
  message_labels = ["service"]`, "  own_message_labels = false", 1)
			}
			invalid := strings.Replace(sameLabels, `["service"]`, "null", 1) + `,thread = jsonencode({limit = 2})`
			nullCommon := initial + layer(invalid)
			nullChannel := initial + layers("", channel(invalid))
			conflict := initial + layer(strings.Replace(sameLabels, "service", "pod", 1))
			clearSelections := initial + layers("", "route_channels = {}")
			var snapshot map[string]any
			var tag, audit string
			capture := func() {
				snapshot, tag = readRoute(t, c, id)
				audit = latestProfileAudit(t, c, id)
			}
			unchanged := func() { checkRefusedAssignment(t, c, snapshot, tag, audit) }
			changed := parent("cluster") + layer("")
			const addLabels = `blocks = [{id = "MB000000000004", kind = "labels", settings = jsonencode({source = "common"})}]`
			repeated := parent("cluster") + layer(addLabels)
			edited := parent("cluster") + layer(addLabels+`,thread = jsonencode({limit = 2})`)
			verifyRepeated := helperresource.ComposeTestCheckFunc(check("cluster", false),
				checkRoute(t, c, &id, func(r map[string]any) error {
					p := r["message_profile"].(map[string]any)
					local := p["route_override"].(map[string]any)
					if jsonValue(local["blocks"]) != `[{"id":"MB000000000004","kind":"labels","settings":{"source":"common"}}]` {
						return fmt.Errorf("second Labels block missing on %s", id)
					}
					return nil
				}))
			empty := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
			steps := []helperresource.TestStep{
				{Config: initial, Check: captureID(messageProfileResource, &profileID)},
				{PreConfig: selectProfile, Config: both, Check: helperresource.ComposeTestCheckFunc(captureID(address, &id), check("namespace", true),
					helperresource.TestCheckResourceAttr(address, "message_profile.route_override.changes.0.id", "MB000000000003"))},
				{Config: both, ConfigPlanChecks: empty},
				{Config: reset, Check: check("namespace", false)},
				{Config: reset, ConfigPlanChecks: empty},
				{Config: explicit, Check: helperresource.ComposeTestCheckFunc(check("namespace", false),
					helperresource.TestCheckResourceAttr(address, "message_profile.route_override.changes.0.id", "MB000000000002"))},
				{Config: explicit, ConfigPlanChecks: empty},
				{PreConfig: capture, Config: withoutOwnership(explicit), PlanOnly: true, ExpectError: spaced("Conflicting Route label selections")},
				{PreConfig: unchanged, Config: nullCommon, PlanOnly: true, ExpectError: spaced("Invalid Route label list")},
				{PreConfig: unchanged, Config: conflict, ExpectError: spaced("Conflicting Route label selections")},
				{PreConfig: unchanged, Config: reset, Check: check("namespace", false)},
				{Config: reset, ConfigPlanChecks: empty, Check: check("namespace", false)},
				{Config: explicitChannel, Check: helperresource.TestCheckResourceAttr(address, "message_profile.route_channels.telegram.changes.0.id", "MB000000000002")},
				{Config: explicitChannel, ConfigPlanChecks: empty},
				{PreConfig: capture, Config: withoutOwnership(explicitChannel), PlanOnly: true, ExpectError: spaced("Conflicting Route label selections")},
				{PreConfig: unchanged, Config: nullChannel, PlanOnly: true, ExpectError: spaced("Invalid Route label list")},
				{PreConfig: unchanged, Config: clearSelections, Check: check("namespace", false)},
				{Config: clearSelections, ConfigPlanChecks: empty, Check: check("namespace", false)},
				{Config: withoutOwnership(clearSelections)},
				{Config: withoutOwnership(emptyCommon)},
				{PreConfig: capture, Config: emptyCommon, PlanOnly: true, ExpectError: spaced("Conflicting Route label selections")},
				{PreConfig: unchanged, Config: withoutOwnership(emptyChannel)},
				{PreConfig: capture, Config: emptyChannel, PlanOnly: true, ExpectError: spaced("Conflicting Route label selections")},
				{PreConfig: unchanged, Config: withoutOwnership(clearSelections)},
				{Config: clearSelections, Check: check("namespace", false)},
				{Config: changed, Check: check("cluster", false)},
				{Config: changed, ConfigPlanChecks: empty},
				{Config: repeated, Check: verifyRepeated},
				{Config: repeated, ConfigPlanChecks: empty},
				{Config: edited, Check: verifyRepeated},
				{Config: edited, ConfigPlanChecks: empty},
				{Config: changed, Check: check("cluster", false)},
				{Config: changed, ConfigPlanChecks: empty},
			}
			var reviewed []string
			if address == defaultRouteResource {
				// The import has no prior adoption review.
				reviewed = []string{"profile_change_id"}
			}
			const first, second = "MB000000000002", "MB000000000004"
			changes := func(ids []string) string {
				var edits []string
				for _, block := range ids {
					edits = append(edits, fmt.Sprintf(`{id = %q, settings = jsonencode({labels = ["service"]})}`, block))
				}
				return "changes = [" + strings.Join(edits, ", ") + "]"
			}
			// Reverse channel order and reset opposite IDs so that a pin from
			// one layer can never satisfy the check of the other.
			all := []string{first, second}
			reverse := []string{second, first}
			for _, tc := range []struct {
				common, telegram []string
				verifyImport     bool
			}{
				{all, reverse, true},
				{all[:1], reverse[:1], true},
				{all, reverse, false},
				{all[1:], reverse[1:], true},
				{all, reverse, false},
				{nil, nil, false},
			} {
				common, channels := addLabels, ""
				if len(tc.common) > 0 {
					common += ", " + changes(tc.common)
					channels = "telegram = {" + changes(tc.telegram) + "}"
				}
				cfg := parent("cluster") + route(fmt.Sprintf(`
  own_message_labels = true
  message_labels = ["service"]
  message_profile = {
    profile_id = muster_message_profile.this.id
    route_override = {%s}
    route_channels = {%s}
  }
`, common, channels))
				verify := checkRoute(t, c, &id, func(r map[string]any) error {
					p := r["message_profile"].(map[string]any)
					local := p["route_override"].(map[string]any)
					layers, _ := p["route_channels"].(map[string]any)
					channel, _ := layers["telegram"].(map[string]any)
					if p["profile_id"] != profileID || r["own_message_labels"] != true || jsonValue(r["message_labels"]) != `["service"]` ||
						jsonValue(local["blocks"]) != `[{"id":"MB000000000004","kind":"labels","settings":{"source":"common"}}]` {
						return fmt.Errorf("the reset changed the assignment, labels or second block on %s", id)
					}
					for _, expect := range []struct {
						layer map[string]any
						ids   []string
					}{{local, tc.common}, {channel, tc.telegram}} {
						edits, _ := expect.layer["changes"].([]any)
						var actual []string
						for _, raw := range edits {
							edit := raw.(map[string]any)
							if jsonValue(edit["settings"]) != `{"labels":["service"]}` {
								return fmt.Errorf("wrong labels on %s", edit["id"])
							}
							actual = append(actual, edit["id"].(string))
						}
						if !slices.Equal(actual, expect.ids) {
							return fmt.Errorf("saved Labels IDs %v, want %v", actual, expect.ids)
						}
					}
					return nil
				})
				steps = append(steps, helperresource.TestStep{Config: cfg, Check: verify})
				if tc.verifyImport {
					steps = append(steps, helperresource.TestStep{Config: cfg, ResourceName: address, ImportState: true, ImportStateVerify: true,
						ImportStateVerifyIgnore: reviewed,
						ImportStateCheck: func(states []*terraform.InstanceState) error {
							if len(states) != 1 || states[0].Attributes["profile_change_id"] != "" {
								return fmt.Errorf("unexpected Route import state")
							}
							for layer, ids := range map[string][]string{"route_override": tc.common, "route_channels.telegram": tc.telegram} {
								for i, block := range ids {
									key := fmt.Sprintf("message_profile.%s.changes.%d.id", layer, i)
									if states[0].Attributes[key] != block {
										return fmt.Errorf("import lost %s in %s", block, layer)
									}
								}
							}
							return nil
						}})
				}
				steps = append(steps, helperresource.TestStep{Config: cfg, ConfigPlanChecks: empty, Check: verify})
			}
			steps = append(steps, helperresource.TestStep{Config: parent("cluster") + route("  message_profile = { inherit = true }")})
			helperresource.Test(t, helperresource.TestCase{ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories, Steps: steps})
		})
	}
}

// Persist an import with equal selections on two blocks, then remove the
// local block and both layers. The common list must still be the Route's.
func TestAccMessageProfileImportedLabels(t *testing.T) {
	for _, address := range []string{routeResource, defaultRouteResource} {
		t.Run(address, func(t *testing.T) {
			c := accTest(t)
			slug := "tf-acc-" + randomString(8)
			compact := builtinProfileID(t, c, "compact")
			var id, importID string
			body := fmt.Sprintf(`
  own_message_labels = true
  message_labels = ["service"]
  message_profile = {
    profile_id = %q
    route_override = {}
    route_channels = {}
  }
`, compact)
			cfg := acctest.ProviderConfig
			if address == defaultRouteResource {
				before := keepDefaultRoute(t, c)
				id, importID = before["id"].(string), "default"
				cfg += defaultRouteHCL(body)
				t.Cleanup(func() {
					changeRoute(t, c, id, func(in map[string]any) {
						in["own_message_labels"] = false
						delete(in, "message_labels")
						in["message_profile"] = map[string]any{"route_override": map[string]any{}, "route_channels": map[string]any{}}
					})
					changeRoute(t, c, id, func(in map[string]any) { in["message_profile"] = before["message_profile"] })
				})
			} else {
				id = createRoute(t, c, slug)
				importID = id
				cfg += fmt.Sprintf(`
resource "muster_route" "this" {
  name = %q
  profile = "paging"
  matchers = [{label = "tf_acc", op = "=", value = %q}]
%s
}
`, slug, slug, body)
			}
			changeRoute(t, c, id, func(in map[string]any) {
				in["message_profile"] = map[string]any{"profile_id": compact}
				in["own_message_labels"] = true
				in["message_labels"] = []string{"service"}
			})
			single, _ := readRoute(t, c, id)
			override, _ := single["message_profile"].(map[string]any)["route_override"].(map[string]any)
			entries, _ := override["changes"].([]any)
			if len(entries) != 1 || jsonValue(entries[0].(map[string]any)["settings"]) != `{"labels":["service"]}` {
				t.Fatal("missing Compact label selection")
			}
			first := entries[0].(map[string]any)["id"].(string)
			const second = "MB000000000004"
			changes := []map[string]any{}
			for _, block := range []string{first, second} {
				changes = append(changes, map[string]any{"id": block, "settings": map[string]any{"labels": []string{"service"}}})
			}
			changeRoute(t, c, id, func(in map[string]any) {
				in["message_profile"] = map[string]any{
					"route_override": map[string]any{
						"blocks":  []map[string]any{{"id": second, "kind": "labels", "settings": map[string]any{"source": "common"}}},
						"changes": changes,
					},
					"route_channels": map[string]any{"telegram": map[string]any{"changes": changes}},
				}
			})
			before, tag := readRoute(t, c, id)
			audit := latestProfileAudit(t, c, id)
			check := checkRoute(t, c, &id, func(r map[string]any) error {
				p := r["message_profile"].(map[string]any)
				want := map[string]any{"changes": changes[:1]}
				if p["profile_id"] != compact || r["own_message_labels"] != true || jsonValue(r["message_labels"]) != `["service"]` || jsonValue(p["route_override"]) != jsonValue(want) || p["route_channels"] != nil {
					return fmt.Errorf("moving from two Labels blocks to one lost the common list or retained a channel")
				}
				return nil
			})
			helperresource.Test(t, helperresource.TestCase{
				ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
				Steps: []helperresource.TestStep{
					{Config: cfg, ResourceName: address, ImportState: true, ImportStateId: importID, ImportStatePersist: true,
						ImportStateCheck: func(states []*terraform.InstanceState) error {
							if len(states) != 1 {
								return fmt.Errorf("expected one imported Route")
							}
							for _, layer := range []string{"route_override", "route_channels.telegram"} {
								for i, block := range []string{first, second} {
									if states[0].Attributes[fmt.Sprintf("message_profile.%s.changes.%d.id", layer, i)] != block {
										return fmt.Errorf("missing imported block %s in %s", block, layer)
									}
								}
							}
							return nil
						}},
					{PreConfig: func() { checkRefusedAssignment(t, c, before, tag, audit) }, Config: cfg, Check: check},
					{Config: cfg, Check: check, ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
				},
			})
		})
	}
}

func TestAccMessageProfileUnknownRouteProfile(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id, tag, audit string
	var before map[string]any
	deleteRouteLater(t, c, &id)
	first := acctest.ProviderConfig + routeHCL(name, name, fmt.Sprintf(`
  message_profile = {
    profile_id = %q
    route_override = {thread = jsonencode({limit = 2})}
  }
`, builtinProfileID(t, c, "compact")))
	unknown := acctest.ProviderConfig + `
resource "terraform_data" "choice" {
  input = "informational"
}
` + routeHCL(name, name, `
  profile = terraform_data.choice.output
  message_profile = { inherit = true }
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: first, Check: captureID(routeResource, &id)},
			{PreConfig: func() {
				before, tag = readRoute(t, c, id)
				audit = latestProfileAudit(t, c, id)
			}, Config: unknown, PlanOnly: true, ExpectError: spaced("Unknown Route profile")},
			{PreConfig: func() { checkRefusedAssignment(t, c, before, tag, audit) }, Config: first, ConfigPlanChecks: helperresource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			}},
		},
	})
}
