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
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var webhookConfig = destinationCases[4].config

func TestWebhookDestinationResource_schema(t *testing.T) {
	h := fakeHarness(t, "muster_webhook_destination", newFakeConfig(t))
	if a := h.sch.Attributes["signing_secret"]; !a.IsComputed() || a.IsOptional() || !a.IsSensitive() {
		t.Error("signing_secret is not a sensitive computed attribute")
	}
	if a := h.sch.Attributes["secrets"]; !a.IsOptional() || !a.IsSensitive() || a.IsWriteOnly() {
		t.Error("secrets is not sensitive")
	}
	if a := h.sch.Attributes["secrets_wo"]; !a.IsWriteOnly() || h.sch.Attributes["secrets_wo_version"] == nil {
		t.Error("secrets_wo is not write-only")
	}
	if a := h.sch.Attributes["secret_names"]; !a.IsComputed() || a.IsOptional() {
		t.Error("secret_names is not computed")
	}
	proxy := h.sch.Attributes["proxy"].(schema.SingleNestedAttribute)
	if proxy.IsComputed() || !proxy.Attributes["password"].IsSensitive() || !proxy.Attributes["password_wo"].IsWriteOnly() {
		t.Errorf("proxy %+v", proxy)
	}
	if _, d := h.sch.AttributeAtPath(t.Context(), path.Root("template").AtName("create").AtName("body")); d.HasError() {
		t.Error(d)
	}

	// The Signing secret is unknown on create and keeps its prior value, null after an import, on every update.
	keep := h.sch.Attributes["signing_secret"].(schema.StringAttribute).PlanModifiers[0]
	if keep.Description(t.Context()) == "" || keep.MarkdownDescription(t.Context()) == "" {
		t.Error("no description")
	}
	created := h.state(map[string]any{"id": "DS1"})
	for _, tc := range []struct {
		state tfsdk.State
		prior types.String
		want  types.String
	}{
		{h.nullState(), types.StringNull(), types.StringUnknown()},
		{created, types.StringNull(), types.StringNull()},
		{created, types.StringValue("whsec"), types.StringValue("whsec")},
	} {
		resp := &planmodifier.StringResponse{PlanValue: types.StringUnknown()}
		keep.PlanModifyString(t.Context(), planmodifier.StringRequest{State: tc.state, StateValue: tc.prior,
			PlanValue: types.StringUnknown()}, resp)
		if !resp.PlanValue.Equal(tc.want) {
			t.Errorf("planned %s, want %s", resp.PlanValue, tc.want)
		}
	}
}

func TestWebhookDestinationResource_secrets(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_webhook_destination", f)
	cfg := withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{"api_key": "k1",
		"region": "eu"})})
	state, diags := h.create(cfg)
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()
	sets := f.writesTo(http.MethodPut, "")
	if len(sets) != 2 || !strings.HasSuffix(sets[0].path, "/secrets/api_key") || sets[0].ifMatch != `"1"` ||
		sets[0].body["value"] != "k1" || sets[1].ifMatch != `"2"` || sets[1].body["value"] != "eu" {
		t.Fatalf("secret writes %+v", sets)
	}
	if got := stringAt(t, state, path.Root("signing_secret")).ValueString(); got != "whsec_"+id {
		t.Errorf("signing_secret %q", got)
	}
	if got := stringAt(t, state, path.Root("etag")).ValueString(); got != `"3"` {
		t.Errorf("etag %s after the Secrets", got)
	}
	if got := attribute[types.Set](t, state, path.Root("secret_names")).String(); got != `["api_key","region"]` {
		t.Errorf("secret_names %s", got)
	}

	// Only the Secrets change: the Destination is not written, a changed value is set and a removed name deleted.
	before := len(f.writesTo(http.MethodPut, "/destinations/"+id))
	state, diags = h.update(state, withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{
		"api_key": "k2"})}))
	mustOK(t, diags)
	if len(f.writesTo(http.MethodPut, "/destinations/"+id)) != before {
		t.Error("an update of the Secrets wrote the Destination")
	}
	if w := f.lastWrite(http.MethodPut); !strings.HasSuffix(w.path, "/secrets/api_key") || w.body["value"] != "k2" {
		t.Errorf("set %+v", w)
	}
	if w := f.lastWrite(http.MethodDelete); !strings.HasSuffix(w.path, "/secrets/region") || w.ifMatch != `"4"` {
		t.Errorf("delete %+v", w)
	}
	if got := f.secretNames(id); !slices.Equal(got, []string{"api_key"}) {
		t.Errorf("Secrets %v", got)
	}
	if got := stringAt(t, state, path.Root("etag")).ValueString(); got != `"5"` {
		t.Errorf("etag %s", got)
	}

	// A Secret added in Muster shows in secret_names and is deleted by the next apply; one cleared there leaves the
	// state and is set again.
	f.mu.Lock()
	f.putSecret(id, "extra")
	f.tokens[id] = slices.DeleteFunc(f.tokens[id], func(s map[string]any) bool { return s["name"] == "api_key" })
	f.mu.Unlock()
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := attribute[types.Set](t, state, path.Root("secret_names")).String(); got != `["extra"]` {
		t.Errorf("secret_names %s", got)
	}
	if got := attribute[types.Map](t, state, path.Root("secrets")); len(got.Elements()) != 0 {
		t.Errorf("secrets %s after the refresh", got)
	}
	writes := f.writeCount()
	state, diags = h.update(state, withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{
		"api_key": "k2"})}))
	mustOK(t, diags)
	if got := f.secretNames(id); !slices.Equal(got, []string{"api_key"}) || f.writeCount() != writes+2 {
		t.Errorf("Secrets %v after %d writes", got, f.writeCount()-writes)
	}
	if got := attribute[types.Map](t, state, path.Root("secrets")); len(got.Elements()) != 1 {
		t.Errorf("secrets %s", got)
	}

	// Left out, the Secrets are deleted.
	state, diags = h.update(state, webhookConfig)
	mustOK(t, diags)
	if got := f.secretNames(id); len(got) != 0 {
		t.Errorf("Secrets %v", got)
	}
	if got := attribute[types.Set](t, state, path.Root("secret_names")); len(got.Elements()) != 0 {
		t.Errorf("secret_names %s", got)
	}
}

