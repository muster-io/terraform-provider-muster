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
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// newFakeConfig is a fakeMuster that serves Destinations with the named Secrets of outgoing webhooks, which it keeps
// in tokens by the Destination's id, Lookup tables and Link rules.
func newFakeConfig(t *testing.T) *fakeMuster {
	t.Helper()
	f := &fakeMuster{t: t, objects: map[string]map[string]any{}, version: map[string]int{},
		tokens: map[string][]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/destinations", f.createDestination)
	mux.HandleFunc("/api/v1/destinations/{id}", f.configObject(applyDestinationWrite))
	mux.HandleFunc("GET /api/v1/destinations/{id}/secrets", f.listDestinationSecrets)
	mux.HandleFunc("PUT /api/v1/destinations/{id}/secrets/{name}", f.setDestinationSecret)
	mux.HandleFunc("DELETE /api/v1/destinations/{id}/secrets/{name}", f.deleteDestinationSecret)
	mux.HandleFunc("POST /api/v1/lookup-tables", f.createConfig("TB", applyLookupTableWrite))
	mux.HandleFunc("/api/v1/lookup-tables/{id}", f.configObject(applyLookupTableWrite))
	mux.HandleFunc("POST /api/v1/link-rules", f.createConfig("KR", applyLinkRuleWrite))
	mux.HandleFunc("/api/v1/link-rules/{id}", f.configObject(applyLinkRuleWrite))
	f.srv = httptest.NewServer(f.failing(mux))
	t.Cleanup(f.srv.Close)
	return f
}

// allMentionEvents are the events of a Mention entry written without them, as Muster reads it.
var allMentionEvents = []any{"new_alert_group", "new_alerts", "reopen", "ack_timeout", "snooze_ended",
	"rise_to_urgent", "storm_started"}

func (f *fakeMuster) createDestination(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.body(r)
	id := f.newID("DS")
	o := map[string]any{"id": id, "created_at": "2026-11-29T10:00:00Z", "health": map[string]any{"state": "ok"},
		"routes": []any{}, "teams": []any{}, "owning_team": nil, "mention_warnings": []any{},
		"buttons": map[string]any{"source": "organization"}}
	created := map[string]any{"destination": o, "signing_secret": nil}
	if body["type"] == "webhook" {
		delete(o, "buttons")
		o["proxy"] = map[string]any{"enabled": false, "username": nil, "password_status": secretStatus(false)}
		o["signing_secret_status"] = secretStatus(true)
		o["warnings"] = []any{}
		created["signing_secret"] = "whsec_" + id
	}
	applyDestinationWrite(o, body)
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	fakeJSON(w, http.StatusCreated, f.etag(id), created)
}

// applyDestinationWrite stores a write as Muster reads it back: an entry without events has all of them, the set
// organization has no items, and an outgoing webhook drops the requests of the mode it does not send.
func applyDestinationWrite(o, body map[string]any) {
	for k, v := range body {
		switch k {
		case "type":
			if _, ok := o["type"]; !ok {
				o[k] = v
			}
		case "proxy":
			applyProxyWrite(o, v)
		case "mention_entries":
			entries, _ := v.([]any)
			for _, e := range entries {
				if entry := e.(map[string]any); entry["events"] == nil {
					entry["events"] = allMentionEvents
				}
			}
			o[k] = entries
		case "buttons":
			if b, _ := v.(map[string]any); b["source"] == "organization" {
				v = map[string]any{"source": "organization"}
			}
			o[k] = v
		default:
			o[k] = v
		}
	}
	switch o["mode"] {
	case "events":
		delete(o, "template")
	case "template":
		delete(o, "events")
	}
}

func applyLookupTableWrite(o, body map[string]any) {
	for k, v := range body {
		o[k] = v
	}
	if _, ok := o["description"]; !ok {
		o["description"] = ""
	}
	entries, _ := o["entries"].([]any)
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].(map[string]any)["key"].(string) < entries[j].(map[string]any)["key"].(string)
	})
}

func applyLinkRuleWrite(o, body map[string]any) {
	for k, v := range body {
		o[k] = v
	}
	if scope, _ := o["scope"].(map[string]any); scope["type"] == "alert_group" {
		scope["label"] = nil
	}
}

