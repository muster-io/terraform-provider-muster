// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/oapi-codegen/nullable"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
	"github.com/muster-io/terraform-provider-muster/internal/provider"
)

// unknownString is an unknown string, as the framework plans a computed attribute.
var unknownString = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)

// tfValue is the value of typ described by v: nil is null, a map an object whose missing attributes are null, a slice
// a list or a set, a tftypes.Value itself.
func tfValue(t *testing.T, typ tftypes.Type, v any) tftypes.Value {
	t.Helper()
	switch given := v.(type) {
	case nil:
		return tftypes.NewValue(typ, nil)
	case tftypes.Value:
		return given
	}
	if set, ok := typ.(tftypes.Set); ok {
		items, _ := v.([]any)
		values := make([]tftypes.Value, 0, len(items))
		for _, item := range items {
			values = append(values, tfValue(t, set.ElementType, item))
		}
		return tftypes.NewValue(typ, values)
	}
	switch typ := typ.(type) {
	case tftypes.Object:
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%T is not an object", v)
		}
		for name := range m {
			if _, ok := typ.AttributeTypes[name]; !ok {
				t.Fatalf("no attribute %q", name)
			}
		}
		values := map[string]tftypes.Value{}
		for name, at := range typ.AttributeTypes {
			values[name] = tfValue(t, at, m[name])
		}
		return tftypes.NewValue(typ, values)
	case tftypes.List:
		items, ok := v.([]any)
		if !ok {
			t.Fatalf("%T is not a list", v)
		}
		values := make([]tftypes.Value, 0, len(items))
		for _, item := range items {
			values = append(values, tfValue(t, typ.ElementType, item))
		}
		return tftypes.NewValue(typ, values)
	}
	switch v := v.(type) {
	case int:
		return tftypes.NewValue(typ, big.NewFloat(float64(v)))
	default:
		return tftypes.NewValue(typ, v)
	}
}

// planOf is the plan of cfg as the framework makes it: an attribute that cfg leaves out is the prior value when it is
// computed and prior has it, unknown when it is computed otherwise, and null when it is not; etag is unknown, and a
// write-only attribute null.
func planOf(t *testing.T, attrs map[string]schema.Attribute, typ tftypes.Object, cfg map[string]any,
	prior map[string]tftypes.Value) tftypes.Value {
	t.Helper()
	values := map[string]tftypes.Value{}
	for name, a := range attrs {
		at := typ.AttributeTypes[name]
		v, ok := cfg[name]
		switch {
		case a.IsWriteOnly():
			values[name] = tftypes.NewValue(at, nil)
		case a.IsComputed() && !a.IsOptional():
			values[name] = tftypes.NewValue(at, tftypes.UnknownValue)
		case !ok && a.IsComputed() && prior != nil:
			values[name] = prior[name]
		case !ok && a.IsComputed():
			values[name] = tftypes.NewValue(at, tftypes.UnknownValue)
		case !ok:
			values[name] = tftypes.NewValue(at, nil)
		default:
			nested, isNested := a.(schema.SingleNestedAttribute)
			if m, isMap := v.(map[string]any); isNested && isMap {
				values[name] = planOf(t, nested.Attributes, at.(tftypes.Object), m, nil)
				continue
			}
			values[name] = tfValue(t, at, v)
		}
	}
	return tftypes.NewValue(typ, values)
}

// fakeObject is a Muster that serves one object that exists once at path, with its ETag, If-Match and the bodies of
// the writes it got. A write replaces the fields it names; a Secret, which a read never shows, sets its status.
type fakeObject struct {
	t       *testing.T
	path    string
	mu      sync.Mutex
	object  map[string]any
	version int
	writes  []fakeWrite
	fail    []fakeFailure
	srv     *httptest.Server
}

type fakeWrite struct {
	ifMatch string
	body    map[string]any
}

// fakeFailure answers the next request with method with status and a problem with the field error at pointer.
type fakeFailure struct {
	method  string
	status  int
	pointer string
}

func newFakeObject(t *testing.T, objectPath string, object map[string]any) *fakeObject {
	t.Helper()
	f := &fakeObject{t: t, path: "/api/v1" + objectPath, object: object, version: 1}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeObject) etag() string {
	return `"` + strconv.Itoa(f.version) + `"`
}