func TestWebhookDestinationResource_secretsWriteOnly(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_webhook_destination", f)
	cfg := func(values map[string]string, version int) map[string]any {
		return withConfig(webhookConfig, map[string]any{"secrets_wo": stringMap(values), "secrets_wo_version": version})
	}
	state, diags := h.create(cfg(map[string]string{"api_key": "v1"}, 1))
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()
	if w := f.lastWrite(http.MethodPut); w.body["value"] != "v1" {
		t.Fatalf("set %+v", w)
	}
	if !attribute[types.Map](t, state, path.Root("secrets")).IsNull() ||
		!attribute[types.Map](t, state, path.Root("secrets_wo")).IsNull() {
		t.Fatalf("a write-only Secret is in the state: %v", state.Raw)
	}

	// Another value without a new version sends nothing.
	writes := f.writeCount()
	state, diags = h.update(state, cfg(map[string]string{"api_key": "v2"}, 1))
	mustOK(t, diags)
	if f.writeCount() != writes {
		t.Errorf("%d writes without a new version", f.writeCount()-writes)
	}

	// A new version sends every Secret again; a new name is sent whatever the version.
	state, diags = h.update(state, cfg(map[string]string{"api_key": "v2"}, 2))
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); w.body["value"] != "v2" {
		t.Fatalf("set %+v", w)
	}
	writes = f.writeCount()
	_, diags = h.update(state, cfg(map[string]string{"api_key": "v3", "token": "t"}, 2))
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); f.writeCount() != writes+1 || !strings.HasSuffix(w.path, "/secrets/token") {
		t.Errorf("%d writes, the last %+v", f.writeCount()-writes, w)
	}
	if got := f.secretNames(id); !slices.Equal(got, []string{"api_key", "token"}) {
		t.Errorf("Secrets %v", got)
	}
}

