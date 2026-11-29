// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
	"github.com/muster-io/terraform-provider-muster/internal/provider"
)

// newFakeTeams is a fakeMuster that serves Teams with their people, which it keeps in tokens by the Team's id,
// Schedules and Users.
func newFakeTeams(t *testing.T) *fakeMuster {
	t.Helper()
	f := &fakeMuster{t: t, objects: map[string]map[string]any{}, version: map[string]int{},
		tokens: map[string][]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/teams", f.listTeams)
	mux.HandleFunc("POST /api/v1/teams", f.createTeam)
	mux.HandleFunc("/api/v1/teams/{id}", f.teamObject)
	mux.HandleFunc("GET /api/v1/teams/{id}/users", f.listTeamUsers)
	mux.HandleFunc("POST /api/v1/teams/{id}/users", f.addTeamUser)
	mux.HandleFunc("DELETE /api/v1/teams/{id}/users/{user}", f.removeTeamUser)
	mux.HandleFunc("POST /api/v1/schedules", f.createSchedule)
	mux.HandleFunc("/api/v1/schedules/{id}", f.scheduleObject)
	mux.HandleFunc("GET /api/v1/users", f.listUsers)
	mux.HandleFunc("GET /api/v1/users/{id}", f.getUser)
	f.srv = httptest.NewServer(f.failing(mux))
	t.Cleanup(f.srv.Close)
	return f
}

// organizationHours are the Working hours that a Team without its own reads.
var organizationHours = map[string]any{"days": []any{"monday", "tuesday", "wednesday", "thursday", "friday"},
	"start": "09:00", "end": "18:00", "time_zone": "UTC"}

// applyTeamWrite stores a write of a Team as Muster reads it back: an omitted list or description keeps the stored
// one (none on create), an entry without a claim reads none, a Destination entry without a condition is any, the
// lists of ids are in the order of their ids, and a Team without Working hours of its own reads the Organization's.
func applyTeamWrite(o, body map[string]any, creating bool) {
	for _, k := range []string{"name", "slug", "own_working_hours", "managed_by"} {
		if v, ok := body[k]; ok {
			o[k] = v
		}
	}
	defaults := map[string]any{"description": "", "matchers": []any{}, "idp_entries": []any{},
		"destination_entries": []any{}, "chain_entries": []any{}, "team_mentions": []any{}}
	for k, empty := range defaults {
		if v, ok := body[k]; ok {
			o[k] = v
		} else if creating {
			o[k] = empty
		}
	}
	for _, e := range o["idp_entries"].([]any) {
		if entry := e.(map[string]any); entry["claim"] == "" {
			delete(entry, "claim")
		}
	}
	for _, list := range []string{"destination_entries", "chain_entries"} {
		entries := o[list].([]any)
		key := strings.TrimSuffix(list, "_entries")
		if key == "destination" {
			key = "destination_id"
		} else {
			key = "chain_id"
		}
		for _, e := range entries {
			if entry := e.(map[string]any); entry["severity_condition"] == nil {
				entry["severity_condition"] = "any"
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].(map[string]any)[key].(string) < entries[j].(map[string]any)[key].(string)
		})
	}
	mentions := o["team_mentions"].([]any)
	for _, m := range mentions {
		mention := m.(map[string]any)
		mention["connection"] = map[string]any{"id": mention["connection_id"], "name": mention["connection_id"],
			"type": "mattermost"}
		mention["available"], mention["unavailable_reason"] = true, nil
	}
	sort.Slice(mentions, func(i, j int) bool {
		return mentions[i].(map[string]any)["connection_id"].(string) <
			mentions[j].(map[string]any)["connection_id"].(string)
	})
	switch {
	case o["own_working_hours"] != true:
		o["working_hours"] = organizationHours
		delete(o, "own")
	case body["working_hours"] != nil:
		o["working_hours"], o["own"] = body["working_hours"], body["working_hours"]
	default:
		o["working_hours"] = o["own"]
	}
}

// teamRead is the stored Team as Muster answers it, without the fake's own fields.
func teamRead(o map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range o {
		if k != "own" {
			out[k] = v
		}
	}
	return out
}

func (f *fakeMuster) createTeam(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.body(r)
	if body["own_working_hours"] == true && body["working_hours"] == nil {
		fakeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "/working_hours")
		return
	}
	id := f.newID("TM")
	o := map[string]any{"id": id, "created_at": "2026-11-29T10:00:00Z", "user_count": 0, "destinations": []any{},
		"chains": []any{}, "mention_connections": []any{}}
	applyTeamWrite(o, body, true)
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	fakeJSON(w, http.StatusCreated, f.etag(id), teamRead(o))
}