// createConfig serves the create of a Lookup table or a Link rule, whose ids start with prefix.
func (f *fakeMuster) createConfig(prefix string, apply func(o, body map[string]any)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		body := f.body(r)
		id := f.newID(prefix)
		o := map[string]any{"id": id, "created_at": "2026-11-29T10:00:00Z"}
		if prefix == "KR" {
			o["builtin"] = false
		}
		apply(o, body)
		f.objects[id], f.version[id] = o, 1
		o["etag"] = f.etag(id)
		fakeJSON(w, http.StatusCreated, f.etag(id), o)
	}
}

// configObject serves the reads, updates and deletes of a Destination, a Lookup table or a Link rule; the built-in
// Link rule refuses its delete and a change of its name.
func (f *fakeMuster) configObject(apply func(o, body map[string]any)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		o, ok := f.objects[id]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "not_found", "")
			return
		}
		ifMatch := r.Header.Get("If-Match")
		switch r.Method {
		case http.MethodGet:
			fakeJSON(w, http.StatusOK, f.etag(id), o)
		case http.MethodPut:
			body := f.body(r)
			switch {
			case ifMatch != f.etag(id):
				fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
				return
			case o["builtin"] == true && body["name"] != o["name"]:
				fakeProblem(w, http.StatusConflict, "builtin_immutable", "")
				return
			}
			apply(o, body)
			f.version[id]++
			o["etag"] = f.etag(id)
			fakeJSON(w, http.StatusOK, f.etag(id), o)
		case http.MethodDelete:
			f.body(r)
			switch {
			case ifMatch != "" && ifMatch != f.etag(id):
				fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
				return
			case o["builtin"] == true:
				fakeProblem(w, http.StatusConflict, "builtin_immutable", "")
				return
			}
			delete(f.objects, id)
			delete(f.tokens, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			fakeProblem(w, http.StatusMethodNotAllowed, "method", "")
		}
	}
}

// webhookSecrets is the outgoing webhook id with its Secrets, or false when it does not answer them.
func (f *fakeMuster) webhookSecrets(w http.ResponseWriter, id string) bool {
	o, ok := f.objects[id]
	switch {
	case !ok:
		fakeProblem(w, http.StatusNotFound, "not_found", "")
	case o["type"] != "webhook":
		fakeProblem(w, http.StatusConflict, "not_webhook_destination", "")
	default:
		return true
	}
	return false
}

func (f *fakeMuster) listDestinationSecrets(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	if !f.webhookSecrets(w, id) {
		return
	}
	fakeJSON(w, http.StatusOK, f.etag(id), map[string]any{"items": append([]map[string]any{}, f.tokens[id]...)})
}

func (f *fakeMuster) setDestinationSecret(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, name := r.PathValue("id"), r.PathValue("name")
	body := f.body(r)
	if !f.webhookSecrets(w, id) {
		return
	}
	if m := r.Header.Get("If-Match"); m != "" && m != f.etag(id) {
		fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
		return
	}
	if body["value"] == nil {
		fakeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "/value")
		return
	}
	f.putSecret(id, name)
	fakeJSON(w, http.StatusOK, f.etag(id), map[string]any{"name": name, "set": true})
}

// putSecret sets the Secret name of the outgoing webhook id, as setDestinationSecret does, with the caller holding
// the lock: a new version of the Destination.
func (f *fakeMuster) putSecret(id, name string) {
	secrets := slices.DeleteFunc(f.tokens[id], func(s map[string]any) bool { return s["name"] == name })
	secrets = append(secrets, map[string]any{"name": name, "set": true, "updated_at": "2026-11-29T10:00:00Z"})
	sort.Slice(secrets, func(i, j int) bool { return secrets[i]["name"].(string) < secrets[j]["name"].(string) })
	f.tokens[id] = secrets
	f.version[id]++
	f.objects[id]["etag"] = f.etag(id)
}