func TestWebhookDestinationResource_secretErrors(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_webhook_destination", f)
	cfg := withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{"api_key": "k1"})})

	// A Secret refused on create leaves the Destination in the state without it, so that the next apply sets it.
	f.failNext(http.MethodPut, "/destinations/", http.StatusUnprocessableEntity, "validation_failed", "/value")
	state, diags := h.create(cfg)
	hasError(t, diags, `Cannot set the Secret api_key of outgoing webhook Destination "hook"`)
	if stringAt(t, state, path.Root("id")).IsNull() || !attribute[types.Map](t, state, path.Root("secrets")).IsNull() {
		t.Fatalf("state %v", state.Raw)
	}
	state, diags = h.update(state, cfg)
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()

	// A Secret changed by someone else between the list and the write is the error of C-33.FR-8.
	f.failNext(http.MethodPut, "/destinations/", http.StatusPreconditionFailed, "precondition_failed", "")
	_, diags = h.update(state, withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{
		"api_key": "k2"})}))
	hasError(t, diags, `outgoing webhook Destination "hook" changed in Muster since Terraform last read it`)

	f.failNext(http.MethodDelete, "/destinations/", http.StatusForbidden, "forbidden", "")
	_, diags = h.update(state, webhookConfig)
	hasError(t, diags, `Cannot delete the Secret api_key of outgoing webhook Destination "hook"`)

	f.failNext(http.MethodGet, "/destinations/"+id+"/secrets", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read the Secrets of outgoing webhook Destination "hook"`)
	f.failNext(http.MethodGet, "/destinations/"+id+"/secrets", http.StatusForbidden, "forbidden", "")
	_, diags = h.update(state, webhookConfig)
	hasError(t, diags, `Cannot read the Secrets of outgoing webhook Destination "hook"`)

	// A Secret deleted already by someone else is no error.
	f.mu.Lock()
	f.tokens[id] = nil
	f.mu.Unlock()
	f.failNext(http.MethodDelete, "/destinations/", http.StatusNotFound, "not_found", "")
	_, diags = h.update(state, webhookConfig)
	mustOK(t, diags)
}

// TestWebhookDestinationResource_concurrentChange: an update that changes only the Secrets meets a Destination changed
// in Muster since the state, a Secret set or a field changed: the error of C-33.FR-8, and no Secret is written.
func TestWebhookDestinationResource_concurrentChange(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_webhook_destination", f)
	state, diags := h.create(withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{
		"api_key": "k1", "region": "eu"})}))
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()
	only := withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{"api_key": "k2"})})
	for _, change := range []func(){
		func() { f.mu.Lock(); f.putSecret(id, "ui"); f.mu.Unlock() },
		func() { f.change(id, func(o map[string]any) { o["name"] = "by hand" }) },
	} {
		change()
		writes := f.writeCount()
		_, diags = h.update(state, only)
		hasError(t, diags, `outgoing webhook Destination "hook" changed in Muster since Terraform last read it`)
		if f.writeCount() != writes {
			t.Errorf("%d writes after the Destination changed", f.writeCount()-writes)
		}
	}
	if got := f.secretNames(id); !slices.Equal(got, []string{"api_key", "region", "ui"}) {
		t.Errorf("Secrets %v", got)
	}

	// After a refresh, the update writes the Secrets.
	state, diags = h.read(state)
	mustOK(t, diags)
	_, diags = h.update(state, withConfig(only, map[string]any{"name": "by hand"}))
	mustOK(t, diags)
	if got := f.secretNames(id); !slices.Equal(got, []string{"api_key"}) {
		t.Errorf("Secrets %v", got)
	}
}

// webhookProblem is a Muster that refuses every create of a Destination with the problem of a template that fails
// its dry run.
func webhookProblem(t *testing.T) *fakeMuster {
	t.Helper()
	f := &fakeMuster{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "https://muster-io.github.io/muster/problems/x",
			"title": "Validation failed", "status": 422, "code": "validation-failed", "errors": []any{map[string]any{
				"pointer": "/template/create/body", "code": "template_syntax", "detail": "unclosed action",
				"line": 2, "column": 7}}})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestWebhookDestinationResource_template(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_webhook_destination", f)
	request := func(method, body string) map[string]any {
		return map[string]any{"method": method, "url": "http://hooks.example.org/{{ .Secrets.api_key }}",
			"headers": []any{map[string]any{"name": "X-Key", "value": "{{ .Secrets.api_key }}"}}, "body": body,
			"extract": []any{}}
	}
	create := request("POST", `{"title":"x"}`)
	create["extract"] = []any{map[string]any{"name": "id", "path": "$.id"}}
	cfg := map[string]any{"name": "hook", "mode": "template", "template": map[string]any{"create": create,
		"update": request("PUT", `{"id":"{{ .Response.id }}"}`)},
		"events": map[string]any{"url": "http://ignored.example.org", "headers": []any{}}}
	state, diags := h.create(cfg)
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPost)
	if got := jsonText(t, w.body["template"]); got != `{"create":{"body":"{\"title\":\"x\"}","extract":[{"name":"id",`+
		`"path":"$.id"}],"headers":[{"name":"X-Key","value":"{{ .Secrets.api_key }}"}],"method":"POST","url":`+
		`"http://hooks.example.org/{{ .Secrets.api_key }}"},"update":{"body":"{\"id\":\"{{ .Response.id }}\"}",`+
		`"extract":[],"headers":[{"name":"X-Key","value":"{{ .Secrets.api_key }}"}],"method":"PUT","url":`+
		`"http://hooks.example.org/{{ .Secrets.api_key }}"}}` {
		t.Errorf("template %s", got)
	}
	// Muster drops the events request of the mode template: the configured one stays in the state.
	if got := stringAt(t, state, path.Root("events").AtName("url")); got.ValueString() != "http://ignored.example.org" {
		t.Errorf("events %s", got)
	}
	if got := stringAt(t, state, path.Root("template").AtName("open_thread").AtName("url")); !got.IsNull() {
		t.Errorf("open_thread %s", got)
	}

	// The optional requests, a body left out and the mode both.
	thread := request("POST", "")
	delete(thread, "body")
	cfg["mode"] = "both"
	cfg["template"] = map[string]any{"create": create, "update": request("PUT", "x"), "open_thread": thread,
		"reply_in_thread": request("POST", "r")}
	state, diags = h.update(state, cfg)
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	if body, ok := lookup(w.body, "template", "open_thread", "body"); !ok || body != nil {
		t.Errorf("open_thread body %v %v", body, ok)
	}
	if got := stringAt(t, state, path.Root("template").AtName("open_thread").AtName("body")); !got.IsNull() {
		t.Errorf("open_thread body %s", got)
	}
	if got := stringAt(t, state, path.Root("template").AtName("reply_in_thread").AtName("body")); got.ValueString() != "r" {
		t.Errorf("reply_in_thread body %s", got)
	}

	// Muster's mode events drops the templates; the read of another mode keeps none that the state lacks.
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) { o["mode"] = "events"; delete(o, "template") })
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("template").AtName("create").AtName("method")); got.ValueString() != "POST" {
		t.Errorf("template %s", attribute[types.Object](t, state, path.Root("template")))
	}

	// A template that fails the dry run is refused at its attribute, with its code, line and column.
	_, diags = fakeHarness(t, "muster_webhook_destination", webhookProblem(t)).create(cfg)
	errorAt(t, diags, path.Root("template").AtName("create").AtName("body"), "template_syntax), line 2, column 7")
}

func TestWebhookDestinationResource_proxy(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_webhook_destination", f)
	cfg := withConfig(webhookConfig, map[string]any{"proxy": map[string]any{"enabled": true, "type": "http",
		"address": "proxy.example.org:3128", "username": "muster", "password": "p"}})
	state, diags := h.create(cfg)
	mustOK(t, diags)
	if got := fmt.Sprint(f.lastWrite(http.MethodPost).body["proxy"]); got !=
		"map[address:proxy.example.org:3128 enabled:true password:p type:http username:muster]" {
		t.Fatalf("proxy %s", got)
	}
	if got := stringAt(t, state, path.Root("proxy").AtName("password")); got.ValueString() != "p" {
		t.Fatalf("password %s", got)
	}
	// Left out, the proxy is the default and leaves the state.
	state, diags = h.update(state, webhookConfig)
	mustOK(t, diags)
	if got := fmt.Sprint(f.lastWrite(http.MethodPut).body["proxy"]); got !=
		"map[address:proxy.example.org:3128 enabled:false password:<nil> type:http username:<nil>]" &&
		got != "map[enabled:false password:<nil> username:<nil>]" {
		t.Fatalf("proxy %s", got)
	}
	if !attribute[types.Object](t, state, path.Root("proxy")).IsNull() {
		t.Fatal("a default proxy is in the state")
	}
}

func TestWebhookDestinationResource_validate(t *testing.T) {
	h := fakeHarness(t, "muster_webhook_destination", newFakeConfig(t))
	both := withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{"a": "1"}),
		"secrets_wo": stringMap(map[string]string{"a": "1"}), "secrets_wo_version": 1})
	errorAt(t, h.validate(both, true), path.Root("secrets"), "Set secrets or secrets_wo, not both.")

	writeOnly := withConfig(webhookConfig, map[string]any{"secrets_wo": stringMap(map[string]string{"a": "1"}),
		"secrets_wo_version": 1, "proxy": map[string]any{"password_wo": "p", "password_wo_version": 1}})
	mustOK(t, h.validate(writeOnly, true))
	diags := h.validate(writeOnly, false)
	errorAt(t, diags, path.Root("secrets_wo"), "set the Secret with secrets,")
	errorAt(t, diags, path.Root("proxy").AtName("password_wo"), "Terraform 1.11 or OpenTofu 1.11")
	mustOK(t, h.validate(withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{"a": "1"})}),
		false))
}

// modifyPlan runs the resource's ModifyPlan on the plan of cfg over state, a null state for a create.
func (h *harness) modifyPlan(state tfsdk.State, cfg map[string]any) (tfsdk.Plan, error) {
	h.t.Helper()
	var prior map[string]tftypes.Value
	if !state.Raw.IsNull() {
		if err := state.Raw.As(&prior); err != nil {
			h.t.Fatal(err)
		}
	}
	plan := tfsdk.Plan{Schema: h.sch, Raw: planOf(h.t, h.sch.Attributes, h.typ, cfg, prior)}
	if prior != nil {
		// The framework keeps the etag of a plan without changes, and the id of every update.
		for _, name := range []string{"id", "etag"} {
			var v types.String
			state.GetAttribute(h.ctx, path.Root(name), &v)
			plan.SetAttribute(h.ctx, path.Root(name), v)
		}
	}
	resp := &resource.ModifyPlanResponse{Plan: plan}
	h.r.(resource.ResourceWithModifyPlan).ModifyPlan(h.ctx, resource.ModifyPlanRequest{Config: h.config(cfg),
		Plan: plan, State: state}, resp)
	if resp.Diagnostics.HasError() {
		return resp.Plan, fmt.Errorf("%v", resp.Diagnostics)
	}
	return resp.Plan, nil
}

func TestWebhookDestinationResource_modifyPlan(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_webhook_destination", f)
	names := func(plan tfsdk.Plan) types.Set {
		var v types.Set
		plan.GetAttribute(t.Context(), path.Root("secret_names"), &v)
		return v
	}
	etag := func(plan tfsdk.Plan) types.String {
		var v types.String
		plan.GetAttribute(t.Context(), path.Root("etag"), &v)
		return v
	}
	cfg := withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{"b": "2", "a": "1"})})
	plan, err := h.modifyPlan(h.nullState(), cfg)
	if err != nil || names(plan).String() != `["a","b"]` {
		t.Fatalf("plan %v: %v", plan.Raw, err)
	}
	plan, err = h.modifyPlan(h.nullState(), withConfig(webhookConfig, map[string]any{
		"secrets_wo": stringMap(map[string]string{"w": "1"}), "secrets_wo_version": 1}))
	if err != nil || names(plan).String() != `["w"]` {
		t.Fatalf("plan %v: %v", plan.Raw, err)
	}
	plan, err = h.modifyPlan(h.nullState(), withConfig(webhookConfig, map[string]any{
		"secrets": tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, tftypes.UnknownValue)}))
	if err != nil || !names(plan).IsUnknown() {
		t.Fatalf("plan %v: %v", plan.Raw, err)
	}

	state, diags := h.create(cfg)
	mustOK(t, diags)
	plan, err = h.modifyPlan(state, cfg)
	if err != nil || !names(plan).Equal(attribute[types.Set](t, state, path.Root("secret_names"))) ||
		etag(plan).IsUnknown() {
		t.Fatalf("a plan without changes %v: %v", plan.Raw, err)
	}
	// A name only Muster has makes the plan an update.
	plan, err = h.modifyPlan(state, withConfig(webhookConfig, map[string]any{"secrets": stringMap(map[string]string{
		"a": "1"})}))
	if err != nil || names(plan).String() != `["a"]` || !etag(plan).IsUnknown() {
		t.Fatalf("plan %v: %v", plan.Raw, err)
	}
	plan, err = h.modifyPlan(state, webhookConfig)
	if err != nil || names(plan).String() != `[]` {
		t.Fatalf("plan %v: %v", plan.Raw, err)
	}

	// A destroy, and a type without Secrets, plan as the framework does.
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: h.sch, Raw: tftypes.NewValue(h.typ, nil)}}
	h.r.(resource.ResourceWithModifyPlan).ModifyPlan(t.Context(), resource.ModifyPlanRequest{
		Plan: resp.Plan, State: state, Config: h.config(cfg)}, resp)
	mustOK(t, resp.Diagnostics)
	mm := fakeHarness(t, "muster_mattermost_destination", f)
	if _, err := mm.modifyPlan(mm.nullState(), destinationCases[0].config); err != nil {
		t.Fatal(err)
	}
}

// The acceptance tests, against muster dev. The webhooks are never sent: no Route names the Destinations.

const webhookResource = "muster_webhook_destination.this"

func webhookDestinationConfig(name, body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_webhook_destination" "this" {
  name = %q
%s
}
`, name, body)
}