// teamObject serves the reads, updates and deletes of a Team; a Team with a Schedule refuses its delete.
func (f *fakeMuster) teamObject(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	o, ok := f.objects[id]
	if !ok || !strings.HasPrefix(id, "TM") {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	ifMatch := r.Header.Get("If-Match")
	switch r.Method {
	case http.MethodGet:
		fakeJSON(w, http.StatusOK, f.etag(id), teamRead(o))
	case http.MethodPut:
		body := f.body(r)
		if ifMatch != f.etag(id) {
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		}
		applyTeamWrite(o, body, false)
		f.version[id]++
		o["etag"] = f.etag(id)
		fakeJSON(w, http.StatusOK, f.etag(id), teamRead(o))
	case http.MethodDelete:
		f.body(r)
		if ifMatch != "" && ifMatch != f.etag(id) {
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		}
		for _, s := range f.objects {
			if s["team_id"] == id {
				fakeProblem(w, http.StatusConflict, "team_in_use", "")
				return
			}
		}
		delete(f.objects, id)
		delete(f.tokens, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		fakeProblem(w, http.StatusMethodNotAllowed, "method", "")
	}
}

// page answers the items in pages of pageSize, every one on one page for 0.
func (f *fakeMuster) page(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	start, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	end := len(items)
	if f.pageSize > 0 && start+f.pageSize < end {
		end = start + f.pageSize
	}
	page := map[string]any{"items": append([]map[string]any{}, items[start:end]...), "next_cursor": nil}
	if end < len(items) {
		page["next_cursor"] = strconv.Itoa(end)
	}
	fakeJSON(w, http.StatusOK, "", page)
}

// ofPrefix are the objects whose ids start with prefix, in the order of their creation, whose fields named match q
// in part, ignoring case.
func (f *fakeMuster) ofPrefix(prefix, q string, fields ...string) []map[string]any {
	var ids []string
	for id := range f.objects {
		if strings.HasPrefix(id, prefix) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	var out []map[string]any
	for _, id := range ids {
		o := f.objects[id]
		match := q == ""
		for _, field := range fields {
			v, _ := o[field].(string)
			match = match || strings.Contains(strings.ToLower(v), strings.ToLower(q))
		}
		if match {
			out = append(out, o)
		}
	}
	return out
}

func (f *fakeMuster) listTeams(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var items []map[string]any
	for _, o := range f.ofPrefix("TM", r.URL.Query().Get("q"), "name", "slug") {
		items = append(items, teamRead(o))
	}
	f.page(w, r, items)
}

func (f *fakeMuster) listUsers(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.page(w, r, f.ofPrefix("SR", r.URL.Query().Get("q"), "name", "login", "email"))
}

func (f *fakeMuster) getUser(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	o, ok := f.objects[id]
	if !ok || !strings.HasPrefix(id, "SR") {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	fakeJSON(w, http.StatusOK, f.etag(id), o)
}

// addUser stores a User with the login, an email when it is not empty, and the status.
func (f *fakeMuster) addUser(login, email, status string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.newID("SR")
	o := map[string]any{"id": id, "name": strings.ToUpper(login[:1]) + login[1:], "login": login, "role": "responder",
		"source": "local", "status": status, "totp_enabled": false, "created_at": "2026-11-29T10:00:00Z",
		"email": nil}
	if email != "" {
		o["email"] = email
	}
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	return id
}

// member is the person userID of the Team teamID, nil when they are not in it.
func (f *fakeMuster) member(teamID, userID string) map[string]any {
	for _, m := range f.tokens[teamID] {
		if m["user"].(map[string]any)["id"] == userID {
			return m
		}
	}
	return nil
}

// setSources puts the person userID in the Team teamID with the sources, or takes them out with none; the caller
// holds no lock.
func (f *fakeMuster) setSources(teamID, userID string, sources ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putSources(teamID, userID, sources)
}

func (f *fakeMuster) putSources(teamID, userID string, sources []string) {
	f.tokens[teamID] = slices.DeleteFunc(f.tokens[teamID], func(m map[string]any) bool {
		return m["user"].(map[string]any)["id"] == userID
	})
	if len(sources) == 0 {
		return
	}
	u := f.objects[userID]
	list := make([]any, len(sources))
	for i, s := range sources {
		list[i] = s
	}
	f.tokens[teamID] = append(f.tokens[teamID], map[string]any{
		"user": map[string]any{"id": userID, "name": u["name"], "login": u["login"], "deactivated": false},
		"role": u["role"], "sources": list, "idp_entries": []any{}, "linked_messengers": []any{}})
}

// sources are the sources of the person userID in the Team teamID, such as "by_hand+idp", or "" outside it.
func (f *fakeMuster) sources(teamID, userID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.member(teamID, userID)
	if m == nil {
		return ""
	}
	var out []string
	for _, s := range m["sources"].([]any) {
		out = append(out, s.(string))
	}
	return strings.Join(out, "+")
}

func (f *fakeMuster) listTeamUsers(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	if _, ok := f.objects[id]; !ok {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	fakeJSON(w, http.StatusOK, "", map[string]any{"items": append([]map[string]any{}, f.tokens[id]...)})
}

func (f *fakeMuster) addTeamUser(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	body := f.body(r)
	userID, _ := body["user_id"].(string)
	if _, ok := f.objects[id]; !ok {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	if _, ok := f.objects[userID]; !ok || !strings.HasPrefix(userID, "SR") {
		fakeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "/user_id")
		return
	}
	status, sources := http.StatusCreated, []string{"by_hand"}
	if m := f.member(id, userID); m != nil {
		var had []string
		for _, s := range m["sources"].([]any) {
			had = append(had, s.(string))
		}
		if slices.Contains(had, "by_hand") {
			status, sources = http.StatusOK, had
		} else {
			sources = append(sources, had...)
		}
	}
	f.putSources(id, userID, sources)
	fakeJSON(w, status, "", f.member(id, userID))
}

func (f *fakeMuster) removeTeamUser(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, userID := r.PathValue("id"), r.PathValue("user")
	f.body(r)
	m := f.member(id, userID)
	if m == nil || !slices.Contains(m["sources"].([]any), any("by_hand")) {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	var rest []string
	for _, s := range m["sources"].([]any) {
		if s != "by_hand" {
			rest = append(rest, s.(string))
		}
	}
	f.putSources(id, userID, rest)
	w.WriteHeader(http.StatusNoContent)
}

// putTeam stores a Team as the web UI made it, with the fields of o over the defaults of a create.
func (f *fakeMuster) putTeam(o map[string]any) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.newID("TM")
	team := map[string]any{"id": id, "created_at": "2026-11-29T10:00:00Z", "user_count": 0, "destinations": []any{},
		"chains": []any{}, "mention_connections": []any{}, "managed_by": nil}
	applyTeamWrite(team, o, true)
	f.objects[id], f.version[id] = team, 1
	team["etag"] = f.etag(id)
	return id
}

// teamCase is the Team resource with the smallest configuration that creates it, and one with every attribute.
var (
	teamConfig = map[string]any{"name": "Payments", "slug": "payments"}
	fullTeam   = map[string]any{"name": "Payments", "slug": "payments", "description": "The payments team",
		"own_working_hours": true,
		"working_hours": map[string]any{"days": []any{"friday", "monday"}, "start": "10:00", "end": "19:00",
			"time_zone": "Europe/Berlin"},
		"matchers": []any{map[string]any{"label": "namespace", "op": "=~", "value": "checkout|billing"}},
		"idp_entries": []any{map[string]any{"claim": "groups", "group": "teams/payments/*"},
			map[string]any{"claim": "", "group": "payments"}},
		"team_mentions": []any{map[string]any{"connection_id": "CN2", "group": "payments_team"},
			map[string]any{"connection_id": "CN1", "group": "payments", "group_id": "S0PAY"}}}
)

func TestTeamResource_schema(t *testing.T) {
	h := fakeHarness(t, "muster_team", newFakeTeams(t))
	for _, name := range []string{"description", "own_working_hours", "matchers", "idp_entries", "team_mentions"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsOptional() || !a.IsComputed() {
			t.Errorf("%s is not optional with a default", name)
		}
	}
	if a := h.sch.Attributes["working_hours"]; a == nil || !a.IsOptional() || a.IsComputed() {
		t.Error("working_hours is not optional")
	}
	for _, name := range []string{"destination_entries", "chain_entries", "user_count", "mention_connections",
		"destinations", "chains", "managed_by", "created_at", "users", "members"} {
		if _, ok := h.sch.Attributes[name]; ok {
			t.Errorf("%s is an attribute", name)
		}
	}
}

func TestTeamResource_lifecycle(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_team", f)
	state, diags := h.create(fullTeam)
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPost)
	if w.body["managed_by"] != "terraform" || w.body["own_working_hours"] != true ||
		jsonText(t, w.body["idp_entries"]) != `[{"claim":"groups","group":"teams/payments/*"},{"group":"payments"}]` ||
		len(w.body["team_mentions"].([]any)) != 2 || w.body["description"] != "The payments team" {
		t.Fatalf("create body %v", w.body)
	}
	for _, k := range []string{"destination_entries", "chain_entries"} {
		if _, ok := w.body[k]; ok {
			t.Errorf("the create sent %s", k)
		}
	}
	id := stringAt(t, state, path.Root("id")).ValueString()
	if !strings.HasPrefix(id, "TM") || stringAt(t, state, path.Root("etag")).ValueString() != `"1"` {
		t.Fatalf("state %v", state.Raw)
	}
	// The entry without a claim reads none, which the state keeps empty; Muster orders the Team mentions.
	if got := stringAt(t, state, path.Root("idp_entries").AtListIndex(1).AtName("claim")); got.ValueString() != "" ||
		got.IsNull() {
		t.Errorf("claim %s", got)
	}
	planned := h.state(fullTeam)
	if !attribute[types.Set](t, planned, path.Root("team_mentions")).Equal(attribute[types.Set](t, state,
		path.Root("team_mentions"))) {
		t.Fatal("the Team mentions as read differ from the configuration's")
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v, created %v", refreshed.Raw, state.Raw)
	}

	// The Team's Destination entries, which muster_team_destinations writes, give the Team a new ETag: the update
	// reads it again, sends that ETag and leaves the entries alone.
	f.change(id, func(o map[string]any) {
		o["destination_entries"] = []any{map[string]any{"destination_id": "DS1", "severity_condition": "critical"}}
	})
	state, diags = h.update(state, withConfig(fullTeam, map[string]any{"name": "Payments EU"}))
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	if w.ifMatch != `"2"` || w.body["name"] != "Payments EU" || w.body["managed_by"] != "terraform" {
		t.Fatalf("update %+v", w)
	}
	for _, k := range []string{"destination_entries", "chain_entries"} {
		if _, ok := w.body[k]; ok {
			t.Errorf("the update sent %s", k)
		}
	}
	if got := jsonText(t, f.objects[id]["destination_entries"]); got !=
		`[{"destination_id":"DS1","severity_condition":"critical"}]` {
		t.Errorf("destination_entries %s", got)
	}
	if stringAt(t, state, path.Root("etag")).ValueString() != `"3"` {
		t.Errorf("etag %s", stringAt(t, state, path.Root("etag")))
	}

	// Back to the defaults: Working hours of the Organization, which the state does not hold, and no lists. The
	// harness plans no defaults: a null stands for one.
	state, diags = h.update(state, withConfig(teamConfig, map[string]any{"description": nil,
		"own_working_hours": nil, "matchers": nil, "idp_entries": nil, "team_mentions": nil}))
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	if w.body["own_working_hours"] != false || w.body["working_hours"] != nil || w.body["description"] != "" ||
		jsonText(t, w.body["matchers"]) != "[]" || jsonText(t, w.body["idp_entries"]) != "[]" ||
		jsonText(t, w.body["team_mentions"]) != "[]" {
		t.Fatalf("update %+v", w)
	}
	if !attribute[types.Object](t, state, path.Root("working_hours")).IsNull() {
		t.Errorf("working_hours %s", attribute[types.Object](t, state, path.Root("working_hours")))
	}

	// A change of the managed part in Muster since the refresh stops the update without a write.
	f.change(id, func(o map[string]any) { o["description"] = "by hand" })
	writes := f.writeCount()
	_, diags = h.update(state, withConfig(teamConfig, map[string]any{"name": "Payments 2"}))
	hasError(t, diags, `Team "Payments" changed in Muster since Terraform last read it`)
	if f.writeCount() != writes {
		t.Fatal("the update wrote")
	}
	state, diags = h.read(state)
	mustOK(t, diags)

	// A Team with a Schedule refuses its delete with Muster's code; without it, the delete sends the read's ETag.
	f.put("SC000000000099", map[string]any{"team_id": id})
	hasError(t, h.delete(state), `Cannot delete Team "Payments"`)
	hasError(t, h.delete(state), "(team_in_use)")
	f.remove("SC000000000099")
	f.change(id, func(o map[string]any) {
		o["destination_entries"] = []any{}
	})
	mustOK(t, h.delete(state))
	if w := f.lastWrite(http.MethodDelete); w.ifMatch != f.etag(id) {
		t.Errorf("delete sent If-Match %s, the read %s", w.ifMatch, f.etag(id))
	}
	gone, diags := h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("a deleted Team stayed in the state")
	}
	mustOK(t, h.delete(state))
}

func TestTeamResource_errors(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_team", f)
	f.failNext(http.MethodPost, "/teams", http.StatusUnprocessableEntity, "validation_failed", "/slug")
	_, diags := h.create(teamConfig)
	errorAt(t, diags, path.Root("slug"), "invalid_format")
	f.failNext(http.MethodPost, "/teams", http.StatusUnprocessableEntity, "validation_failed",
		"/idp_entries/0/group")
	_, diags = h.create(withConfig(teamConfig, map[string]any{"idp_entries": []any{map[string]any{"group": "*"}}}))
	errorAt(t, diags, path.Root("idp_entries").AtListIndex(0).AtName("group"), "invalid_format")

	state, diags := h.create(teamConfig)
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.failNext(http.MethodGet, "/teams/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Team "Payments"`)
	f.failNext(http.MethodGet, "/teams/", http.StatusForbidden, "forbidden", "")
	_, diags = h.update(state, teamConfig)
	hasError(t, diags, `Cannot read Team "Payments"`)
	f.failNext(http.MethodPut, "/teams/", http.StatusConflict, "slug_taken", "")
	_, diags = h.update(state, teamConfig)
	hasError(t, diags, `Cannot update Team "Payments"`)
	f.failNext(http.MethodDelete, "/teams/", http.StatusNotFound, "not_found", "")
	mustOK(t, h.delete(state))

	// Imported by its public_id, the Team reads as created; an id that names nothing imports nothing.
	state, diags = h.create(fullTeam)
	mustOK(t, diags)
	imported, diags := h.importAndRead(stringAt(t, state, path.Root("id")).ValueString())
	mustOK(t, diags)
	if !imported.Raw.Equal(state.Raw) {
		t.Fatalf("imported %v, created %v", imported.Raw, state.Raw)
	}
	imported, diags = h.importAndRead("TM00000000NONE")
	mustOK(t, diags)
	if !imported.Raw.IsNull() || id == "" {
		t.Fatalf("imported %v", imported.Raw)
	}
}

func TestTeamResource_validate(t *testing.T) {
	h := fakeHarness(t, "muster_team", newFakeTeams(t))
	hours := fullTeam["working_hours"]
	errorAt(t, h.validate(withConfig(teamConfig, map[string]any{"own_working_hours": true}), true),
		path.Root("working_hours"), "needs its working_hours")
	errorAt(t, h.validate(withConfig(teamConfig, map[string]any{"working_hours": hours}), true),
		path.Root("working_hours"), "only with own_working_hours = true")
	errorAt(t, h.validate(withConfig(teamConfig, map[string]any{"own_working_hours": false, "working_hours": hours}),
		true), path.Root("working_hours"), "only with own_working_hours = true")
	for _, cfg := range []map[string]any{teamConfig, fullTeam,
		withConfig(teamConfig, map[string]any{"own_working_hours": tftypes.NewValue(tftypes.Bool,
			tftypes.UnknownValue)})} {
		mustOK(t, h.validate(cfg, true))
	}
}

// TestTeamResource_sharedWithItsList: muster_team and muster_team_destinations write one Team in the same apply, in
// parallel: each holds the Team's lock and writes after its own fresh read, so that neither gets a 412 (C-33.FR-8).
func TestTeamResource_sharedWithItsList(t *testing.T) {
	f := newFakeTeams(t)
	team := fakeHarness(t, "muster_team", f)
	list := fakeHarness(t, "muster_team_destinations", f)
	teamState, diags := team.create(teamConfig)
	mustOK(t, diags)
	id := stringAt(t, teamState, path.Root("id")).ValueString()
	listState, diags := list.create(map[string]any{"team_id": id, "entries": []any{}})
	mustOK(t, diags)
	for i := range 10 {
		var wg sync.WaitGroup
		var teamDiags, listDiags []string
		var nextTeam, nextList tfsdk.State
		name := fmt.Sprintf("Payments %d", i)
		entries := []any{map[string]any{"destination_id": fmt.Sprintf("DS%d", i), "severity_condition": "critical"}}
		wg.Go(func() {
			s, d := team.update(teamState, withConfig(teamConfig, map[string]any{"name": name}))
			nextTeam, teamDiags = s, errorTexts(d)
		})
		wg.Go(func() {
			s, d := list.update(listState, map[string]any{"team_id": id, "entries": entries})
			nextList, listDiags = s, errorTexts(d)
		})
		wg.Wait()
		if len(teamDiags) > 0 || len(listDiags) > 0 {
			t.Fatalf("round %d: %v %v", i, teamDiags, listDiags)
		}
		teamState, listState = nextTeam, nextList
		if o := f.objects[id]; o["name"] != name || jsonText(t, o["destination_entries"]) !=
			fmt.Sprintf(`[{"destination_id":"DS%d","severity_condition":"critical"}]`, i) {
			t.Fatalf("round %d: Team %v", i, o)
		}
	}
}

func TestTeamResources_notConfigured(t *testing.T) {
	for _, name := range []string{"muster_team", "muster_team_destinations", "muster_team_member",
		"muster_schedule"} {
		r := resourceNamed(t, name)
		schemaResp := &resource.SchemaResponse{}
		r.Schema(t.Context(), resource.SchemaRequest{}, schemaResp)
		typ := schemaResp.Schema.Type().TerraformType(t.Context())
		state := tfsdk.State{Schema: schemaResp.Schema, Raw: tfValue(t, typ, map[string]any{})}
		plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: state.Raw}
		config := tfsdk.Config{Schema: schemaResp.Schema, Raw: state.Raw}
		readResp := &resource.ReadResponse{State: state}
		r.Read(t.Context(), resource.ReadRequest{State: state}, readResp)
		hasError(t, readResp.Diagnostics, "Provider not configured")
		createResp := &resource.CreateResponse{State: state}
		r.Create(t.Context(), resource.CreateRequest{Plan: plan, Config: config}, createResp)
		hasError(t, createResp.Diagnostics, "Provider not configured")
		if name != "muster_team_member" {
			updateResp := &resource.UpdateResponse{State: state}
			r.Update(t.Context(), resource.UpdateRequest{Plan: plan, Config: config, State: state}, updateResp)
			hasError(t, updateResp.Diagnostics, "Provider not configured")
		}
		deleteResp := &resource.DeleteResponse{State: state}
		r.Delete(t.Context(), resource.DeleteRequest{State: state}, deleteResp)
		hasError(t, deleteResp.Diagnostics, "Provider not configured")
		configureResp := &resource.ConfigureResponse{}
		r.(resource.ResourceWithConfigure).Configure(t.Context(), resource.ConfigureRequest{ProviderData: "x"},
			configureResp)
		hasError(t, configureResp.Diagnostics, "Unexpected provider data")
	}
	for _, name := range []string{"muster_user", "muster_team"} {
		d := dataSourceNamed(t, name)
		schemaResp := &datasource.SchemaResponse{}
		d.Schema(t.Context(), datasource.SchemaRequest{}, schemaResp)
		typ := schemaResp.Schema.Type().TerraformType(t.Context())
		config := tfsdk.Config{Schema: schemaResp.Schema, Raw: tfValue(t, typ, map[string]any{"id": "X"})}
		readResp := &datasource.ReadResponse{State: tfsdk.State{Schema: schemaResp.Schema, Raw: config.Raw}}
		d.Read(t.Context(), datasource.ReadRequest{Config: config}, readResp)
		hasError(t, readResp.Diagnostics, "Provider not configured")
		configureResp := &datasource.ConfigureResponse{}
		d.(datasource.DataSourceWithConfigure).Configure(t.Context(), datasource.ConfigureRequest{ProviderData: "x"},
			configureResp)
		hasError(t, configureResp.Diagnostics, "instead of the provider's client")
	}
}

func dataSourceNamed(t *testing.T, typeName string) datasource.DataSource {
	t.Helper()
	for _, factory := range provider.New("test")().DataSources(t.Context()) {
		d := factory()
		meta := &datasource.MetadataResponse{}
		d.Metadata(t.Context(), datasource.MetadataRequest{ProviderTypeName: "muster"}, meta)
		if meta.TypeName == typeName {
			return d
		}
	}
	t.Fatalf("no data source %s", typeName)
	return nil
}

// The acceptance tests, against muster dev and its fake servers.

const teamResource = "muster_team.this"

// teamHCL is muster_team "this" with the name, the slug and the attributes of body.
func teamHCL(name, slug, body string) string {
	return fmt.Sprintf(`
resource "muster_team" "this" {
  name = %q
  slug = %q
%s
}
`, name, slug, body)
}

func readTeam(t *testing.T, c *client.Client, id string) (map[string]any, string) {
	t.Helper()
	resp, err := c.GetTeamWithResponse(cleanupContext(), id)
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

// changeTeam changes a Team behind Terraform's back: change edits the request body that writes the read back with
// its lists and its mark.
func changeTeam(t *testing.T, c *client.Client, id string, change func(in map[string]any)) {
	t.Helper()
	read, etag := readTeam(t, c, id)
	in := map[string]any{}
	for _, k := range []string{"name", "slug", "description", "own_working_hours", "matchers", "idp_entries",
		"destination_entries", "chain_entries", "managed_by"} {
		in[k] = read[k]
	}
	if read["own_working_hours"] == true {
		in["working_hours"] = read["working_hours"]
	}
	mentions := []any{}
	for _, m := range read["team_mentions"].([]any) {
		mention := m.(map[string]any)
		mentions = append(mentions, map[string]any{"connection_id": mention["connection_id"], "group": mention["group"],
			"group_id": mention["group_id"]})
	}
	in["team_mentions"] = mentions
	change(in)
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var body gen.TeamInput
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	resp, err := c.UpdateTeamWithResponse(cleanupContext(), id, &gen.UpdateTeamParams{IfMatch: etag}, body)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

func checkTeam(t *testing.T, c *client.Client, id *string, check func(team map[string]any) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		team, _ := readTeam(t, c, *id)
		return check(team)
	}
}

// teamGone is the CheckDestroy of the tests that keep the Team's id in id: Muster answers 404 for a deleted Team.
func teamGone(c *client.Client, id *string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if *id == "" {
			return nil
		}
		resp, err := c.GetTeamWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Team %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return nil
	}
}

// deleteTeamLater deletes the Team id when the test ends, for a test that stops before its destroy.
func deleteTeamLater(t *testing.T, c *client.Client, id *string) {
	t.Cleanup(func() {
		if *id != "" {
			_, _ = c.DeleteTeamWithResponse(cleanupContext(), *id, &gen.DeleteTeamParams{})
		}
	})
}

// idpText is the identity provider entries of a read, such as "groups:a/b/* :payments".
func idpText(team map[string]any) string {
	var out []string
	for _, e := range team["idp_entries"].([]any) {
		entry := e.(map[string]any)
		claim, _ := entry["claim"].(string)
		out = append(out, claim+":"+entry["group"].(string))
	}
	return strings.Join(out, " ")
}

func mentionsOfTeam(team map[string]any) string {
	var out []string
	for _, m := range team["team_mentions"].([]any) {
		mention := m.(map[string]any)
		out = append(out, fmt.Sprintf("%v=%v", mention["connection_id"], mention["group"]))
	}
	return strings.Join(out, " ")
}

// mattermostConnectionB is muster_mattermost_connection "this" of the second bot of the second fake Mattermost server,
// as in the tests of the Connections, whose groups a Team mention may name.
func mattermostConnectionB(name string) string {
	return mattermostConfig(name+"-bot", fmt.Sprintf("  bot_token = %q\n", mattermostTokenB))
}

// TestAccTeam_basic: a Team is created with its slug, description, Working hours of its own, Team matchers,
// identity provider entries (a subtree among them) and a Team mention on a Mattermost Connection of the second fake
// server, updated and returned to the defaults, each write marked managed_by terraform; each second plan shows no
// change, its lists and counts are not attributes, and a change through the API is undone (C-33.FR-5, FR-7, FR-13,
// FR-19).
func TestAccTeam_basic(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var id, connection string
	full := `
  description       = "The payments team"
  own_working_hours = true
  working_hours     = { days = ["monday", "friday"], start = "10:00", end = "19:00", time_zone = "Europe/Berlin" }
  matchers          = [{ label = "namespace", op = "=~", value = "checkout|billing" }]
  idp_entries = [
    { claim = "groups", group = "teams/payments/*" },
    { group = "payments" },
  ]
  team_mentions = [{ connection_id = muster_mattermost_connection.this.id, group = "payments_team" }]
`
	connectionConfig := mattermostConnectionB("tf-acc-" + randomString(8))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: connectionConfig + teamHCL("tf-acc Payments "+slug, slug, full),
				Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &id),
					captureID(mattermostResource, &connection),
					checkTeam(t, c, &id, func(team map[string]any) error {
						hours := team["working_hours"].(map[string]any)
						if team["slug"] != slug || team["managed_by"] != "terraform" ||
							team["description"] != "The payments team" || team["own_working_hours"] != true ||
							fmt.Sprint(hours["days"]) != "[monday friday]" || hours["time_zone"] != "Europe/Berlin" ||
							idpText(team) != "groups:teams/payments/* :payments" ||
							mentionsOfTeam(team) != connection+"=payments_team" ||
							jsonText(t, team["matchers"]) != `[{"label":"namespace","op":"=~","value":"checkout|billing"}]` {
							return fmt.Errorf("Team %v", team)
						}
						return nil
					}),
					noAttributes(teamResource, "destination_entries", "chain_entries", "user_count",
						"mention_connections", "destinations", "chains", "managed_by", "created_at")),
			},
			{
				Config: connectionConfig + teamHCL("tf-acc Payments EU "+slug, slug+"-eu", `
  idp_entries = [{ group = "payments-eu" }]
`),
				Check: checkTeam(t, c, &id, func(team map[string]any) error {
					if team["name"] != "tf-acc Payments EU "+slug || team["slug"] != slug+"-eu" ||
						team["managed_by"] != "terraform" || team["description"] != "" ||
						team["own_working_hours"] != false || idpText(team) != ":payments-eu" ||
						mentionsOfTeam(team) != "" || jsonText(t, team["matchers"]) != "[]" {
						return fmt.Errorf("Team %v", team)
					}
					return nil
				}),
			},
			{
				PreConfig: func() {
					changeTeam(t, c, id, func(in map[string]any) {
						in["description"] = "by hand"
						in["matchers"] = []any{map[string]any{"label": "a", "op": "=", "value": "b"}}
					})
				},
				Config: connectionConfig + teamHCL("tf-acc Payments EU "+slug, slug+"-eu", `
  idp_entries = [{ group = "payments-eu" }]
`),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(teamResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkTeam(t, c, &id, func(team map[string]any) error {
					if team["description"] != "" || jsonText(t, team["matchers"]) != "[]" {
						return fmt.Errorf("Team %v after the apply", team)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccTeam_import: imported by its public_id, a Team with every attribute plans without changes (C-33.FR-9,
// AC-7).
func TestAccTeam_import(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var id string
	config := mattermostConnectionB("tf-acc-"+randomString(8)) + teamHCL("tf-acc "+slug, slug, `
  description       = "d"
  own_working_hours = true
  working_hours     = { days = ["tuesday"], start = "08:00", end = "16:30", time_zone = "UTC" }
  matchers          = [{ label = "team", op = "=", value = "x" }]
  idp_entries       = [{ claim = "roles", group = "a/b/*" }]
  team_mentions     = [{ connection_id = muster_mattermost_connection.this.id, group = "devops_team" }]
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(teamResource, &id)},
			{Config: config, ResourceName: teamResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: teamResource, ImportState: true, ImportStateVerify: true},
		},
	})
}

// TestAccTeam_refusedDelete: destroying a Team that has a Schedule made through the API, which Terraform does not
// manage, is refused by Muster with its code, and the Team stays (C-33.FR-17).
func TestAccTeam_refusedDelete(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var id, schedule string
	deleteTeamLater(t, c, &id)
	t.Cleanup(func() {
		if schedule != "" {
			_, _ = c.DeleteScheduleWithResponse(cleanupContext(), schedule, &gen.DeleteScheduleParams{})
		}
	})
	config := acctest.ProviderConfig + teamHCL("tf-acc "+slug, slug, "")
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(teamResource, &id)},
			{
				PreConfig: func() {
					resp, err := c.CreateScheduleWithResponse(t.Context(), gen.ScheduleInput{TeamId: id,
						Name: "by hand", RotationLayers: []gen.RotationLayerInput{}})
					if err != nil {
						t.Fatal(err)
					}
					checkResponse(t, resp.HTTPResponse, resp.Body)
					schedule = resp.JSON201.Id
				},
				Config:      config,
				Destroy:     true,
				ExpectError: regexp.MustCompile(`(?s)Cannot\s+delete\s+Team.*\(team_in_use\)`),
			},
			{
				PreConfig: func() {
					resp, err := c.DeleteScheduleWithResponse(t.Context(), schedule, &gen.DeleteScheduleParams{})
					if err != nil {
						t.Fatal(err)
					}
					checkResponse(t, resp.HTTPResponse, resp.Body)
					schedule = ""
				},
				Config: config,
				Check: checkTeam(t, c, &id, func(team map[string]any) error {
					if team["slug"] != slug {
						return fmt.Errorf("Team %v after the refused destroy", team)
					}
					return nil
				}),
			},
		},
	})
}