func (f *fakeObject) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != f.path {
		f.problem(w, http.StatusNotFound, "")
		return
	}
	for i, fail := range f.fail {
		if fail.method == r.Method {
			f.fail = append(f.fail[:i], f.fail[i+1:]...)
			f.problem(w, fail.status, fail.pointer)
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		if r.Header.Get("If-Match") != f.etag() {
			f.problem(w, http.StatusPreconditionFailed, "")
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			f.problem(w, http.StatusBadRequest, "")
			return
		}
		f.writes = append(f.writes, fakeWrite{ifMatch: r.Header.Get("If-Match"), body: body})
		var stored map[string]any
		_ = json.Unmarshal(raw, &stored)
		applyWrite(f.object, stored)
		f.version++
	default:
		f.problem(w, http.StatusMethodNotAllowed, "")
		return
	}
	f.object["etag"] = f.etag()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", f.etag())
	_ = json.NewEncoder(w).Encode(f.object)
}

func (f *fakeObject) problem(w http.ResponseWriter, status int, pointer string) {
	p := map[string]any{"type": "https://muster-io.github.io/muster/problems/x", "title": http.StatusText(status),
		"status": status, "code": "fake"}
	if pointer != "" {
		p["errors"] = []map[string]any{{"pointer": pointer, "code": "invalid_format"}}
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

// applyWrite writes body onto object as Muster does for the objects that exist once.
func applyWrite(object, body map[string]any) {
	for k, v := range body {
		switch k {
		case "client_secret":
			object["client_secret_status"] = secretStatus(true)
		case "proxy":
			applyProxyWrite(object, v)
		case "outgoing_heartbeat":
			hb, _ := object["outgoing_heartbeat"].(map[string]any)
			in, _ := v.(map[string]any)
			if url, ok := in["url"]; ok {
				hb["url_status"] = secretStatus(url != nil)
			}
			applyProxyWrite(hb, in["proxy"])
		case "always_blocked", "etag":
		case "working_days":
			object[k] = inWeekOrder(v)
		case "notification_rules":
			object[k] = withOnlyGateway(v)
		default:
			object[k] = v
		}
	}
}

// fakeGateway is the only Notification gateway of the fake, which a call without a gateway_id takes.
const fakeGateway = "CN00000000GATE"

// inWeekOrder is a list of days as Muster stores it: in the order of the week, each day once.
func inWeekOrder(v any) any {
	days, _ := v.([]any)
	out := []any{}
	for _, day := range []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"} {
		if slices.Contains(days, any(day)) {
			out = append(out, day)
		}
	}
	return out
}

// withOnlyGateway is a rule set as Muster stores it: a call without a gateway_id takes the only gateway.
func withOnlyGateway(v any) any {
	rules, _ := v.(map[string]any)
	for _, name := range []string{"normal", "important"} {
		actions, _ := rules[name].([]any)
		for _, a := range actions {
			action, _ := a.(map[string]any)
			if action["kind"] == "call" && action["gateway_id"] == nil {
				action["gateway_id"] = fakeGateway
			}
		}
	}
	return rules
}

func applyProxyWrite(parent map[string]any, v any) {
	proxy, _ := parent["proxy"].(map[string]any)
	in, _ := v.(map[string]any)
	for k, v := range in {
		if k == "password" {
			proxy["password_status"] = secretStatus(v != nil)
			continue
		}
		proxy[k] = v
	}
}

func secretStatus(set bool) map[string]any {
	if set {
		return map[string]any{"set": true, "updated_at": "2026-11-29T10:00:00Z"}
	}
	return map[string]any{"set": false, "updated_at": nil}
}

func (f *fakeObject) set(key string, value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.object[key] = value
	f.version++
}

func (f *fakeObject) lastWrite() fakeWrite {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writes) == 0 {
		f.t.Fatal("no write")
	}
	return f.writes[len(f.writes)-1]
}

func (f *fakeObject) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func (f *fakeObject) failNext(method string, status int, pointer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = append(f.fail, fakeFailure{method: method, status: status, pointer: pointer})
}

// harness runs one resource of the provider against a fakeObject, as the framework calls it.
type harness struct {
	t    *testing.T
	ctx  context.Context
	r    resource.Resource
	sch  schema.Schema
	typ  tftypes.Object
	fake *fakeObject
}