func (f *fakeMuster) deleteDestinationSecret(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, name := r.PathValue("id"), r.PathValue("name")
	f.body(r)
	if !f.webhookSecrets(w, id) {
		return
	}
	if m := r.Header.Get("If-Match"); m != "" && m != f.etag(id) {
		fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
		return
	}
	before := len(f.tokens[id])
	f.tokens[id] = slices.DeleteFunc(f.tokens[id], func(s map[string]any) bool { return s["name"] == name })
	if len(f.tokens[id]) == before {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	f.version[id]++
	f.objects[id]["etag"] = f.etag(id)
	w.WriteHeader(http.StatusNoContent)
}

// secretNames are the names of the Secrets of the outgoing webhook id.
func (f *fakeMuster) secretNames(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, s := range f.tokens[id] {
		names = append(names, s["name"].(string))
	}
	return names
}

// writesTo are the writes with method whose path ends with suffix.
func (f *fakeMuster) writesTo(method, suffix string) []fakeMusterWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeMusterWrite
	for _, w := range f.writes {
		if w.method == method && strings.HasSuffix(w.path, suffix) {
			out = append(out, w)
		}
	}
	return out
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// destinationCase is a Destination resource with the smallest configuration that creates it.
type destinationCase struct {
	resource, typ string
	config        map[string]any
	// limiter is the limiter of a configuration without one.
	limiter string
}

var destinationCases = []destinationCase{
	{resource: "muster_mattermost_destination", typ: "mattermost", limiter: `{"limit":5,"per_seconds":1}`,
		config: map[string]any{"name": "mm", "connection_id": "CN000000000001", "team_id": "team-dev",
			"channel_id": "ch-alerts"}},
	{resource: "muster_telegram_destination", typ: "telegram", limiter: `{"limit":10,"per_seconds":60}`,
		config: map[string]any{"name": "tg", "connection_id": "CN000000000002", "channel_id": "@muster_alerts"}},
	{resource: "muster_bridge_destination", typ: "bridge", limiter: `{"limit":30,"per_seconds":60}`,
		config: map[string]any{"name": "br", "connection_id": "CN000000000003", "channel_id": "ch-alerts"}},
	{resource: "muster_slack_destination", typ: "slack", limiter: `{"limit":30,"per_seconds":60}`,
		config: map[string]any{"name": "sl", "connection_id": "CN000000000004", "channel_id": "C0FAKEALERTS"}},
	{resource: "muster_webhook_destination", typ: "webhook", limiter: `{"limit":5,"per_seconds":1}`,
		config: map[string]any{"name": "hook", "mode": "events",
			"events": map[string]any{"url": "http://hooks.example.org/x", "headers": []any{}}}},
}

func TestDestinationResources_schema(t *testing.T) {
	for _, tc := range destinationCases {
		h := fakeHarness(t, tc.resource, newFakeConfig(t))
		for _, name := range []string{"mention_entries", "limiter"} {
			if a := h.sch.Attributes[name]; a == nil || !a.IsOptional() || !a.IsComputed() {
				t.Errorf("%s: %s has no default", tc.resource, name)
			}
		}
		if a := h.sch.Attributes["owning_team_id"]; a == nil || !a.IsOptional() || a.IsComputed() {
			t.Errorf("%s: owning_team_id", tc.resource)
		}
		for _, name := range []string{"id", "etag"} {
			if a := h.sch.Attributes[name]; a == nil || !a.IsComputed() || a.IsOptional() {
				t.Errorf("%s: %s is not computed", tc.resource, name)
			}
		}
		for _, name := range []string{"type", "mentions", "health", "mention_warnings", "routes", "teams",
			"owning_team", "managed_by", "created_at", "template_error", "warnings", "signing_secret_status"} {
			if _, ok := h.sch.Attributes[name]; ok {
				t.Errorf("%s: %s is an attribute", tc.resource, name)
			}
		}
		entry := h.sch.Attributes["mention_entries"].(schema.ListNestedAttribute).NestedObject.Attributes
		target := entry["target"].(schema.SingleNestedAttribute).Attributes
		for _, name := range []string{"kind", "everyone", "user_id", "group", "group_id", "team_id"} {
			if target[name] == nil {
				t.Errorf("%s: no target.%s", tc.resource, name)
			}
		}
		if events := entry["events"]; !events.IsOptional() || !events.IsComputed() {
			t.Errorf("%s: events has no default", tc.resource)
		}
		_, buttons := h.sch.Attributes["buttons"]
		if buttons != (tc.typ != "webhook") {
			t.Errorf("%s: buttons %v", tc.resource, buttons)
		}
	}
}

func TestDestinationResources_lifecycle(t *testing.T) {
	for _, tc := range destinationCases {
		t.Run(tc.typ, func(t *testing.T) {
			f := newFakeConfig(t)
			h := fakeHarness(t, tc.resource, f)
			entries := []any{
				map[string]any{"target": map[string]any{"kind": "everyone", "everyone": "channel"},
					"events": []any{"ack_timeout"}},
				map[string]any{"target": map[string]any{"kind": "user", "user_id": "SR000000000001"},
					"events": []any{"storm_started"}},
			}
			state, diags := h.create(withConfig(tc.config, map[string]any{"mention_entries": entries}))
			mustOK(t, diags)
			w := f.lastWrite(http.MethodPost)
			if w.body["type"] != tc.typ || w.body["managed_by"] != "terraform" || w.body["mentions"] != nil {
				t.Fatalf("create body %v", w.body)
			}
			if got := jsonText(t, w.body["limiter"]); got != tc.limiter {
				t.Errorf("limiter %s", got)
			}
			if got := jsonText(t, w.body["mention_entries"]); got != `[{"events":["ack_timeout"],"target":`+
				`{"everyone":"channel","kind":"everyone"}},{"events":["storm_started"],"target":{"kind":"user",`+
				`"user_id":"SR000000000001"}}]` {
				t.Errorf("mention_entries %s", got)
			}
			if v, sent := w.body["owning_team_id"]; !sent || v != nil {
				t.Errorf("owning_team_id %v", v)
			}
			if tc.typ != "webhook" {
				if got := jsonText(t, w.body["buttons"]); got != `{"source":"organization"}` {
					t.Errorf("buttons %s", got)
				}
			}
			id := stringAt(t, state, path.Root("id")).ValueString()
			if !strings.HasPrefix(id, "DS") || stringAt(t, state, path.Root("etag")).ValueString() != `"1"` {
				t.Fatalf("state %v", state.Raw)
			}

			refreshed, diags := h.read(state)
			mustOK(t, diags)
			if !refreshed.Raw.Equal(state.Raw) {
				t.Fatalf("refreshed %v, created %v", refreshed.Raw, state.Raw)
			}

			// An entry without events applies to all of them; the owning Team and the limiter are sent.
			update := withConfig(tc.config, map[string]any{"name": "renamed", "owning_team_id": "TM000000000001",
				"limiter":         map[string]any{"limit": 2, "per_seconds": 3},
				"mention_entries": []any{map[string]any{"target": map[string]any{"kind": "team", "team_id": "TM1"}}}})
			if tc.typ != "webhook" {
				update["buttons"] = map[string]any{"source": "own", "items": []any{
					map[string]any{"button": "acknowledge"}, map[string]any{"button": "snooze", "snooze_seconds": 3600},
					map[string]any{"button": "snooze_preset", "preset": "tomorrow"}}}
			}
			state, diags = h.update(state, update)
			mustOK(t, diags)
			w = f.lastWrite(http.MethodPut)
			if w.ifMatch != `"1"` || w.body["name"] != "renamed" || w.body["managed_by"] != "terraform" ||
				w.body["owning_team_id"] != "TM000000000001" || jsonText(t, w.body["limiter"]) !=
				`{"limit":2,"per_seconds":3}` {
				t.Fatalf("update %+v", w)
			}
			events := attribute[types.Set](t, state, path.Root("mention_entries").AtListIndex(0).AtName("events"))
			if len(events.Elements()) != 7 {
				t.Errorf("events %s", events)
			}
			if tc.typ != "webhook" {
				items := attribute[types.List](t, state, path.Root("buttons").AtName("items"))
				if got := jsonText(t, w.body["buttons"]); len(items.Elements()) != 3 || got != `{"items":[`+
					`{"button":"acknowledge"},{"button":"snooze","snooze_seconds":3600},`+
					`{"button":"snooze_preset","preset":"tomorrow"}],"source":"own"}` {
					t.Errorf("buttons %s, items %s", got, items)
				}
			}

			// The defaults undo the changes: no entries, no owning Team, the type's limiter.
			state, diags = h.update(state, withConfig(tc.config, map[string]any{"mention_entries": []any{},
				"limiter": nil}))
			mustOK(t, diags)
			if w = f.lastWrite(http.MethodPut); jsonText(t, w.body["mention_entries"]) != "[]" ||
				w.body["owning_team_id"] != nil || jsonText(t, w.body["limiter"]) != tc.limiter {
				t.Fatalf("update %+v", w)
			}
			if got := stringAt(t, state, path.Root("owning_team_id")); !got.IsNull() {
				t.Errorf("owning_team_id %s", got)
			}

			mustOK(t, h.delete(state))
			if w := f.lastWrite(http.MethodDelete); w.ifMatch != stringAt(t, state, path.Root("etag")).ValueString() {
				t.Errorf("delete sent If-Match %s", w.ifMatch)
			}
			gone, diags := h.read(state)
			mustOK(t, diags)
			if !gone.Raw.IsNull() {
				t.Fatal("a deleted Destination stayed in the state")
			}
			mustOK(t, h.delete(state))
		})
	}
}

func TestDestinationResources_buttons(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_slack_destination", f)
	cfg := withConfig(destinationCases[3].config, map[string]any{"buttons": map[string]any{
		"source": "organization", "items": []any{map[string]any{"button": "resolve"}}}})
	state, diags := h.create(cfg)
	mustOK(t, diags)
	// Muster ignores the items of organization and reads the set without them: the configured ones stay.
	if items := attribute[types.List](t, state, path.Root("buttons").AtName("items")); len(items.Elements()) != 1 {
		t.Fatalf("items %s", items)
	}
	// A set made own elsewhere shows in the state.
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) {
		o["buttons"] = map[string]any{"source": "own", "items": []any{map[string]any{"button": "acknowledge"}}}
	})
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("buttons").AtName("source")); got.ValueString() != "own" {
		t.Fatalf("source %s", got)
	}
	// Back to organization in Muster: the items leave the state.
	f.change(id, func(o map[string]any) { o["buttons"] = map[string]any{"source": "organization"} })
	state, diags = h.read(state)
	mustOK(t, diags)
	if items := attribute[types.List](t, state, path.Root("buttons").AtName("items")); !items.IsNull() {
		t.Fatalf("items %s", items)
	}
}