// webhookTemplates are request templates for create and update that read the Secrets api_key and region.
const webhookTemplates = `
  template = {
    create = {
      method  = "POST"
      url     = "http://127.0.0.1:19999/{{ .Secrets.region }}/messages"
      headers = [{ name = "Authorization", value = "Bearer {{ .Secrets.api_key }}" }]
      body    = "{\"text\":\"created\"}"
      extract = [{ name = "id", path = "$.id" }]
    }
    update = {
      method = "PUT"
      url    = "http://127.0.0.1:19999/messages/{{ .Response.id }}"
      body   = "{\"text\":\"updated\"}"
    }
  }
`

const webhookEvents = `
  events = { url = "http://127.0.0.1:19999/hook" }
`

// createWebhookDestination creates an outgoing webhook Destination through the API, deleted when the test ends.
func createWebhookDestination(t *testing.T, c *client.Client) string {
	t.Helper()
	in := gen.WebhookDestinationInput{Type: gen.WebhookDestinationInputTypeWebhook, Name: "tf-acc-" + randomString(8),
		Mode: gen.WebhookDestinationInputModeEvents, Limiter: gen.Limiter{Limit: 5, PerSeconds: 1},
		Events: &gen.WebhookEventsConfig{Url: "http://127.0.0.1:19999/hook", Headers: []gen.HeaderTemplate{}}}
	var body gen.DestinationInput
	if err := body.FromWebhookDestinationInput(in); err != nil {
		t.Fatal(err)
	}
	resp, err := c.CreateDestinationWithResponse(cleanupContext(), body)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var created struct {
		Destination struct {
			ID string `json:"id"`
		} `json:"destination"`
	}
	if err := json.Unmarshal(resp.Body, &created); err != nil || created.Destination.ID == "" {
		t.Fatalf("the created Destination has no id: %v", err)
	}
	t.Cleanup(func() { deleteDestination(t, c, created.Destination.ID) })
	return created.Destination.ID
}