func newHarness(t *testing.T, typeName, objectPath string, object map[string]any) *harness {
	t.Helper()
	ctx := t.Context()
	h := &harness{t: t, ctx: ctx, r: resourceNamed(t, typeName), fake: newFakeObject(t, objectPath, object)}
	schemaResp := &resource.SchemaResponse{}
	h.r.Schema(ctx, resource.SchemaRequest{}, schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatal(schemaResp.Diagnostics)
	}
	h.sch = schemaResp.Schema
	if d := h.sch.ValidateImplementation(ctx); d.HasError() {
		t.Fatalf("schema of %s: %v", typeName, d)
	}
	h.typ = h.sch.Type().TerraformType(ctx).(tftypes.Object)
	c, err := client.New(client.Config{Endpoint: h.fake.srv.URL, Token: "mstr_sat_test", Version: "test",
		Sleep: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	configureResp := &resource.ConfigureResponse{}
	h.r.(resource.ResourceWithConfigure).Configure(ctx, resource.ConfigureRequest{ProviderData: c}, configureResp)
	if configureResp.Diagnostics.HasError() {
		t.Fatal(configureResp.Diagnostics)
	}
	return h
}

func resourceNamed(t *testing.T, typeName string) resource.Resource {
	t.Helper()
	for _, factory := range provider.New("test")().Resources(t.Context()) {
		r := factory()
		meta := &resource.MetadataResponse{}
		r.Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "muster"}, meta)
		if meta.TypeName == typeName {
			return r
		}
	}
	t.Fatalf("no resource %s", typeName)
	return nil
}

func (h *harness) config(cfg map[string]any) tfsdk.Config {
	return tfsdk.Config{Schema: h.sch, Raw: tfValue(h.t, h.typ, cfg)}
}

func (h *harness) nullState() tfsdk.State {
	return tfsdk.State{Schema: h.sch, Raw: tftypes.NewValue(h.typ, nil)}
}

func (h *harness) create(cfg map[string]any) (tfsdk.State, diag.Diagnostics) {
	h.t.Helper()
	plan := tfsdk.Plan{Schema: h.sch, Raw: planOf(h.t, h.sch.Attributes, h.typ, cfg, nil)}
	resp := &resource.CreateResponse{State: h.nullState()}
	h.r.Create(h.ctx, resource.CreateRequest{Config: h.config(cfg), Plan: plan}, resp)
	return resp.State, resp.Diagnostics
}

func (h *harness) read(state tfsdk.State) (tfsdk.State, diag.Diagnostics) {
	h.t.Helper()
	resp := &resource.ReadResponse{State: state}
	h.r.Read(h.ctx, resource.ReadRequest{State: state}, resp)
	return resp.State, resp.Diagnostics
}

// update applies cfg over state, whose computed attributes that cfg leaves out the plan keeps.
func (h *harness) update(state tfsdk.State, cfg map[string]any) (tfsdk.State, diag.Diagnostics) {
	h.t.Helper()
	var prior map[string]tftypes.Value
	if err := state.Raw.As(&prior); err != nil {
		h.t.Fatal(err)
	}
	plan := tfsdk.Plan{Schema: h.sch, Raw: planOf(h.t, h.sch.Attributes, h.typ, cfg, prior)}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: h.sch, Raw: plan.Raw}}
	h.r.Update(h.ctx, resource.UpdateRequest{Config: h.config(cfg), Plan: plan, State: state}, resp)
	return resp.State, resp.Diagnostics
}

func (h *harness) delete(state tfsdk.State) diag.Diagnostics {
	h.t.Helper()
	resp := &resource.DeleteResponse{State: state}
	h.r.Delete(h.ctx, resource.DeleteRequest{State: state}, resp)
	return resp.Diagnostics
}

// importAndRead imports the resource by id and reads it, as terraform import does.
func (h *harness) importAndRead(id string) (tfsdk.State, diag.Diagnostics) {
	h.t.Helper()
	resp := &resource.ImportStateResponse{State: h.nullState()}
	h.r.(resource.ResourceWithImportState).ImportState(h.ctx, resource.ImportStateRequest{ID: id}, resp)
	if resp.Diagnostics.HasError() {
		return resp.State, resp.Diagnostics
	}
	return h.read(resp.State)
}

