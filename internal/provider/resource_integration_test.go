// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// fakeMuster serves Muster's collections of Integrations with their tokens and of Connections, with ETags,
// If-Match, the bodies of the writes it got and scripted failures.
type fakeMuster struct {
	t       *testing.T
	mu      sync.Mutex
	srv     *httptest.Server
	objects map[string]map[string]any
	version map[string]int
	tokens  map[string][]map[string]any
	writes  []fakeMusterWrite
	fail    []fakeMusterFailure
	next    int
	// pageSize is the page of listConnections; 0 answers every Connection on one page.
	pageSize int
}

type fakeMusterWrite struct {
	method, path, ifMatch string
	body                  map[string]any
}

// fakeMusterFailure answers the next request with method to a path with prefix with status and a problem with code
// and the field error at pointer.
type fakeMusterFailure struct {
	method, prefix string
	status         int
	code, pointer  string
}

// The Connection Secrets that a write sets and a read shows as <name>_status.
var fakeSecrets = []string{"bot_token", "push_secret", "app_token", "slack_signing_secret"}

func newFakeMuster(t *testing.T) *fakeMuster {
	t.Helper()
	f := &fakeMuster{t: t, objects: map[string]map[string]any{}, version: map[string]int{},
		tokens: map[string][]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/integrations", f.createIntegration)
	mux.HandleFunc("/api/v1/integrations/{id}", f.object)
	mux.HandleFunc("GET /api/v1/integrations/{id}/tokens", f.listTokens)
	mux.HandleFunc("POST /api/v1/integrations/{id}/tokens", f.createToken)
	mux.HandleFunc("DELETE /api/v1/integrations/{id}/tokens/{token}", f.revokeToken)
	mux.HandleFunc("GET /api/v1/connections", f.listConnections)
	mux.HandleFunc("POST /api/v1/connections", f.createConnection)
	mux.HandleFunc("/api/v1/connections/{id}", f.object)
	f.srv = httptest.NewServer(f.failing(mux))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeMuster) client() *client.Client {
	f.t.Helper()
	c, err := client.New(client.Config{Endpoint: f.srv.URL, Token: "mstr_sat_test", Version: "test",
		Sleep: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

func (f *fakeMuster) failing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		for i, fail := range f.fail {
			if fail.method == r.Method && strings.HasPrefix(r.URL.Path, "/api/v1"+fail.prefix) {
				f.fail = append(f.fail[:i], f.fail[i+1:]...)
				f.mu.Unlock()
				fakeProblem(w, fail.status, fail.code, fail.pointer)
				return
			}
		}
		f.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func (f *fakeMuster) failNext(method, prefix string, status int, code, pointer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = append(f.fail, fakeMusterFailure{method: method, prefix: prefix, status: status, code: code,
		pointer: pointer})
}

func fakeProblem(w http.ResponseWriter, status int, code, pointer string) {
	p := map[string]any{"type": "https://muster-io.github.io/muster/problems/x", "title": http.StatusText(status),
		"status": status, "code": code}
	if pointer != "" {
		p["errors"] = []map[string]any{{"pointer": pointer, "code": "invalid_format"}}
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func fakeJSON(w http.ResponseWriter, status int, etag string, v any) {
	w.Header().Set("Content-Type", "application/json")
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeMuster) etag(id string) string {
	return `"` + strconv.Itoa(f.version[id]) + `"`
}

// body reads and records the body of a write.
func (f *fakeMuster) body(r *http.Request) map[string]any {
	raw, _ := io.ReadAll(r.Body)
	body := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("%s %s: %v", r.Method, r.URL.Path, err)
		}
	}
	var recorded map[string]any
	_ = json.Unmarshal(raw, &recorded)
	f.writes = append(f.writes, fakeMusterWrite{method: r.Method, path: r.URL.Path,
		ifMatch: r.Header.Get("If-Match"), body: recorded})
	return body
}

func (f *fakeMuster) newID(prefix string) string {
	f.next++
	return fmt.Sprintf("%s%012d", prefix, f.next)
}

func (f *fakeMuster) createIntegration(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.body(r)
	id := f.newID("NT")
	o := map[string]any{"id": id, "builtin": false, "snapshot_count": 0, "warnings": []any{},
		"open_alert_group_count": 0, "created_at": "2026-11-29T10:00:00Z",
		"ingest_url": "http://ingest.example.org/api/v1/ingest", "last_snapshot_at": nil}
	applyIntegrationWrite(o, body)
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	fakeJSON(w, http.StatusCreated, f.etag(id), o)
}

func applyIntegrationWrite(o, body map[string]any) {
	for k, v := range body {
		if k != "heartbeat" {
			o[k] = v
		}
	}
	in, _ := body["heartbeat"].(map[string]any)
	timeout := in["timeout_seconds"]
	if timeout == nil {
		timeout = 300
	}
	o["heartbeat"] = map[string]any{"enabled": in["enabled"], "timeout_seconds": timeout, "state": "waiting"}
}

func (f *fakeMuster) createConnection(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.body(r)
	id := f.newID("CN")
	o := map[string]any{"id": id, "destination_count": 0, "created_at": "2026-11-29T10:00:00Z",
		"proxy": map[string]any{"enabled": false, "username": nil, "password_status": secretStatus(false)}}
	for _, s := range fakeSecrets {
		o[s+"_status"] = secretStatus(false)
	}
	if body["type"] == "bridge" {
		o["roles"] = []any{"messenger"}
	}
	applyConnectionWrite(o, body)
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	fakeJSON(w, http.StatusCreated, f.etag(id), o)
}

func applyConnectionWrite(o, body map[string]any) {
	for k, v := range body {
		switch k {
		case "bot_token", "push_secret", "app_token", "slack_signing_secret":
			o[k+"_status"] = secretStatus(v != nil)
		case "proxy":
			applyProxyWrite(o, v)
		case "type":
			if _, ok := o["type"]; !ok {
				o[k] = v
			}
		default:
			o[k] = v
		}
	}
	if body["type"] == "bridge" && body["event_delivery"] != "push" {
		o["push_secret_status"] = secretStatus(false)
	}
}

// object serves the reads, updates and deletes of an Integration or a Connection.
func (f *fakeMuster) object(w http.ResponseWriter, r *http.Request) {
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
		if ifMatch != f.etag(id) {
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		}
		if strings.HasPrefix(id, "NT") {
			applyIntegrationWrite(o, body)
		} else {
			applyConnectionWrite(o, body)
		}
		f.version[id]++
		o["etag"] = f.etag(id)
		fakeJSON(w, http.StatusOK, f.etag(id), o)
	case http.MethodDelete:
		f.body(r)
		if ifMatch != "" && ifMatch != f.etag(id) {
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		}
		delete(f.objects, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		fakeProblem(w, http.StatusMethodNotAllowed, "method", "")
	}
}

func (f *fakeMuster) listTokens(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	if _, ok := f.objects[id]; !ok {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	fakeJSON(w, http.StatusOK, "", map[string]any{"items": append([]map[string]any{}, f.tokens[id]...)})
}

func (f *fakeMuster) createToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	body := f.body(r)
	if _, ok := f.objects[id]; !ok {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	token := map[string]any{"id": f.newID("NK"), "created_at": "2026-11-29T10:00:00.5Z", "last_used_at": nil}
	if name, _ := body["name"].(string); name != "" {
		token["name"] = name
	}
	f.tokens[id] = append(f.tokens[id], token)
	value := "mstr_int_" + token["id"].(string)
	// The create answers the nanoseconds of Muster's clock, the list the microseconds it stores.
	answered := map[string]any{}
	for k, v := range token {
		answered[k] = v
	}
	answered["created_at"] = "2026-11-29T10:00:00.500000789Z"
	created := map[string]any{"token": answered, "value": value, "alertmanager_snippet": "receiver: " + value}
	if hb, _ := f.objects[id]["heartbeat"].(map[string]any); hb["enabled"] == true {
		created["heartbeat_snippet"] = "heartbeat: " + value
	}
	fakeJSON(w, http.StatusCreated, "", created)
}

func (f *fakeMuster) revokeToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, tokenID := r.PathValue("id"), r.PathValue("token")
	f.body(r)
	for i, token := range f.tokens[id] {
		if token["id"] == tokenID {
			f.tokens[id] = append(f.tokens[id][:i], f.tokens[id][i+1:]...)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	fakeProblem(w, http.StatusNotFound, "not_found", "")
}

func (f *fakeMuster) listConnections(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var items []map[string]any
	for i := 1; i <= f.next; i++ {
		if o, ok := f.objects[fmt.Sprintf("CN%012d", i)]; ok {
			items = append(items, o)
		}
	}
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

// put stores an object as Muster would have it, such as the built-in Integration.
func (f *fakeMuster) put(id string, o map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o["id"] = id
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
}

// change changes an object behind Terraform's back.
func (f *fakeMuster) change(id string, change func(o map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.objects[id])
	f.version[id]++
	f.objects[id]["etag"] = f.etag(id)
}

func (f *fakeMuster) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, id)
}

func (f *fakeMuster) lastWrite(method string) fakeMusterWrite {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.writes) - 1; i >= 0; i-- {
		if f.writes[i].method == method {
			return f.writes[i]
		}
	}
	f.t.Fatalf("no %s", method)
	return fakeMusterWrite{}
}

func (f *fakeMuster) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

// fakeHarness is the harness of a resource against f.
func fakeHarness(t *testing.T, typeName string, f *fakeMuster) *harness {
	t.Helper()
	h := newHarness(t, typeName, "/unused", map[string]any{})
	resp := &resource.ConfigureResponse{}
	h.r.(resource.ResourceWithConfigure).Configure(h.ctx, resource.ConfigureRequest{ProviderData: f.client()}, resp)
	mustOK(t, resp.Diagnostics)
	return h
}

func TestIntegrationResource_schema(t *testing.T) {
	h := fakeHarness(t, "muster_integration", newFakeMuster(t))
	for _, name := range []string{"description", "connection_mode", "static_labels", "duplicate_window_seconds",
		"heartbeat"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsOptional() || !a.IsComputed() {
			t.Errorf("%s is not optional with a default", name)
		}
	}
	for _, name := range []string{"id", "ingest_url", "etag"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsComputed() || a.IsOptional() {
			t.Errorf("%s is not computed", name)
		}
	}
	for _, name := range []string{"warnings", "snapshot_count", "open_alert_group_count", "last_snapshot_at",
		"builtin", "managed_by", "created_at"} {
		if _, ok := h.sch.Attributes[name]; ok {
			t.Errorf("%s is an attribute", name)
		}
	}
}

func TestIntegrationResource_lifecycle(t *testing.T) {
	f := newFakeMuster(t)
	h := fakeHarness(t, "muster_integration", f)

	// A plan that does not know the defaults yet still sends Muster's.
	state, diags := h.create(map[string]any{"name": "am"})
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPost)
	for keys, want := range map[string]any{"name": "am", "managed_by": "terraform", "description": "",
		"connection_mode": "webhook_only", "static_labels": map[string]any{}, "duplicate_window_seconds": 45.0,
		"heartbeat": map[string]any{"enabled": false, "timeout_seconds": 300.0}} {
		if got := w.body[keys]; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("create body %s: %v, want %v", keys, got, want)
		}
	}
	id := stringAt(t, state, path.Root("id")).ValueString()
	if !strings.HasPrefix(id, "NT") || stringAt(t, state, path.Root("etag")).ValueString() != `"1"` ||
		stringAt(t, state, path.Root("ingest_url")).ValueString() != "http://ingest.example.org/api/v1/ingest" {
		t.Fatalf("state %v", state.Raw)
	}

	cfg := map[string]any{"name": "am-prod", "description": "prod", "connection_mode": "webhook_only",
		"static_labels": stringMap(map[string]string{"env": "prod"}), "duplicate_window_seconds": 60,
		"heartbeat": map[string]any{"enabled": true, "timeout_seconds": 600}}
	state, diags = h.update(state, cfg)
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	if w.ifMatch != `"1"` || w.body["managed_by"] != "terraform" || fmt.Sprint(w.body["static_labels"]) !=
		"map[env:prod]" || fmt.Sprint(w.body["heartbeat"]) != "map[enabled:true timeout_seconds:600]" {
		t.Fatalf("update %+v", w)
	}
	if got := attribute[types.Map](t, state, path.Root("static_labels")); got.String() != `{"env":"prod"}` {
		t.Errorf("static_labels %s", got)
	}
	if got := attribute[types.Int64](t, state, path.Root("heartbeat").AtName("timeout_seconds")); got.ValueInt64() != 600 {
		t.Errorf("heartbeat %s", got)
	}

	// A Static label added in Muster shows in the state, a refresh keeps the rest.
	f.change(id, func(o map[string]any) { o["static_labels"] = map[string]any{"env": "prod", "x": "y"} })
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := attribute[types.Map](t, state, path.Root("static_labels")); len(got.Elements()) != 2 {
		t.Errorf("static_labels %s after the refresh", got)
	}

	// A write with the stale ETag of the state is the error of C-33.FR-8, named as Terraform last read it.
	f.change(id, func(o map[string]any) { o["description"] = "changed by hand" })
	stale := state
	_, diags = h.update(stale, cfg)
	hasError(t, diags, `Integration "am-prod" changed in Muster since Terraform last read it`)

	state, diags = h.read(state)
	mustOK(t, diags)
	mustOK(t, h.delete(state))
	if w := f.lastWrite(http.MethodDelete); w.ifMatch != stringAt(t, state, path.Root("etag")).ValueString() {
		t.Errorf("delete sent If-Match %s", w.ifMatch)
	}

	// Gone in Muster: a refresh removes it from the state, and a delete has nothing to do.
	state, diags = h.read(state)
	mustOK(t, diags)
	if !state.Raw.IsNull() {
		t.Fatalf("a deleted Integration stayed in the state: %v", state.Raw)
	}
	mustOK(t, h.delete(h.state(map[string]any{"id": id, "etag": `"9"`, "name": "am-prod"})))
}

// stringMap is a map of strings for a configuration of the harness, which tfValue cannot build.
func stringMap(m map[string]string) tftypes.Value {
	values := map[string]tftypes.Value{}
	for k, v := range m {
		values[k] = tftypes.NewValue(tftypes.String, v)
	}
	return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, values)
}

// state is a state of the harness's resource with the attributes of v.
func (h *harness) state(v map[string]any) tfsdk.State {
	h.t.Helper()
	return tfsdk.State{Schema: h.sch, Raw: tfValue(h.t, h.typ, v)}
}

func TestIntegrationResource_errors(t *testing.T) {
	f := newFakeMuster(t)
	h := fakeHarness(t, "muster_integration", f)

	f.failNext(http.MethodPost, "/integrations", http.StatusUnprocessableEntity, "validation_failed",
		"/duplicate_window_seconds")
	_, diags := h.create(map[string]any{"name": "am", "duplicate_window_seconds": 0})
	errorAt(t, diags, path.Root("duplicate_window_seconds"), "invalid_format")

	state, diags := h.create(map[string]any{"name": "am"})
	mustOK(t, diags)
	f.failNext(http.MethodGet, "/integrations/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Integration "am"`)
	f.failNext(http.MethodDelete, "/integrations/", http.StatusConflict, "builtin_immutable", "")
	hasError(t, h.delete(state), "(builtin_immutable)")
}

func TestIntegrationResource_import(t *testing.T) {
	f := newFakeMuster(t)
	h := fakeHarness(t, "muster_integration", f)
	f.put("NT0000000BUILT", map[string]any{"name": "Muster", "builtin": true, "description": "",
		"connection_mode": "webhook_only", "static_labels": map[string]any{}, "duplicate_window_seconds": 45,
		"heartbeat":      map[string]any{"enabled": false, "timeout_seconds": 300, "state": "not_configured"},
		"snapshot_count": 0, "warnings": []any{}, "open_alert_group_count": 0, "created_at": "2026-11-29T10:00:00Z"})
	_, diags := h.importAndRead("NT0000000BUILT")
	hasError(t, diags, `the built-in Integration "Muster" of Muster's Internal alerts`)

	created, diags := h.create(map[string]any{"name": "am", "static_labels": stringMap(map[string]string{"a": "b"})})
	mustOK(t, diags)
	id := stringAt(t, created, path.Root("id")).ValueString()
	imported, diags := h.importAndRead(id)
	mustOK(t, diags)
	if !imported.Raw.Equal(created.Raw) {
		t.Fatalf("imported %v, created %v", imported.Raw, created.Raw)
	}

	// An id that names nothing passes to the read, which finds nothing.
	imported, diags = h.importAndRead("NT00000000NONE")
	mustOK(t, diags)
	if !imported.Raw.IsNull() {
		t.Fatalf("imported %v", imported.Raw)
	}
	f.failNext(http.MethodGet, "/integrations/", http.StatusForbidden, "forbidden", "")
	_, diags = h.importAndRead(id)
	hasError(t, diags, "Muster answered 403")
}

// The acceptance tests, against muster dev.

const integrationResource = "muster_integration.this"

func readIntegration(t *testing.T, c *client.Client, id string) (*gen.Integration, string) {
	t.Helper()
	resp, err := c.GetIntegrationWithResponse(cleanupContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	return resp.JSON200, client.ETag(resp.HTTPResponse)
}

// changeIntegration changes an Integration behind Terraform's back, keeping its mark.
func changeIntegration(t *testing.T, c *client.Client, id string, change func(in *gen.IntegrationInput)) {
	t.Helper()
	in, etag := readIntegration(t, c, id)
	body := roundTrip[gen.IntegrationInput](t, in)
	body.ManagedBy = nil
	change(&body)
	resp, err := c.UpdateIntegrationWithResponse(cleanupContext(), id, &gen.UpdateIntegrationParams{IfMatch: etag},
		body)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

func deleteIntegration(t *testing.T, c *client.Client, id string) {
	t.Helper()
	resp, err := c.DeleteIntegrationWithResponse(cleanupContext(), id, &gen.DeleteIntegrationParams{})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

func checkIntegration(t *testing.T, c *client.Client, id *string, check func(in *gen.Integration) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		in, _ := readIntegration(t, c, *id)
		return check(in)
	}
}

// integrationGone is the CheckDestroy of the tests that keep the Integration's id in id.
func integrationGone(_ *testing.T, c *client.Client, id *string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if *id == "" {
			return nil
		}
		resp, err := c.GetIntegrationWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Integration %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return nil
	}
}

// captureID keeps the id of the resource name in id.
func captureID(name string, id *string) helperresource.TestCheckFunc {
	return func(s *terraform.State) error {
		r, ok := s.RootModule().Resources[name]
		if !ok {
			return fmt.Errorf("no %s in the state", name)
		}
		*id = r.Primary.Attributes["id"]
		return nil
	}
}

func integrationConfig(name, body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_integration" "this" {
  name = %q
%s
}
`, name, body)
}

// spaced is text as a regular expression that matches it across the line breaks of Terraform's output.
func spaced(text string) *regexp.Regexp {
	words := strings.Fields(text)
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	return regexp.MustCompile(strings.Join(words, `\s+`))
}

func labelsText(labels gen.Labels) string {
	raw, _ := json.Marshal(labels)
	return string(raw)
}

func descriptionOf(in *gen.Integration) string {
	if in.Description == nil {
		return ""
	}
	return *in.Description
}

// TestAccIntegration_basic: an Integration is created, updated and returns to the defaults with its name,
// description, Static labels, duplicate window and Heartbeat settings, each write marked managed_by terraform;
// ingest_url is computed (C-33.FR-5, FR-7, FR-13, FR-19).
func TestAccIntegration_basic(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             integrationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: integrationConfig(name, `
  description              = "Alertmanager of prod"
  static_labels            = { env = "prod", region = "eu" }
  duplicate_window_seconds = 60
  heartbeat                = { enabled = true, timeout_seconds = 600 }
`),
				Check: helperresource.ComposeTestCheckFunc(
					captureID(integrationResource, &id),
					helperresource.TestMatchResourceAttr(integrationResource, "ingest_url",
						regexp.MustCompile(`^https?://.+/api/v1/ingest$`)),
					checkIntegration(t, c, &id, func(in *gen.Integration) error {
						if in.Name != name || descriptionOf(in) != "Alertmanager of prod" ||
							labelsText(in.StaticLabels) != `{"env":"prod","region":"eu"}` ||
							in.DuplicateWindowSeconds != 60 || !in.Heartbeat.Enabled ||
							in.Heartbeat.TimeoutSeconds != 600 || markedBy(in.ManagedBy) != "terraform" {
							return fmt.Errorf("Integration %+v", in)
						}
						if in.IngestUrl == nil {
							return fmt.Errorf("no ingest_url")
						}
						return nil
					}),
				),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(integrationResource, tfjsonpath.New("connection_mode"),
						knownvalue.StringExact("webhook_only")),
				},
			},
			{
				Config: integrationConfig(name+"-b", `
  description              = "Alertmanager of prod, renamed"
  static_labels            = { env = "production" }
  duplicate_window_seconds = 30
  heartbeat                = { enabled = false }
`),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(integrationResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkIntegration(t, c, &id, func(in *gen.Integration) error {
					if in.Name != name+"-b" || descriptionOf(in) != "Alertmanager of prod, renamed" ||
						labelsText(in.StaticLabels) != `{"env":"production"}` || in.DuplicateWindowSeconds != 30 ||
						in.Heartbeat.Enabled || in.Heartbeat.TimeoutSeconds != 300 ||
						markedBy(in.ManagedBy) != "terraform" {
						return fmt.Errorf("Integration %+v", in)
					}
					return nil
				}),
			},
			{
				Config: integrationConfig(name, ""),
				Check: checkIntegration(t, c, &id, func(in *gen.Integration) error {
					if in.Name != name || descriptionOf(in) != "" || len(in.StaticLabels) != 0 ||
						in.DuplicateWindowSeconds != 45 || in.Heartbeat.Enabled || in.Heartbeat.TimeoutSeconds != 300 {
						return fmt.Errorf("Integration %+v after the defaults", in)
					}
					return nil
				}),
			},
		},
	})
}