// destinationSecrets are the names of the named Secrets of the outgoing webhook id.
func destinationSecrets(t *testing.T, c *client.Client, id string) []string {
	t.Helper()
	resp, err := c.ListDestinationSecretsWithResponse(cleanupContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	names := []string{}
	for _, s := range resp.JSON200.Items {
		if s.Set {
			names = append(names, s.Name)
		}
	}
	return names
}

func expectSecrets(t *testing.T, c *client.Client, id *string, names ...string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := destinationSecrets(t, c, *id); !slices.Equal(got, names) {
			return fmt.Errorf("the Secrets of the Destination are %v, want %v", got, names)
		}
		return nil
	}
}

// setSecretByHand sets the Secret name of the outgoing webhook id through the API, without If-Match.
func setSecretByHand(t *testing.T, c *client.Client, id, name string) {
	t.Helper()
	value := "by-hand"
	resp, err := c.SetDestinationSecretWithResponse(cleanupContext(), id, name, &gen.SetDestinationSecretParams{},
		gen.DestinationSecretInput{Value: &value})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

// destinationSecretChanges counts the Audit log entries of the Destination id whose diff shows that the Secret at
// pointer, such as /secrets/api_key, changed.
func destinationSecretChanges(t *testing.T, c *client.Client, id, pointer string) int {
	t.Helper()
	count := 0
	resourceType := "destination"
	var cursor *string
	for {
		limit := 500
		resp, err := c.ListAuditLogWithResponse(cleanupContext(), &gen.ListAuditLogParams{ResourceType: &resourceType,
			ResourceId: &id, Limit: &limit, Cursor: cursor})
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

func expectSecretWrites(t *testing.T, c *client.Client, id *string, pointer string, want int) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := destinationSecretChanges(t, c, *id, pointer); got != want {
			return fmt.Errorf("the Audit log of the Destination has %d changes of %s, want %d", got, pointer, want)
		}
		return nil
	}
}

// TestAccWebhookDestination_basic: an outgoing webhook in the mode template with request templates for create and
// update applies with its Signing secret, sensitive and set by the create, and the named Secrets api_key and region;
// removing region from the map deletes it, a Secret set through the API is deleted by the next apply, and the mode
// both adds the events request (C-33.FR-5, FR-10, FR-13).
func TestAccWebhookDestination_basic(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	two := `
  mode    = "template"
  secrets = { api_key = "k1", region = "eu" }
` + webhookTemplates
	one := strings.Replace(two, `secrets = { api_key = "k1", region = "eu" }`, `secrets = { api_key = "k2", region = "eu" }`, 1)
	one = strings.Replace(one, `, region = "eu"`, "", 1)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: webhookDestinationConfig(name, two),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectSensitiveValue(webhookResource, tfjsonpath.New("secrets")),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					captureID(webhookResource, &id),
					helperresource.TestCheckResourceAttrSet(webhookResource, "signing_secret"),
					helperresource.TestCheckResourceAttr(webhookResource, "secret_names.#", "2"),
					checkDestination(t, c, &id, func(d map[string]any) error {
						create, _ := lookup(d, "template", "create")
						if d["type"] != "webhook" || d["mode"] != "template" || d["managed_by"] != "terraform" ||
							fmt.Sprint(create) != `map[body:{"text":"created"} extract:[map[name:id path:$.id]] `+
								`headers:[map[name:Authorization value:Bearer {{ .Secrets.api_key }}]] method:POST `+
								`url:http://127.0.0.1:19999/{{ .Secrets.region }}/messages]` || limiterText(d) != "5/1" ||
							d["proxy"].(map[string]any)["enabled"] != false {
							return fmt.Errorf("Destination %v", d)
						}
						return nil
					}),
					expectSecrets(t, c, &id, "api_key", "region"),
					noAttributes(webhookResource, "mentions", "health", "mention_warnings", "routes", "teams", "type",
						"managed_by", "buttons", "warnings", "signing_secret_status"),
				),
			},
			{
				Config: webhookDestinationConfig(name, one),
				Check: helperresource.ComposeTestCheckFunc(expectSecrets(t, c, &id, "api_key"),
					expectSecretWrites(t, c, &id, "/secrets/api_key", 2),
					expectSecretWrites(t, c, &id, "/secrets/region", 2)),
			},
			{
				PreConfig: func() { setSecretByHand(t, c, id, "extra") },
				Config:    webhookDestinationConfig(name, one),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(webhookResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue(webhookResource, tfjsonpath.New("secret_names"),
						knownvalue.SetExact([]knownvalue.Check{knownvalue.StringExact("api_key")})),
				}},
				Check: helperresource.ComposeTestCheckFunc(expectSecrets(t, c, &id, "api_key"),
					expectSecretWrites(t, c, &id, "/secrets/api_key", 2)),
			},
			{
				Config: webhookDestinationConfig(name, strings.Replace(one, `"template"`, `"both"`, 1)+webhookEvents),
				Check: checkDestination(t, c, &id, func(d map[string]any) error {
					if url, _ := lookup(d, "events", "url"); d["mode"] != "both" || url != "http://127.0.0.1:19999/hook" ||
						d["template"] == nil {
						return fmt.Errorf("Destination %v", d)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccWebhookDestination_events: an outgoing webhook in the mode events with a Mention entry, a proxy and a
// limiter; a name and a limiter changed through the API are undone by the next apply (C-33.FR-5, FR-7, AC-5).
func TestAccWebhookDestination_events(t *testing.T) {
	c := accTest(t)
	team := createTeam(t, c)
	name := "tf-acc-" + randomString(8)
	var id string
	config := webhookDestinationConfig(name, fmt.Sprintf(`
  mode            = "events"
  events          = { url = "http://127.0.0.1:19999/hook", headers = [{ name = "X-Team", value = "payments" }] }
  mention_entries = [{ target = { kind = "team", team_id = %q }, events = ["new_alert_group"] }]
  limiter         = { limit = 2, per_seconds = 1 }
  proxy           = { enabled = true, type = "http", address = %q, username = "tf-acc", password = "p" }
`, team, fakeHTTPProxy))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config,
				Check: helperresource.ComposeTestCheckFunc(captureID(webhookResource, &id),
					checkDestination(t, c, &id, func(d map[string]any) error {
						headers, _ := lookup(d, "events", "headers")
						if d["mode"] != "events" || fmt.Sprint(headers) != "[map[name:X-Team value:payments]]" ||
							mentionsText(d) != "team:"+team+"[new_alert_group]" || limiterText(d) != "2/1" ||
							proxyText(d) != "enabled=true type=http address="+fakeHTTPProxy+" username=tf-acc" ||
							d["template"] != nil {
							return fmt.Errorf("Destination %v", d)
						}
						return nil
					}),
					expectSecretWrites(t, c, &id, "/proxy/password", 1)),
			},
			{
				PreConfig: func() {
					changeDestination(t, c, id, func(in map[string]any) {
						in["name"] = name + "-by-hand"
						in["limiter"] = map[string]any{"limit": 9, "per_seconds": 1}
					})
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(webhookResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkDestination(t, c, &id, func(d map[string]any) error {
					if d["name"] != name || limiterText(d) != "2/1" {
						return fmt.Errorf("Destination %v after the apply", d)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccWebhookDestination_secretWriteOnly: secrets_wo with secrets_wo_version never reaches the state; another
// value without a new version sends nothing, and a new version sends it again (C-33.FR-10).
func TestAccWebhookDestination_secretWriteOnly(t *testing.T) {
	c := accTest(t)
	name, first, second := "tf-acc-"+randomString(8), "tf-acc-"+randomString(16), "tf-acc-"+randomString(16)
	config := func(value string, version int) string {
		return webhookDestinationConfig(name, fmt.Sprintf(`
  mode               = "events"
  secrets_wo         = { api_key = %q }
  secrets_wo_version = %d
`, value, version)+webhookEvents)
	}
	var id string
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config(first, 1),
				Check: helperresource.ComposeTestCheckFunc(captureID(webhookResource, &id), stateLacks(first),
					helperresource.TestCheckNoResourceAttr(webhookResource, "secrets_wo.%"),
					expectSecrets(t, c, &id, "api_key"), expectSecretWrites(t, c, &id, "/secrets/api_key", 1)),
			},
			{
				Config: config(second, 1),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				Check: expectSecretWrites(t, c, &id, "/secrets/api_key", 1),
			},
			{
				Config: config(second, 2),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(first), stateLacks(second),
					expectSecretWrites(t, c, &id, "/secrets/api_key", 2)),
			},
		},
	})
}

// TestAccWebhookDestination_secretBoth: setting the Secrets both ways fails validation (C-33.FR-10).
func TestAccWebhookDestination_secretBoth(t *testing.T) {
	accTest(t)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{{
			Config: webhookDestinationConfig("tf-acc-both", `
  mode               = "events"
  secrets            = { a = "1" }
  secrets_wo         = { a = "2" }
  secrets_wo_version = 1
`+webhookEvents),
			PlanOnly:    true,
			ExpectError: spaced("Conflicting Secret attributes"),
		}},
	})
}

// TestAccWebhookDestination_concurrentChange: the saved plan of a change of the Secrets only meets a Secret set
// through the API after the plan: the apply fails with the error of C-33.FR-8 and deletes nothing; a new plan and
// apply succeed (C-33.FR-8, AC-6).
func TestAccWebhookDestination_concurrentChange(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	two := webhookDestinationConfig(name, `
  mode    = "events"
  secrets = { api_key = "k1", region = "eu" }
`+webhookEvents)
	one := webhookDestinationConfig(name, `
  mode    = "events"
  secrets = { api_key = "k1" }
`+webhookEvents)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: two, Check: captureID(webhookResource, &id)},
			{
				Config: one,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(webhookResource, plancheck.ResourceActionUpdate),
					changeBetweenPlanAndApply(func() { setSecretByHand(t, c, id, "ui") }),
				}},
				ExpectError: spaced(fmt.Sprintf(`outgoing webhook Destination "%s" changed in Muster since Terraform `+
					`last read it`, name)),
			},
			{
				PreConfig: func() {
					if got := destinationSecrets(t, c, id); !slices.Equal(got, []string{"api_key", "region", "ui"}) {
						t.Fatalf("the failed apply changed the Secrets: %v", got)
					}
				},
				Config: one,
				Check:  expectSecrets(t, c, &id, "api_key"),
			},
		},
	})
}