func (h *harness) validate(cfg map[string]any, writeOnlyAllowed bool) diag.Diagnostics {
	h.t.Helper()
	resp := &resource.ValidateConfigResponse{}
	req := resource.ValidateConfigRequest{Config: h.config(cfg)}
	req.ClientCapabilities.WriteOnlyAttributesAllowed = writeOnlyAllowed
	h.r.(resource.ResourceWithValidateConfig).ValidateConfig(h.ctx, req, resp)
	return resp.Diagnostics
}

func mustOK(t *testing.T, diags diag.Diagnostics) {
	t.Helper()
	if diags.HasError() {
		t.Fatal(diags)
	}
}

// attribute is the value at p of state, read into a framework value such as types.String.
func attribute[T any](t *testing.T, state tfsdk.State, p path.Path) T {
	t.Helper()
	var v T
	if d := state.GetAttribute(t.Context(), p, &v); d.HasError() {
		t.Fatalf("%s: %v", p, d)
	}
	return v
}

func stringAt(t *testing.T, state tfsdk.State, p path.Path) types.String {
	t.Helper()
	return attribute[types.String](t, state, p)
}

func errorAt(t *testing.T, diags diag.Diagnostics, p path.Path, contains string) {
	t.Helper()
	for _, d := range diags.Errors() {
		withPath, ok := d.(diag.DiagnosticWithPath)
		if ok && withPath.Path().Equal(p) && strings.Contains(d.Summary()+" "+d.Detail(), contains) {
			return
		}
	}
	t.Fatalf("no error at %s with %q: %v", p, contains, diags)
}

func hasError(t *testing.T, diags diag.Diagnostics, contains string) {
	t.Helper()
	for _, d := range diags.Errors() {
		if strings.Contains(d.Summary()+" "+d.Detail(), contains) {
			return
		}
	}
	t.Fatalf("no error with %q: %v", contains, diags)
}

func warningSummaries(diags diag.Diagnostics) []string {
	var out []string
	for _, d := range diags.Warnings() {
		out = append(out, d.Summary())
	}
	return out
}

// lookup is the value at the keys of a decoded JSON body.
func lookup(body map[string]any, keys ...string) (any, bool) {
	var v any = body
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[k]; !ok {
			return nil, false
		}
	}
	return v, true
}

// accTest skips an acceptance test without TF_ACC, as resource.Test does, so that its own calls of the API run only
// against muster dev, runs the pre-check and returns a client for changes behind Terraform's back.
func accTest(t *testing.T) *client.Client {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("acceptance tests run with TF_ACC=1, against muster dev (make testacc)")
	}
	acctest.PreCheck(t)
	return acctest.Client(t)
}

// cleanupContext is the context of a t.Cleanup function, which runs after t.Context() is canceled.
func cleanupContext() context.Context {
	return context.Background()
}