func TestDestinationResources_otherType(t *testing.T) {
	f := newFakeConfig(t)
	hook, diags := fakeHarness(t, "muster_webhook_destination", f).create(destinationCases[4].config)
	mustOK(t, diags)
	id := stringAt(t, hook, path.Root("id")).ValueString()
	h := fakeHarness(t, "muster_mattermost_destination", f)
	_, diags = h.importAndRead(id)
	hasError(t, diags, fmt.Sprintf(`Destination %s is not a Mattermost Destination`, id))
	hasError(t, diags, `the type "webhook"`)
	hasError(t, diags, "muster_webhook_destination")

	mm, diags := h.create(destinationCases[0].config)
	mustOK(t, diags)
	_, diags = fakeHarness(t, "muster_webhook_destination", f).importAndRead(
		stringAt(t, mm, path.Root("id")).ValueString())
	hasError(t, diags, "is not an outgoing webhook Destination")
}

func TestDestinationResources_errors(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_mattermost_destination", f)
	cfg := withConfig(destinationCases[0].config, map[string]any{"mention_entries": []any{
		map[string]any{"target": map[string]any{"kind": "everyone", "everyone": "everyone"}}}})

	// A target the messenger cannot mention is reported at the entry's target.
	f.failNext(http.MethodPost, "/destinations", http.StatusUnprocessableEntity, "validation_failed",
		"/mention_entries/0/target")
	_, diags := h.create(cfg)
	errorAt(t, diags, path.Root("mention_entries").AtListIndex(0).AtName("target"), "invalid_format")

	state, diags := h.create(destinationCases[0].config)
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()

	// A write with the stale ETag of the state is the error of C-33.FR-8.
	f.change(id, func(o map[string]any) { o["name"] = "changed by hand" })
	_, diags = h.update(state, cfg)
	hasError(t, diags, `Mattermost Destination "mm" changed in Muster since Terraform last read it`)

	f.failNext(http.MethodGet, "/destinations/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Mattermost Destination "mm"`)
	f.failNext(http.MethodDelete, "/destinations/", http.StatusForbidden, "forbidden", "")
	hasError(t, h.delete(state), `Cannot delete Mattermost Destination "mm"`)
	f.failNext(http.MethodPost, "/destinations", http.StatusConflict, "conflict", "")
	_, diags = h.create(destinationCases[0].config)
	hasError(t, diags, `Cannot create Mattermost Destination "mm"`)

	// An import by an id that names nothing passes to the read, which finds nothing.
	imported, diags := h.importAndRead("DS0000000000NO")
	mustOK(t, diags)
	if !imported.Raw.IsNull() {
		t.Fatalf("imported %v", imported.Raw)
	}
}

func TestDestinationResources_import(t *testing.T) {
	for _, tc := range destinationCases {
		f := newFakeConfig(t)
		h := fakeHarness(t, tc.resource, f)
		cfg := withConfig(tc.config, map[string]any{"owning_team_id": "TM000000000001", "mention_entries": []any{
			map[string]any{"target": map[string]any{"kind": "user", "user_id": "SR000000000001"}}}})
		created, diags := h.create(cfg)
		mustOK(t, diags)
		imported, diags := h.importAndRead(stringAt(t, created, path.Root("id")).ValueString())
		mustOK(t, diags)
		if tc.typ == "webhook" {
			// Only the Signing secret, which Muster shows once, differs.
			if got := stringAt(t, imported, path.Root("signing_secret")); !got.IsNull() {
				t.Errorf("signing_secret %s after the import", got)
			}
			var signing types.String
			created.SetAttribute(t.Context(), path.Root("signing_secret"), signing)
		}
		if !imported.Raw.Equal(created.Raw) {
			t.Errorf("%s: imported %v, created %v", tc.typ, imported.Raw, created.Raw)
		}
	}
}

// The acceptance tests, against muster dev and its fake servers.

func readDestination(t *testing.T, c *client.Client, id string) (map[string]any, string) {
	t.Helper()
	resp, err := c.GetDestinationWithResponse(cleanupContext(), id)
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

// changeDestination changes a Destination behind Terraform's back: change edits the request body that writes the
// read back, which keeps its Secrets and its mark.
func changeDestination(t *testing.T, c *client.Client, id string, change func(in map[string]any)) {
	t.Helper()
	read, etag := readDestination(t, c, id)
	in := map[string]any{}
	for _, k := range []string{"type", "name", "limiter", "owning_team_id", "managed_by", "connection_id", "team_id",
		"channel_id", "buttons", "mode", "events", "template"} {
		if v, ok := read[k]; ok {
			in[k] = v
		}
	}
	entries := []any{}
	for _, e := range read["mention_entries"].([]any) {
		entry := e.(map[string]any)
		target := map[string]any{}
		for k, v := range entry["target"].(map[string]any) {
			if k != "user" && k != "team" {
				target[k] = v
			}
		}
		entries = append(entries, map[string]any{"target": target, "events": entry["events"]})
	}
	in["mention_entries"] = entries
	if p, ok := read["proxy"].(map[string]any); ok {
		proxy := map[string]any{}
		for k, v := range p {
			if k != "password_status" && v != nil {
				proxy[k] = v
			}
		}
		in["proxy"] = proxy
	}
	change(in)
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var body gen.DestinationInput
	if err := body.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	resp, err := c.UpdateDestinationWithResponse(cleanupContext(), id, &gen.UpdateDestinationParams{IfMatch: etag},
		body)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

func checkDestination(t *testing.T, c *client.Client, id *string, check func(d map[string]any) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		d, _ := readDestination(t, c, *id)
		return check(d)
	}
}

// destinationGone is the CheckDestroy of the tests that keep the Destination's id in id: Muster answers 404 for a
// deleted Destination.
func destinationGone(_ *testing.T, c *client.Client, id *string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if *id == "" {
			return nil
		}
		resp, err := c.GetDestinationWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Destination %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return nil
	}
}

// mentionsText is the Mention entries of a read, such as "everyone:channel[ack_timeout] user:SR…[storm_started]",
// with the events of an entry that has all of them as "all".
func mentionsText(d map[string]any) string {
	var out []string
	for _, e := range d["mention_entries"].([]any) {
		entry := e.(map[string]any)
		target := entry["target"].(map[string]any)
		text := fmt.Sprint(target["kind"])
		for _, k := range []string{"everyone", "user_id", "group", "group_id", "team_id"} {
			if v, ok := target[k].(string); ok {
				text += ":" + v
			}
		}
		var events []string
		for _, ev := range entry["events"].([]any) {
			events = append(events, ev.(string))
		}
		if len(events) == len(allMentionEvents) {
			events = []string{"all"}
		}
		out = append(out, text+"["+strings.Join(events, ",")+"]")
	}
	return strings.Join(out, " ")
}

func buttonsText(d map[string]any) string {
	b, _ := d["buttons"].(map[string]any)
	out := fmt.Sprint(b["source"])
	items, _ := b["items"].([]any)
	for _, it := range items {
		out += " " + fmt.Sprint(it.(map[string]any)["button"])
	}
	return out
}

func owningTeam(d map[string]any) string {
	id, _ := d["owning_team_id"].(string)
	return id
}

// createTeam creates a Team through the API, deleted when the test ends, for owning_team_id; the Team resources
// come later.
func createTeam(t *testing.T, c *client.Client) string {
	t.Helper()
	slug := "tf-acc-" + randomString(8)
	resp, err := c.CreateTeamWithResponse(t.Context(), gen.TeamInput{Name: slug, Slug: slug})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(resp.Body, &created); err != nil || created.ID == "" {
		t.Fatalf("the created Team has no id: %v", err)
	}
	t.Cleanup(func() {
		_, _ = c.DeleteTeamWithResponse(cleanupContext(), created.ID, &gen.DeleteTeamParams{})
	})
	return created.ID
}

// demoConnection is the data source muster_connection "this" of the demo Connection name of muster dev.
func demoConnection(name string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
data "muster_connection" "this" {
  name = %q
}
`, name)
}

// destinationConfig is the resource muster_<typ>_destination "this" on the Connection of demoConnection.
func destinationConfig(typ, demo, name, body string) string {
	return demoConnection(demo) + fmt.Sprintf(`
resource "muster_%s_destination" "this" {
  name          = %q
  connection_id = data.muster_connection.this.id
%s
}
`, typ, name, body)
}

// messengerCase is the Destination of a messenger on a demo Connection of muster dev and a chat of its fake server.
type messengerCase struct {
	typ, title, demo, channel string
	// limiter is the type's default limiter, as limiterText writes it.
	limiter string
	// everyone is whether the messenger mentions everyone in the chat; otherwise the entries name two Users, and
	// everyone is refused at the entry's target.
	everyone bool
}

func (mc messengerCase) resource() string {
	return "muster_" + mc.typ + "_destination.this"
}

func (mc messengerCase) config(name, body string) string {
	return destinationConfig(mc.typ, mc.demo, name, fmt.Sprintf("  channel_id = %q\n%s", mc.channel, body))
}

// entries are the Mention entries for ack_timeout and storm_started that the messenger can make, with their
// mentionsText.
func (mc messengerCase) entries(first, second string) (string, string) {
	if mc.everyone {
		return mentionEntries(second), "everyone:channel[ack_timeout] user:" + second + "[storm_started]"
	}
	return fmt.Sprintf(`
  mention_entries = [
    { target = { kind = "user", user_id = %q }, events = ["ack_timeout"] },
    { target = { kind = "user", user_id = %q }, events = ["storm_started"] },
  ]
`, first, second), "user:" + first + "[ack_timeout] user:" + second + "[storm_started]"
}

// testMessengerDestination is the basic acceptance test of the Destination of a messenger: it is created with its
// Mention entries, button set and limiter, each write marked managed_by terraform, updated with an owning Team,
// returned to the defaults and restored after a change through the API; each second plan shows no change
// (C-33.FR-5, FR-7, FR-13, FR-19, AC-5).
func testMessengerDestination(t *testing.T, mc messengerCase) {
	c := accTest(t)
	first, second, team := createUser(t, c, "tf-acc"), createUser(t, c, "tf-acc"), createTeam(t, c)
	name := "tf-acc-" + randomString(8)
	entries, text := mc.entries(first, second)
	var id, connection string
	var steps []helperresource.TestStep
	if !mc.everyone {
		steps = append(steps, helperresource.TestStep{
			Config: mc.config(name, `
  mention_entries = [{ target = { kind = "everyone", everyone = "channel" } }]
`),
			ExpectError: regexp.MustCompile(`mention_unsupported`),
		})
	}
	steps = append(steps,
		helperresource.TestStep{
			Config: mc.config(name, entries+`
  buttons = { source = "own", items = [{ button = "acknowledge" }, { button = "snooze_preset", preset = "tomorrow" }] }
  limiter = { limit = 2, per_seconds = 60 }
`),
			Check: helperresource.ComposeTestCheckFunc(
				captureID(mc.resource(), &id), captureID("data.muster_connection.this", &connection),
				checkDestination(t, c, &id, func(d map[string]any) error {
					if d["type"] != mc.typ || d["name"] != name || d["connection_id"] != connection ||
						d["channel_id"] != mc.channel || d["managed_by"] != "terraform" || limiterText(d) != "2/60" ||
						buttonsText(d) != "own acknowledge snooze_preset" || mentionsText(d) != text {
						return fmt.Errorf("Destination %v", d)
					}
					return nil
				}),
				noAttributes(mc.resource(), "mentions", "health", "mention_warnings", "routes", "teams", "type",
					"managed_by", "owning_team", "channel_name", "channel_title", "channel_chat_id",
					"discussion_group_id"),
			),
		},
		helperresource.TestStep{
			Config: mc.config(name+"-b", fmt.Sprintf(`
  owning_team_id  = %q
  mention_entries = [{ target = { kind = "user", user_id = %q } }]
`, team, first)),
			Check: checkDestination(t, c, &id, func(d map[string]any) error {
				if d["name"] != name+"-b" || owningTeam(d) != team || mentionsText(d) != "user:"+first+"[all]" ||
					buttonsText(d) != "organization" || limiterText(d) != mc.limiter || d["managed_by"] != "terraform" {
					return fmt.Errorf("Destination %v", d)
				}
				return nil
			}),
		},
		helperresource.TestStep{
			PreConfig: func() {
				changeDestination(t, c, id, func(in map[string]any) {
					in["name"] = name + "-by-hand"
					in["mention_entries"] = []any{}
					in["owning_team_id"] = nil
				})
			},
			Config: mc.config(name+"-b", fmt.Sprintf(`
  owning_team_id  = %q
  mention_entries = [{ target = { kind = "user", user_id = %q } }]
`, team, first)),
			ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(mc.resource(), plancheck.ResourceActionUpdate),
			}},
			Check: checkDestination(t, c, &id, func(d map[string]any) error {
				if d["name"] != name+"-b" || owningTeam(d) != team || mentionsText(d) != "user:"+first+"[all]" {
					return fmt.Errorf("Destination %v after the apply", d)
				}
				return nil
			}),
		},
	)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps:                    steps,
	})
}

// testMessengerDestinationImport: the Destination of a messenger, imported by its public_id, plans without changes;
// the id of a Destination of another type fails the import, naming its type (C-33.FR-9, AC-7).
func testMessengerDestinationImport(t *testing.T, mc messengerCase) {
	c := accTest(t)
	first, second, team := createUser(t, c, "tf-acc"), createUser(t, c, "tf-acc"), createTeam(t, c)
	hook := createWebhookDestination(t, c)
	entries, _ := mc.entries(first, second)
	var id string
	config := mc.config("tf-acc-"+randomString(8), fmt.Sprintf("  owning_team_id = %q\n", team)+entries+`
  buttons = { source = "own", items = [{ button = "resolve" }] }
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(mc.resource(), &id)},
			{Config: config, ResourceName: mc.resource(), ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: mc.resource(), ImportState: true, ImportStateVerify: true},
			{
				Config: config, ResourceName: mc.resource(), ImportState: true, ImportStateId: hook,
				ExpectError: regexp.MustCompile(fmt.Sprintf(`(?s)is not a %s Destination.*"webhook"`, mc.title)),
			},
		},
	})
}

func TestDestinationResources_notConfigured(t *testing.T) {
	for _, name := range []string{"muster_mattermost_destination", "muster_telegram_destination",
		"muster_bridge_destination", "muster_slack_destination", "muster_webhook_destination",
		"muster_lookup_table", "muster_link_rule"} {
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
		updateResp := &resource.UpdateResponse{State: state}
		r.Update(t.Context(), resource.UpdateRequest{Plan: plan, Config: config, State: state}, updateResp)
		hasError(t, updateResp.Diagnostics, "Provider not configured")
		deleteResp := &resource.DeleteResponse{State: state}
		r.Delete(t.Context(), resource.DeleteRequest{State: state}, deleteResp)
		hasError(t, deleteResp.Diagnostics, "Provider not configured")
		configureResp := &resource.ConfigureResponse{}
		r.(resource.ResourceWithConfigure).Configure(t.Context(), resource.ConfigureRequest{ProviderData: "x"},
			configureResp)
		hasError(t, configureResp.Diagnostics, "Unexpected provider data")
	}
}