// TestAccWebhookDestination_badTemplate: a request template that fails the server's dry run is refused with its code
// template_syntax and its line (C-33.FR-7); TestWebhookDestinationResource_template checks that the diagnostic is at
// template.create.body.
func TestAccWebhookDestination_badTemplate(t *testing.T) {
	accTest(t)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{{
			Config: webhookDestinationConfig("tf-acc-"+randomString(8), `
  mode = "template"
  template = {
    create = { method = "POST", url = "http://127.0.0.1:19999/m", body = "{\"text\":\"{{ .Labels\"}" }
    update = { method = "PUT", url = "http://127.0.0.1:19999/m" }
  }
`),
			ExpectError: regexp.MustCompile(`(?s)Cannot create outgoing webhook Destination.*template_syntax\),\s+line\s+1`),
		}},
	})
}

// TestAccWebhookDestination_import: imported by its public_id, the Destination plans no change but the Secrets that
// the configuration holds; its Signing secret, shown once, stays unknown (C-33.FR-9, FR-10, AC-7).
func TestAccWebhookDestination_import(t *testing.T) {
	c := accTest(t)
	var id string
	config := webhookDestinationConfig("tf-acc-"+randomString(8), `
  mode    = "events"
  secrets = { api_key = "k1" }
  proxy   = { username = "tf-acc", password = "p" }
`+webhookEvents)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(webhookResource, &id)},
			{
				Config: config, ResourceName: webhookResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID, ExpectNonEmptyPlan: true,
				ImportPlanChecks: helperresource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(webhookResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: webhookResource, attributes: []string{"secrets", "proxy"}},
					proxyOnlyPassword{address: webhookResource},
					plancheck.ExpectKnownValue(webhookResource, tfjsonpath.New("signing_secret"), knownvalue.Null()),
				}},
			},
			{
				Config: config, ResourceName: webhookResource, ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"secrets", "proxy.password", "signing_secret"},
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if v := states[0].Attributes["signing_secret"]; v != "" {
						return fmt.Errorf("the imported signing_secret is %q", v)
					}
					return nil
				},
			},
		},
	})
}

// TestAccWebhookDestination_oldCLI runs only in the job old-cli, on Terraform 1.10 and OpenTofu 1.10: secrets_wo and
// proxy.password_wo fail validation naming Terraform 1.11 and OpenTofu 1.11, and secrets applies (C-33.FR-10).
func TestAccWebhookDestination_oldCLI(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             destinationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: webhookDestinationConfig(name, `
  mode               = "events"
  secrets_wo         = { api_key = "k1" }
  secrets_wo_version = 1
`+webhookEvents),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)secrets_wo is write-only.*needs Terraform 1.11 or OpenTofu 1.11`),
			},
			{
				Config: webhookDestinationConfig(name, `
  mode  = "events"
  proxy = { password_wo = "p", password_wo_version = 1 }
`+webhookEvents),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)needs Terraform 1.11 or OpenTofu 1.11`),
			},
			{
				Config: webhookDestinationConfig(name, `
  mode    = "events"
  secrets = { api_key = "k1" }
`+webhookEvents),
				Check: helperresource.ComposeTestCheckFunc(captureID(webhookResource, &id),
					expectSecrets(t, c, &id, "api_key")),
			},
		},
	})
}