// roundTrip is v as T through JSON, such as a read as the request body that writes it back.
func roundTrip[T any](t *testing.T, v any) T {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// jsonOf is v as a decoded JSON object without the keys named.
func jsonOf(t *testing.T, v any, without ...string) map[string]any {
	t.Helper()
	m := roundTrip[map[string]any](t, v)
	for _, k := range without {
		delete(m, k)
	}
	return m
}

// sameJSON fails when want and got differ as JSON objects without the keys named.
func sameJSON(t *testing.T, what string, want, got any, without ...string) error {
	t.Helper()
	w, g := jsonOf(t, want, without...), jsonOf(t, got, without...)
	if !reflect.DeepEqual(w, g) {
		return fmt.Errorf("%s changed:\nbefore %v\nafter  %v", what, w, g)
	}
	return nil
}

func checkResponse(t *testing.T, resp *http.Response, body []byte) {
	t.Helper()
	if err := client.CheckResponse(resp, body); err != nil {
		t.Fatal(err)
	}
}

// secretChanges counts the Audit log entries of action whose diff shows that the Secret at pointer changed.
func secretChanges(t *testing.T, c *client.Client, action, pointer string) int {
	t.Helper()
	count := 0
	var cursor *string
	for {
		limit := 500
		resp, err := c.ListAuditLogWithResponse(t.Context(), &gen.ListAuditLogParams{Action: &action, Limit: &limit,
			Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		checkResponse(t, resp.HTTPResponse, resp.Body)
		for _, entry := range resp.JSON200.Items {
			if entry.Diff == nil {
				continue
			}
			for _, d := range *entry.Diff {
				if d.Pointer == pointer && d.SecretChanged != nil && *d.SecretChanged {
					count++
				}
			}
		}
		next := resp.JSON200.NextCursor
		if !next.IsSpecified() || next.IsNull() || next.MustGet() == "" {
			return count
		}
		cursor = new(next.MustGet())
	}
}

// expectSecretChanges checks that the Audit log has want more entries than before of action changing the Secret at
// pointer.
func expectSecretChanges(t *testing.T, c *client.Client, action, pointer string, before *int,
	want int) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := secretChanges(t, c, action, pointer) - *before; got != want {
			return fmt.Errorf("the Audit log has %d changes of %s since the test started, want %d", got, pointer, want)
		}
		return nil
	}
}

// stateLacks fails when any attribute of any resource in the state holds secret.
func stateLacks(secret string) helperresource.TestCheckFunc {
	return func(s *terraform.State) error {
		for name, r := range s.RootModule().Resources {
			for k, v := range r.Primary.Attributes {
				if strings.Contains(v, secret) {
					return fmt.Errorf("the state of %s holds the secret in %s", name, k)
				}
			}
		}
		return nil
	}
}

// noAttributes fails when the resource has any of the attributes, or one nested in them.
func noAttributes(name string, attributes ...string) helperresource.TestCheckFunc {
	checks := make([]helperresource.TestCheckFunc, 0, 2*len(attributes))
	for _, a := range attributes {
		checks = append(checks, helperresource.TestCheckNoResourceAttr(name, a),
			helperresource.TestCheckNoResourceAttr(name, a+".#"))
	}
	return helperresource.ComposeTestCheckFunc(checks...)
}

// onlyChanges is a plan check: the resource's planned change touches no attribute but those named, its etag aside.
type onlyChanges struct {
	address    string
	attributes []string
}

func (c onlyChanges) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	for _, rc := range req.Plan.ResourceChanges {
		if rc.Address != c.address {
			continue
		}
		before, _ := rc.Change.Before.(map[string]any)
		after, _ := rc.Change.After.(map[string]any)
		for k := range before {
			if k == "etag" || slices.Contains(c.attributes, k) {
				continue
			}
			if !reflect.DeepEqual(before[k], after[k]) {
				resp.Error = fmt.Errorf("%s: %s changes from %v to %v", c.address, k, before[k], after[k])
				return
			}
		}
		return
	}
	resp.Error = fmt.Errorf("no planned change of %s", c.address)
}

// randomString is n random lowercase letters, for names and Secrets that differ between runs.
func randomString(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[rand.IntN(len(letters))] //nolint:gosec // G404: test names, not secrets anyone guesses
	}
	return string(b)
}