// changeBetweenPlanAndApply is a plan check that changes the object through the API after the plan, before the apply
// of the saved plan.
type changeBetweenPlanAndApply func()

func (c changeBetweenPlanAndApply) CheckPlan(context.Context, plancheck.CheckPlanRequest, *plancheck.CheckPlanResponse) {
	c()
}

// TestAccIntegration_concurrentChange: the saved plan of a rename meets an Integration changed through the API after
// the plan: the apply fails with the error of C-33.FR-8 and changes nothing; a new plan and apply succeed (AC-6).
func TestAccIntegration_concurrentChange(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	renamed := integrationConfig(name+"-renamed", "")
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             integrationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: integrationConfig(name, ""), Check: captureID(integrationResource, &id)},
			{
				Config: renamed,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(integrationResource, plancheck.ResourceActionUpdate),
					changeBetweenPlanAndApply(func() {
						changeIntegration(t, c, id, func(in *gen.IntegrationInput) {
							in.Description = new("changed by hand")
						})
					}),
				}},
				ExpectError: spaced(fmt.Sprintf(`Integration "%s" changed in Muster since Terraform last read it`,
					name)),
			},
			{
				PreConfig: func() {
					in, _ := readIntegration(t, c, id)
					if in.Name != name || descriptionOf(in) != "changed by hand" {
						t.Fatalf("the failed apply changed the Integration: %+v", in)
					}
				},
				Config: renamed,
				Check: checkIntegration(t, c, &id, func(in *gen.Integration) error {
					if in.Name != name+"-renamed" || descriptionOf(in) != "" {
						return fmt.Errorf("Integration %s %q after the new plan", in.Name, descriptionOf(in))
					}
					return nil
				}),
			},
		},
	})
}

// TestAccIntegration_drift: a Static label added and the Heartbeat enabled through the API show in the next plan and
// the apply undoes them; warnings and the counts are not attributes (C-33.FR-7, AC-5). An Integration deleted through
// the API is created again by the next apply (C-33.FR-17).
func TestAccIntegration_drift(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id, first string
	config := integrationConfig(name, `  static_labels = { team = "payments" }`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             integrationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config,
				Check: helperresource.ComposeTestCheckFunc(captureID(integrationResource, &id),
					noAttributes(integrationResource, "warnings", "snapshot_count", "open_alert_group_count",
						"last_snapshot_at", "builtin", "managed_by")),
			},
			{
				PreConfig: func() {
					changeIntegration(t, c, id, func(in *gen.IntegrationInput) {
						in.StaticLabels["added"] = "by-hand"
						in.Heartbeat.Enabled = true
					})
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(integrationResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue(integrationResource, tfjsonpath.New("static_labels"),
						knownvalue.MapExact(map[string]knownvalue.Check{"team": knownvalue.StringExact("payments")})),
					plancheck.ExpectKnownValue(integrationResource, tfjsonpath.New("heartbeat").AtMapKey("enabled"),
						knownvalue.Bool(false)),
				}},
				Check: checkIntegration(t, c, &id, func(in *gen.Integration) error {
					if labelsText(in.StaticLabels) != `{"team":"payments"}` || in.Heartbeat.Enabled {
						return fmt.Errorf("labels %s, heartbeat %v after the apply", labelsText(in.StaticLabels),
							in.Heartbeat.Enabled)
					}
					return nil
				}),
			},
			{
				PreConfig: func() {
					first = id
					deleteIntegration(t, c, id)
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(integrationResource, plancheck.ResourceActionCreate),
				}},
				Check: helperresource.ComposeTestCheckFunc(captureID(integrationResource, &id),
					func(*terraform.State) error {
						if id == first {
							return fmt.Errorf("the Integration %s was not created again", id)
						}
						return nil
					}),
			},
		},
	})
}