func hclList(values []string) string {
	raw, _ := json.Marshal(nonNilStrings(values))
	return string(raw)
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// The tests of the Singleton lifecycle itself, with an object of their own.

type thing struct {
	Name string
	Mark nullable.Nullable[string]
}

type thingInput struct {
	Name      string                    `json:"name"`
	ManagedBy nullable.Nullable[string] `json:"managed_by,omitempty"`
}

type thingInputWithoutMark struct {
	Name string `json:"name"`
}

type store struct {
	thing     thing
	etag      string
	getErr    error
	putErr    error
	puts      []thingInput
	putETags  []string
	getCalled int
}

func (s *store) singleton(name string) provider.Singleton[thing, thingInput] {
	return provider.Singleton[thing, thingInput]{
		Object: provider.Object{Kind: "Thing", Name: name},
		NameOf: func(t *thing) string { return t.Name },
		Get: func(context.Context) (*thing, string, error) {
			s.getCalled++
			if s.getErr != nil {
				return nil, "", s.getErr
			}
			t := s.thing
			return &t, s.etag, nil
		},
		Put: func(_ context.Context, etag string, body thingInput) (*thing, string, error) {
			s.puts = append(s.puts, body)
			s.putETags = append(s.putETags, etag)
			if s.putErr != nil {
				return nil, "", s.putErr
			}
			s.thing.Name = body.Name
			if body.ManagedBy.IsSpecified() {
				s.thing.Mark = body.ManagedBy
			}
			s.etag = fmt.Sprintf(`"%d"`, len(s.puts)+1)
			t := s.thing
			return &t, s.etag, nil
		},
		Input: func(t *thing) thingInput { return thingInput{Name: t.Name} },
	}
}

func apiError(status int) error {
	return fmt.Errorf("wrapped: %w", &client.Error{Method: http.MethodPut, Path: "/api/v1/thing", Status: status,
		Problem: client.Problem{Title: http.StatusText(status), Code: "fake"}})
}

func TestSingletonWrite(t *testing.T) {
	ctx := t.Context()
	s := &store{thing: thing{Name: "before"}, etag: `"1"`}
	rename := func(body *thingInput) diag.Diagnostics {
		body.Name = "after"
		return nil
	}

	// Create adopts: it writes with the ETag of its read and marks the object.
	got, etag, diags := s.singleton("").Write(ctx, "", rename)
	mustOK(t, diags)
	if got.Name != "after" || etag != `"2"` || s.putETags[0] != `"1"` || s.puts[0].ManagedBy.MustGet() != "terraform" {
		t.Fatalf("adopt: %+v %s %v %+v", got, etag, s.putETags, s.puts)
	}

	// Update writes with the ETag of the state, never the read's.
	_, _, diags = s.singleton("after").Write(ctx, `"stale"`, rename)
	mustOK(t, diags)
	if s.putETags[1] != `"stale"` {
		t.Fatalf("update sent %s", s.putETags[1])
	}

	// A refusal of build writes nothing.
	var refused diag.Diagnostics
	refused.AddError("refused", "by build")
	if _, _, diags = s.singleton("").Write(ctx, "", func(*thingInput) diag.Diagnostics { return refused }); !diags.HasError() ||
		len(s.puts) != 2 {
		t.Fatalf("a refused build wrote: %v", diags)
	}

	// A 412 is the error of C-33.FR-8, named after the read when the caller has no name.
	s.putErr = apiError(http.StatusPreconditionFailed)
	_, _, diags = s.singleton("").Write(ctx, "", rename)
	hasError(t, diags, `Thing "after" changed in Muster since Terraform last read it`)

	s.getErr = errors.New("connection refused")
	_, _, diags = s.singleton("x").Write(ctx, "", rename)
	hasError(t, diags, `Cannot read Thing "x"`)
}

func TestSingletonWrite_withoutManagedBy(t *testing.T) {
	s := provider.Singleton[thing, thingInputWithoutMark]{
		Object: provider.Object{Kind: "Thing", Name: "x"},
		Get:    func(context.Context) (*thing, string, error) { return &thing{}, `"1"`, nil },
		Put: func(context.Context, string, thingInputWithoutMark) (*thing, string, error) {
			t.Fatal("wrote a body without managed_by")
			return nil, "", nil
		},
		Input: func(*thing) thingInputWithoutMark { return thingInputWithoutMark{} },
	}
	_, _, diags := s.Write(t.Context(), "", func(*thingInputWithoutMark) diag.Diagnostics { return nil })
	hasError(t, diags, "the request body has no managed_by")
	hasError(t, s.Release(t.Context(), `"1"`), "the request body has no managed_by")
}

func TestSingletonRelease(t *testing.T) {
	ctx := t.Context()
	s := &store{thing: thing{Name: "kept", Mark: nullable.NewNullableWithValue("terraform")}, etag: `"5"`}
	diags := s.singleton("kept").Release(ctx, `"4"`)
	mustOK(t, diags)
	if len(s.puts) != 1 || s.putETags[0] != `"4"` || s.puts[0].Name != "kept" || !s.puts[0].ManagedBy.IsNull() {
		t.Fatalf("release wrote %+v with %v", s.puts, s.putETags)
	}
	if got := warningSummaries(diags); len(got) != 1 || got[0] != "Thing stays in Muster; Terraform no longer manages it." {
		t.Fatalf("warnings %q", got)
	}

	// Without an ETag in the state, the read's is sent.
	mustOK(t, s.singleton("kept").Release(ctx, ""))
	if s.putETags[1] != `"2"` {
		t.Fatalf("sent %s", s.putETags[1])
	}

	s.putErr = apiError(http.StatusConflict)
	hasError(t, s.singleton("kept").Release(ctx, `"1"`), "Muster answered 409")
	s.getErr = errors.New("connection refused")
	hasError(t, s.singleton("kept").Release(ctx, `"1"`), `Cannot read Thing "kept"`)
}

func TestSingletonRead(t *testing.T) {
	ctx := t.Context()
	sch := schema.Schema{Attributes: map[string]schema.Attribute{"etag": provider.ETagAttribute()}}
	typ := sch.Type().TerraformType(ctx)
	state := tfsdk.State{Schema: sch, Raw: tftypes.NewValue(typ, map[string]tftypes.Value{
		"etag": tftypes.NewValue(tftypes.String, `"1"`)})}

	s := &store{thing: thing{Name: "x"}, etag: `"3"`}
	got, etag, found, diags := s.singleton("").Read(ctx, &state)
	mustOK(t, diags)
	if !found || got.Name != "x" || etag != `"3"` {
		t.Fatalf("read %+v %s %v", got, etag, found)
	}

	s.getErr = apiError(http.StatusNotFound)
	if _, _, found, diags = s.singleton("x").Read(ctx, &state); found || diags.HasError() || !state.Raw.IsNull() {
		t.Fatalf("a 404 kept the resource: %v", diags)
	}
	s.getErr = apiError(http.StatusForbidden)
	_, _, _, diags = s.singleton("x").Read(ctx, &state)
	hasError(t, diags, "Muster answered 403")
}

func TestImportSingleton(t *testing.T) {
	ctx := t.Context()
	sch := schema.Schema{Attributes: map[string]schema.Attribute{
		"etag": provider.ETagAttribute(),
		"name": schema.StringAttribute{Optional: true},
	}}
	for _, id := range []string{"organization", "anything", "-"} {
		resp := &resource.ImportStateResponse{State: tfsdk.State{Schema: sch,
			Raw: tftypes.NewValue(sch.Type().TerraformType(ctx), nil)}}
		provider.ImportSingleton(ctx, resource.ImportStateRequest{ID: id}, resp)
		mustOK(t, resp.Diagnostics)
		if got := stringAt(t, resp.State, path.Root("etag")); got.IsNull() || got.ValueString() != "" {
			t.Fatalf("%s: etag %s", id, got)
		}
	}
}

func TestKeepPlanUnchanged(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct{ name, field, old, next string }{
		{"muster_organization", "name", "Example", "Updated"},
		{"muster_outbound_policy", "policy", "standard", "strict"},
		{"muster_oidc_settings", "display_name", "Sign in", "Example"},
	} {
		h := newHarness(t, tc.name, "/x", map[string]any{})
		prior := map[string]any{"etag": `"7"`, tc.field: tc.old}
		if tc.name == "muster_organization" {
			prior["managed_by"] = provider.ManagedBy
			prior["profile_change_id"] = "previous-review"
		}
		state := h.state(prior)
		var values map[string]tftypes.Value
		if err := state.Raw.As(&values); err != nil {
			t.Fatal(err)
		}

		modify := func(prior tfsdk.State, cfg map[string]any, attrs map[string]tftypes.Value) tfsdk.Plan {
			t.Helper()
			p := tfsdk.Plan{Schema: h.sch, Raw: planOf(t, h.sch.Attributes, h.typ, cfg, attrs)}
			resp := &resource.ModifyPlanResponse{Plan: p}
			h.r.(resource.ResourceWithModifyPlan).ModifyPlan(ctx, resource.ModifyPlanRequest{
				State: prior, Plan: p, Config: h.config(cfg),
			}, resp)
			mustOK(t, resp.Diagnostics)
			return resp.Plan
		}
		if p := modify(state, map[string]any{}, values); !p.Raw.Equal(state.Raw) {
			t.Fatalf("%s: a plan that changes nothing is %v", tc.name, p.Raw)
		}
		cfg := map[string]any{tc.field: tc.next}
		changed := modify(state, cfg, values)
		got := tfsdk.State{Schema: h.sch, Raw: changed.Raw}
		if !stringAt(t, got, path.Root("etag")).IsUnknown() || stringAt(t, got, path.Root(tc.field)).ValueString() != tc.next {
			t.Fatalf("%s: change to %s planned %v", tc.name, tc.field, changed.Raw)
		}
		create := modify(h.nullState(), cfg, nil)
		want := tfsdk.Plan{Schema: h.sch, Raw: planOf(t, h.sch.Attributes, h.typ, cfg, nil)}
		if tc.name == "muster_organization" {
			for _, key := range []string{"managed_by", "profile_change_id"} {
				a := h.sch.Attributes[key]
				if !a.IsComputed() || a.IsOptional() || a.IsRequired() || !stringAt(t, got, path.Root(key)).Equal(stringAt(t, state, path.Root(key))) {
					t.Fatalf("%s: %s must be read-only and survive unrelated updates", tc.name, key)
				}
			}
			mustOK(t, want.SetAttribute(ctx, path.Root("managed_by"), types.StringValue(provider.ManagedBy)))
			mustOK(t, want.SetAttribute(ctx, path.Root("profile_change_id"), types.StringNull()))
		}
		if !create.Raw.Equal(want.Raw) {
			t.Fatalf("%s: unexpected create plan %v", tc.name, create.Raw)
		}
	}
}

type markEnum string

func TestClearManagedBy(t *testing.T) {
	var plain thingInput
	if !provider.ClearManagedBy(&plain) || !plain.ManagedBy.IsNull() {
		t.Fatal("nullable string not cleared")
	}
	var enum struct {
		ManagedBy nullable.Nullable[markEnum] `json:"managed_by,omitempty"`
	}
	if !provider.ClearManagedBy(&enum) || !enum.ManagedBy.IsNull() {
		t.Fatal("nullable enum not cleared")
	}
	var notNullable struct {
		ManagedBy *string `json:"managed_by,omitempty"`
	}
	for name, body := range map[string]any{"pointer": &notNullable, "without": &thingInputWithoutMark{},
		"value": thingInput{}, "nil": (*thingInput)(nil), "string": new(string)} {
		if provider.ClearManagedBy(body) {
			t.Errorf("%s: cleared", name)
		}
	}
}

func TestConfigure_unexpectedProviderData(t *testing.T) {
	for _, name := range []string{"muster_organization", "muster_outbound_policy", "muster_oidc_settings"} {
		r := resourceNamed(t, name).(resource.ResourceWithConfigure)
		resp := &resource.ConfigureResponse{}
		r.Configure(t.Context(), resource.ConfigureRequest{}, resp)
		mustOK(t, resp.Diagnostics)
		r.Configure(t.Context(), resource.ConfigureRequest{ProviderData: "not a client"}, resp)
		hasError(t, resp.Diagnostics, "instead of the provider's client")

		// A resource that the provider did not configure refuses to work.
		unconfigured := resourceNamed(t, name)
		schemaResp := &resource.SchemaResponse{}
		unconfigured.Schema(t.Context(), resource.SchemaRequest{}, schemaResp)
		typ := schemaResp.Schema.Type().TerraformType(t.Context())
		state := tfsdk.State{Schema: schemaResp.Schema, Raw: tfValue(t, typ, map[string]any{})}
		plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: state.Raw}
		config := tfsdk.Config{Schema: schemaResp.Schema, Raw: state.Raw}
		readResp := &resource.ReadResponse{State: state}
		unconfigured.Read(t.Context(), resource.ReadRequest{State: state}, readResp)
		hasError(t, readResp.Diagnostics, "Provider not configured")
		createResp := &resource.CreateResponse{State: state}
		unconfigured.Create(t.Context(), resource.CreateRequest{Plan: plan, Config: config}, createResp)
		hasError(t, createResp.Diagnostics, "Provider not configured")
		updateResp := &resource.UpdateResponse{State: state}
		unconfigured.Update(t.Context(), resource.UpdateRequest{Plan: plan, Config: config, State: state}, updateResp)
		hasError(t, updateResp.Diagnostics, "Provider not configured")
		deleteResp := &resource.DeleteResponse{State: state}
		unconfigured.Delete(t.Context(), resource.DeleteRequest{State: state}, deleteResp)
		hasError(t, deleteResp.Diagnostics, "Provider not configured")
	}
}