// builtinIntegration is the id of the built-in Integration "Muster".
func builtinIntegration(t *testing.T, c *client.Client) string {
	t.Helper()
	resp, err := c.ListIntegrationsWithResponse(t.Context(), &gen.ListIntegrationsParams{})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	for _, in := range resp.JSON200.Items {
		if in.Builtin {
			return in.Id
		}
	}
	t.Fatal("no built-in Integration")
	return ""
}

// TestAccIntegration_import: an Integration imported by its public_id plans no change, with terraform import and with
// an import block; the built-in Integration is refused (C-33.FR-9, FR-14, AC-7).
func TestAccIntegration_import(t *testing.T) {
	c := accTest(t)
	builtin := builtinIntegration(t, c)
	var id string
	config := integrationConfig("tf-acc-"+randomString(8), `
  description   = "imported"
  static_labels = { env = "prod" }
  heartbeat     = { enabled = true }
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             integrationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(integrationResource, &id)},
			{Config: config, ResourceName: integrationResource, ImportState: true, ImportStateVerify: true},
			{Config: config, ResourceName: integrationResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID},
			{
				Config: config, ResourceName: integrationResource, ImportState: true, ImportStateId: builtin,
				ExpectError: spaced("The built-in Integration cannot be managed"),
			},
		},
	})
}
