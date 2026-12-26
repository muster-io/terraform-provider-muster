// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/oapi-codegen/nullable"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

func organizationObject() map[string]any {
	mention := map[string]any{"kind": "mention", "available": true, "gateway": nil, "unavailable_reason": nil}
	wait := map[string]any{"kind": "wait", "wait_seconds": 300, "available": true, "gateway": nil,
		"unavailable_reason": nil}
	return map[string]any{
		"id": "RG0000000000001", "name": "Muster", "time_zone": "UTC", "workday_start": "09:00",
		"workday_end": "18:00", "week_start": "monday",
		"working_days": []any{"monday", "tuesday", "wednesday", "thursday", "friday"},
		"buttons":      map[string]any{"all": true}, "team_label": "team", "severity_label": "severity",
		"severity_mapping": []any{map[string]any{"value": "critical", "level": "critical"}},
		"severity_styles": []any{map[string]any{"level": "critical", "emoji": ":red_circle:",
			"color": "#d32f2f"}},
		"critical_is_urgent": true, "instance_labels": []any{"instance"},
		"retention": map[string]any{"stored_snapshots_days": 30, "alert_details_days": 90,
			"alert_group_summaries_days": 365, "audit_log_days": 365},
		"totp_required": "nobody", "oidc_token_grace_seconds": 604800,
		"notification_rules": map[string]any{"normal": []any{mention},
			"important": []any{mention, wait, mention}},
		"outgoing_heartbeat": map[string]any{"url_status": secretStatus(false),
			"proxy": map[string]any{"enabled": false, "username": nil, "password_status": secretStatus(false)}},
		"working_hours": map[string]any{"days": []any{"monday"}, "start": "09:00", "end": "18:00",
			"time_zone": "UTC"},
		"managed_by": nil,
	}
}

func organizationHarness(t *testing.T) *harness {
	return newHarness(t, "muster_organization", "/organization", organizationObject())
}

var exampleRules = map[string]any{
	"normal": []any{map[string]any{"kind": "mention"}},
	"important": []any{map[string]any{"kind": "mention"}, map[string]any{"kind": "wait", "wait_seconds": 300},
		map[string]any{"kind": "mention"}},
}

func TestOrganizationResource_schema(t *testing.T) {
	h := organizationHarness(t)
	for _, name := range []string{"name", "time_zone", "workday_start", "workday_end", "week_start", "working_days", "message_status_styles", "message_label_exclusions", "default_message_profile_id",
		"buttons", "team_label", "severity_label", "severity_mapping", "severity_styles", "instance_labels",
		"retention", "totp_required", "oidc_token_grace_seconds", "notification_rules", "outgoing_heartbeat"} {
		a, ok := h.sch.Attributes[name]
		if !ok || !a.IsOptional() || a.IsRequired() {
			t.Errorf("%s: not an optional attribute", name)
		}
		if name != "outgoing_heartbeat" && !a.IsComputed() {
			t.Errorf("%s: not computed", name)
		}
	}
	if a := h.sch.Attributes["managed_by"]; a == nil || !a.IsComputed() || a.IsOptional() {
		t.Error("managed_by must be read-only")
	}
	for _, name := range []string{"id", "critical_is_urgent", "working_hours"} {
		if _, ok := h.sch.Attributes[name]; ok {
			t.Errorf("%s is an attribute", name)
		}
	}
	heartbeat := h.sch.Attributes["outgoing_heartbeat"].(schema.SingleNestedAttribute).Attributes
	if !heartbeat["url"].IsSensitive() || heartbeat["url"].IsWriteOnly() || !heartbeat["url_wo"].IsWriteOnly() {
		t.Error("outgoing_heartbeat.url is not a Secret pair")
	}
	proxy := heartbeat["proxy"].(schema.SingleNestedAttribute).Attributes
	if !proxy["password"].IsSensitive() || !proxy["password_wo"].IsWriteOnly() {
		t.Error("outgoing_heartbeat.proxy.password is not a Secret pair")
	}
}

func TestOrganizationResource_adopt(t *testing.T) {
	h := organizationHarness(t)
	state, diags := h.create(map[string]any{"name": "Example Org", "notification_rules": exampleRules})
	mustOK(t, diags)

	w := h.fake.lastWrite()
	if w.ifMatch != `"1"` {
		t.Fatalf("adopted with If-Match %s, not the ETag of its read", w.ifMatch)
	}
	for keys, want := range map[[2]string]any{
		{"name"}: "Example Org", {"managed_by"}: "terraform", {"time_zone"}: "UTC", {"team_label"}: "team",
		{"retention", "audit_log_days"}: 365.0, {"outgoing_heartbeat", "proxy"}: map[string]any{"enabled": false},
	} {
		k := []string{keys[0]}
		if keys[1] != "" {
			k = append(k, keys[1])
		}
		if got, _ := lookup(w.body, k...); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("body %v: %v, want %v", k, got, want)
		}
	}
	for _, k := range [][]string{{"critical_is_urgent"}, {"working_hours"}, {"id"}, {"outgoing_heartbeat", "url"}} {
		if _, ok := lookup(w.body, k...); ok {
			t.Errorf("body has %v", k)
		}
	}
	important, _ := lookup(w.body, "notification_rules", "important")
	if fmt.Sprint(important) != "[map[kind:mention] map[kind:wait wait_seconds:300] map[kind:mention]]" {
		t.Errorf("important rule %v", important)
	}

	if got := stringAt(t, state, path.Root("time_zone")); got.ValueString() != "UTC" {
		t.Errorf("time_zone %s not read into the state", got)
	}
	if got := attribute[types.Int64](t, state, path.Root("retention").AtName("audit_log_days")); got.ValueInt64() != 365 {
		t.Errorf("retention %s", got)
	}
	if got := stringAt(t, state, path.Root("etag")); got.ValueString() != `"2"` {
		t.Errorf("etag %s", got)
	}
	if got := attribute[types.Object](t, state, path.Root("outgoing_heartbeat")); !got.IsNull() {
		t.Errorf("outgoing_heartbeat %s read into the state", got)
	}
	if got := attribute[types.List](t, state, path.Root("buttons").AtName("items")); !got.IsNull() {
		t.Errorf("buttons.items %s", got)
	}

	// A change through the API reaches the state on the next refresh.
	h.fake.set("time_zone", "Asia/Tokyo")
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("time_zone")); got.ValueString() != "Asia/Tokyo" {
		t.Errorf("time_zone %s after a refresh", got)
	}
}

func TestOrganizationResource_settings(t *testing.T) {
	h := organizationHarness(t)
	state, diags := h.create(map[string]any{
		"workday_start": "08:00", "workday_end": "17:00", "week_start": "sunday",
		"working_days": []any{"sunday", "monday"}, "team_label": "squad", "severity_label": "level",
		"severity_mapping": []any{map[string]any{"value": "p1", "level": "critical"}},
		"severity_styles":  []any{map[string]any{"level": "info", "emoji": ":blue_circle:", "color": "#0000ff"}},
		"instance_labels":  []any{"host", "pod"},
		"retention":        map[string]any{"audit_log_days": 400},
		"totp_required":    "everyone", "oidc_token_grace_seconds": 3600,
		"buttons": map[string]any{"all": false, "items": []any{
			map[string]any{"button": "acknowledge"},
			map[string]any{"button": "snooze", "snooze_seconds": 3600},
			map[string]any{"button": "snooze_preset", "preset": "tomorrow"},
		}},
		"notification_rules": map[string]any{"normal": []any{map[string]any{"kind": "call",
			"gateway_id": "CN0000000000001"}}},
	})
	mustOK(t, diags)
	body := h.fake.lastWrite().body
	for k, want := range map[string]string{
		"workday_start": "08:00", "workday_end": "17:00", "week_start": "sunday",
		"team_label": "squad", "severity_label": "level", "severity_mapping": "[map[level:critical value:p1]]",
		"instance_labels": "[host pod]", "totp_required": "everyone", "oidc_token_grace_seconds": "3600",
		"retention": "map[alert_details_days:90 alert_group_summaries_days:365 audit_log_days:400 " +
			"stored_snapshots_days:30]",
		"buttons": "map[all:false items:[map[button:acknowledge] map[button:snooze snooze_seconds:3600] " +
			"map[button:snooze_preset preset:tomorrow]]]",
		"notification_rules": "map[important:[map[kind:mention] map[kind:wait wait_seconds:300] " +
			"map[kind:mention]] normal:[map[gateway_id:CN0000000000001 kind:call]]]",
		"severity_styles": "[map[color:#0000ff emoji::blue_circle: level:info]]",
	} {
		if got := fmt.Sprint(body[k]); got != want {
			t.Errorf("body %s: %s, want %s", k, got, want)
		}
	}
	items := attribute[types.List](t, state, path.Root("buttons").AtName("items"))
	if len(items.Elements()) != 3 {
		t.Errorf("buttons.items %s", items)
	}
	if got := attribute[types.Int64](t, state, path.Root("retention").AtName("alert_details_days")); got.ValueInt64() != 90 {
		t.Errorf("alert_details_days %s", got)
	}
}

// TestOrganizationResource_workingDays: Muster stores the days in the order of the week, each once, which a set
// compares equal to the days of the configuration in any order.
func TestOrganizationResource_workingDays(t *testing.T) {
	h := organizationHarness(t)
	if _, isSet := h.sch.Attributes["working_days"].(schema.SetAttribute); !isSet {
		t.Fatal("working_days is not a set")
	}
	state, diags := h.create(map[string]any{"working_days": []any{"sunday", "saturday"}})
	mustOK(t, diags)
	sent, _ := h.fake.lastWrite().body["working_days"].([]any)
	if len(sent) != 2 || !slices.Contains(sent, any("saturday")) || !slices.Contains(sent, any("sunday")) {
		t.Fatalf("working_days sent %v", sent)
	}
	if got := fmt.Sprint(h.fake.object["working_days"]); got != "[saturday sunday]" {
		t.Fatalf("the fake stored %s", got)
	}
	planned := types.SetValueMust(types.StringType, []attr.Value{types.StringValue("sunday"),
		types.StringValue("saturday")})
	if got := attribute[types.Set](t, state, path.Root("working_days")); !got.Equal(planned) {
		t.Fatalf("working_days %s, planned %s", got, planned)
	}
}

// TestOrganizationResource_callGateway: a call without a gateway_id is planned unknown, is sent without one, and takes
// the gateway Muster chose; one with a gateway_id sends it.
func TestOrganizationResource_callGateway(t *testing.T) {
	h := organizationHarness(t)
	gatewayAt := func(state tfsdk.State, rule string, i int) types.String {
		return stringAt(t, state, path.Root("notification_rules").AtName(rule).AtListIndex(i).AtName("gateway_id"))
	}
	state, diags := h.create(map[string]any{"notification_rules": map[string]any{
		"normal": []any{map[string]any{"kind": "call", "gateway_id": unknownString},
			map[string]any{"kind": "mention"}},
		"important": []any{map[string]any{"kind": "call", "gateway_id": "CN0000000000002"}},
	}})
	mustOK(t, diags)
	body := h.fake.lastWrite().body
	if got, _ := lookup(body, "notification_rules", "normal"); fmt.Sprint(got) != "[map[kind:call] map[kind:mention]]" {
		t.Fatalf("normal sent %v", got)
	}
	if got, _ := lookup(body, "notification_rules", "important"); fmt.Sprint(got) !=
		"[map[gateway_id:CN0000000000002 kind:call]]" {
		t.Fatalf("important sent %v", got)
	}
	if got := gatewayAt(state, "normal", 0); got.ValueString() != fakeGateway {
		t.Fatalf("the call took %s", got)
	}
	if got := gatewayAt(state, "normal", 1); !got.IsNull() {
		t.Fatalf("the mention has the gateway %s", got)
	}
	if got := gatewayAt(state, "important", 0); got.ValueString() != "CN0000000000002" {
		t.Fatalf("the configured gateway became %s", got)
	}
}

// TestCallGateway: the plan modifier of gateway_id keeps the gateway of a call that was a call, plans null for any
// other action, leaves the gateway of a new call to Muster, and never overrides the configuration.
func TestCallGateway(t *testing.T) {
	h := organizationHarness(t)
	ctx := h.ctx
	rules := h.sch.Attributes["notification_rules"].(schema.SingleNestedAttribute)
	normal := rules.Attributes["normal"].(schema.ListNestedAttribute)
	modifier := normal.NestedObject.Attributes["gateway_id"].(schema.StringAttribute).PlanModifiers[0]
	if modifier.Description(ctx) == "" || modifier.MarkdownDescription(ctx) != modifier.Description(ctx) {
		t.Fatal("no description")
	}
	actions := func(items ...map[string]any) map[string]any {
		list := make([]any, 0, len(items))
		for _, it := range items {
			list = append(list, it)
		}
		return map[string]any{"etag": `"1"`, "notification_rules": map[string]any{"normal": list,
			"important": []any{}}}
	}
	priorCall := map[string]any{"kind": "call", "gateway_id": "CN0000000000001"}
	prior := tfsdk.State{Schema: h.sch, Raw: tfValue(t, h.typ, actions(priorCall, map[string]any{"kind": "mention"}))}
	plan := tfsdk.Plan{Schema: h.sch, Raw: tfValue(t, h.typ, actions(
		map[string]any{"kind": "call", "gateway_id": unknownString},
		map[string]any{"kind": "call", "gateway_id": unknownString},
		map[string]any{"kind": "wait", "gateway_id": unknownString, "wait_seconds": 60},
	))}
	config := tfsdk.Config{Schema: h.sch, Raw: tfValue(t, h.typ, actions(
		map[string]any{"kind": "call"}, map[string]any{"kind": "call"},
		map[string]any{"kind": "wait", "wait_seconds": 60},
	))}
	run := func(state tfsdk.State, i int, configValue types.String) types.String {
		p := path.Root("notification_rules").AtName("normal").AtListIndex(i).AtName("gateway_id")
		var stateValue types.String
		_ = state.GetAttribute(ctx, p, &stateValue)
		req := planmodifier.StringRequest{Path: p, Plan: plan, State: state, Config: config,
			ConfigValue: configValue, PlanValue: types.StringUnknown(), StateValue: stateValue}
		resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
		modifier.PlanModifyString(ctx, req, resp)
		mustOK(t, resp.Diagnostics)
		return resp.PlanValue
	}
	if got := run(prior, 0, types.StringNull()); got.ValueString() != "CN0000000000001" {
		t.Fatalf("a call that stays a call: %s", got)
	}
	if got := run(prior, 1, types.StringNull()); !got.IsUnknown() {
		t.Fatalf("a mention that becomes a call: %s", got)
	}
	if got := run(prior, 2, types.StringNull()); !got.IsNull() {
		t.Fatalf("a wait: %s", got)
	}
	if got := run(h.nullState(), 0, types.StringNull()); !got.IsUnknown() {
		t.Fatalf("a call on create: %s", got)
	}
	if got := run(prior, 0, types.StringValue("CN0000000000009")); !got.IsUnknown() {
		t.Fatalf("a configured gateway was replaced: %s", got)
	}
}

func TestOrganizationResource_heartbeatURL(t *testing.T) {
	h := organizationHarness(t)
	url := "https://hb.example.org/ping/secret-1"
	state, diags := h.create(map[string]any{"name": "Example Org"})
	mustOK(t, diags)

	// The sensitive URL is sent when it is set, stored in the state and not sent again while it is unchanged.
	state, diags = h.update(state, map[string]any{"outgoing_heartbeat": map[string]any{"url": url}})
	mustOK(t, diags)
	if got, _ := lookup(h.fake.lastWrite().body, "outgoing_heartbeat", "url"); got != url {
		t.Fatalf("url sent %v", got)
	}
	if got := stringAt(t, state, path.Root("outgoing_heartbeat").AtName("url")); got.ValueString() != url {
		t.Fatalf("url in the state %s", got)
	}
	state, diags = h.update(state, map[string]any{"outgoing_heartbeat": map[string]any{"url": url}})
	mustOK(t, diags)
	if _, sent := lookup(h.fake.lastWrite().body, "outgoing_heartbeat", "url"); sent {
		t.Fatal("an unchanged url was sent again")
	}

	// A URL cleared in Muster leaves the state on the next refresh, so that the next apply sets it again.
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("outgoing_heartbeat").AtName("url")); got.ValueString() != url {
		t.Fatalf("a refresh dropped a url that is set: %s", got)
	}
	hb, _ := h.fake.object["outgoing_heartbeat"].(map[string]any)
	hb["url_status"] = secretStatus(false)
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("outgoing_heartbeat").AtName("url")); !got.IsNull() {
		t.Fatalf("a url cleared in Muster stayed in the state: %s", got)
	}
	state, diags = h.update(state, map[string]any{"outgoing_heartbeat": map[string]any{"url": url}})
	mustOK(t, diags)
	if got, _ := lookup(h.fake.lastWrite().body, "outgoing_heartbeat", "url"); got != url {
		t.Fatalf("a url cleared in Muster was not sent again: %v", got)
	}

	// The write-only URL is sent when its version changes, and never stored.
	wo := map[string]any{"outgoing_heartbeat": map[string]any{"url_wo": url + "-wo", "url_wo_version": 1}}
	state, diags = h.update(state, wo)
	mustOK(t, diags)
	if got, _ := lookup(h.fake.lastWrite().body, "outgoing_heartbeat", "url"); got != url+"-wo" {
		t.Fatalf("write-only url sent %v", got)
	}
	if got := stringAt(t, state, path.Root("outgoing_heartbeat").AtName("url_wo")); !got.IsNull() {
		t.Fatalf("write-only url in the state: %s", got)
	}
	writes := h.fake.writeCount()
	state, diags = h.update(state, wo)
	mustOK(t, diags)
	if _, sent := lookup(h.fake.lastWrite().body, "outgoing_heartbeat", "url"); sent || h.fake.writeCount() != writes+1 {
		t.Fatal("the same version sent the write-only url again")
	}
	_, diags = h.update(state, map[string]any{"outgoing_heartbeat": map[string]any{"url_wo": url + "-2",
		"url_wo_version": 2}})
	mustOK(t, diags)
	if got, _ := lookup(h.fake.lastWrite().body, "outgoing_heartbeat", "url"); got != url+"-2" {
		t.Fatalf("version 2 sent %v", got)
	}
}

func TestOrganizationResource_heartbeatProxy(t *testing.T) {
	h := organizationHarness(t)
	state, diags := h.create(map[string]any{"outgoing_heartbeat": map[string]any{"proxy": map[string]any{
		"enabled": true, "type": "http", "address": "127.0.0.1:18091", "username": "hb", "password": "pw"}}})
	mustOK(t, diags)
	proxy, _ := lookup(h.fake.lastWrite().body, "outgoing_heartbeat", "proxy")
	if fmt.Sprint(proxy) != "map[address:127.0.0.1:18091 enabled:true password:pw type:http username:hb]" {
		t.Fatalf("proxy sent %v", proxy)
	}
	p := path.Root("outgoing_heartbeat").AtName("proxy")
	if got := stringAt(t, state, p.AtName("type")); got.ValueString() != "http" {
		t.Fatalf("proxy type %s", got)
	}
	hb, _ := h.fake.object["outgoing_heartbeat"].(map[string]any)
	hb["proxy"].(map[string]any)["password_status"] = secretStatus(false)
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, p.AtName("password")); !got.IsNull() {
		t.Fatalf("a password cleared in Muster stayed in the state: %s", got)
	}
	if got := stringAt(t, state, p.AtName("username")); got.ValueString() != "hb" {
		t.Fatalf("username %s", got)
	}
}

func TestOrganizationResource_release(t *testing.T) {
	h := organizationHarness(t)
	state, diags := h.create(map[string]any{"name": "Example Org"})
	mustOK(t, diags)
	diags = h.delete(state)
	mustOK(t, diags)
	w := h.fake.lastWrite()
	if mark, ok := w.body["managed_by"]; !ok || mark != nil || w.ifMatch != `"2"` || w.body["name"] != "Example Org" {
		t.Fatalf("release wrote %v with If-Match %s", w.body, w.ifMatch)
	}
	if got := warningSummaries(diags); len(got) != 1 ||
		got[0] != "Organization stays in Muster; Terraform no longer manages it." {
		t.Fatalf("warnings %q", got)
	}
}

func TestOrganizationResource_import(t *testing.T) {
	h := organizationHarness(t)
	state, diags := h.importAndRead("anything")
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("name")); got.ValueString() != "Muster" {
		t.Fatalf("name %s", got)
	}
	if got := stringAt(t, state, path.Root("etag")); got.ValueString() != `"1"` {
		t.Fatalf("etag %s", got)
	}
	if got := attribute[types.Object](t, state, path.Root("outgoing_heartbeat")); !got.IsNull() {
		t.Fatalf("outgoing_heartbeat %s", got)
	}
	if h.fake.writeCount() != 0 {
		t.Fatal("an import wrote")
	}
}

func TestOrganizationResource_errors(t *testing.T) {
	h := organizationHarness(t)
	h.fake.failNext(http.MethodPut, http.StatusUnprocessableEntity, "/retention/alert_details_days")
	_, diags := h.create(map[string]any{"retention": map[string]any{"alert_details_days": 999}})
	errorAt(t, diags, path.Root("retention").AtName("alert_details_days"), "invalid_format")

	h.fake.failNext(http.MethodGet, http.StatusForbidden, "")
	_, diags = h.create(map[string]any{"name": "x"})
	hasError(t, diags, `Cannot read Organization "x"`)

	state, diags := h.create(map[string]any{"name": "Example Org"})
	mustOK(t, diags)
	h.fake.set("name", "Changed")
	_, diags = h.update(state, map[string]any{"name": "Example Org"})
	hasError(t, diags, `Organization "Example Org" changed in Muster since Terraform last read it`)
	hasError(t, h.delete(state), "changed in Muster since Terraform last read it")

	h.fake.failNext(http.MethodGet, http.StatusNotFound, "")
	state, diags = h.read(state)
	if diags.HasError() || !state.Raw.IsNull() {
		t.Fatalf("a 404 kept the resource: %v", diags)
	}
}

func TestOrganizationResource_validate(t *testing.T) {
	h := organizationHarness(t)
	wo := map[string]any{"outgoing_heartbeat": map[string]any{"url_wo": "https://hb", "url_wo_version": 1,
		"proxy": map[string]any{"password_wo": "pw", "password_wo_version": 1}}}
	diags := h.validate(wo, false)
	errorAt(t, diags, path.Root("outgoing_heartbeat").AtName("url_wo"), "Terraform 1.11 or OpenTofu 1.11")
	errorAt(t, diags, path.Root("outgoing_heartbeat").AtName("proxy").AtName("password_wo"),
		"Terraform 1.11 or OpenTofu 1.11")
	mustOK(t, h.validate(wo, true))
	mustOK(t, h.validate(map[string]any{"outgoing_heartbeat": map[string]any{"url": "https://hb"}}, false))
	mustOK(t, h.validate(map[string]any{}, false))
}

const organizationResource = "muster_organization.this"

func readOrganization(t *testing.T, c *client.Client) (*gen.Organization, string) {
	t.Helper()
	resp, err := c.GetOrganizationWithResponse(cleanupContext())
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	return resp.JSON200, client.ETag(resp.HTTPResponse)
}

// changeOrganization changes the Organization behind Terraform's back, keeping its mark.
func changeOrganization(t *testing.T, c *client.Client, change func(in *gen.OrganizationInput)) {
	t.Helper()
	o, etag := readOrganization(t, c)
	in := roundTrip[gen.OrganizationInput](t, o)
	in.ManagedBy = nil
	change(&in)
	resp, err := c.UpdateOrganizationWithResponse(cleanupContext(), &gen.UpdateOrganizationParams{IfMatch: etag}, in)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

// keepOrganization puts the Organization back as it is now when the test ends: the settings, the Secrets of the
// Outgoing heartbeat when they are unset now, and no mark.
func keepOrganization(t *testing.T, c *client.Client) *gen.Organization {
	t.Helper()
	before, _ := readOrganization(t, c)
	t.Cleanup(func() {
		changeOrganization(t, c, func(in *gen.OrganizationInput) {
			*in = roundTrip[gen.OrganizationInput](t, before)
			in.ManagedBy.SetNull()
			if !before.OutgoingHeartbeat.UrlStatus.Set {
				in.OutgoingHeartbeat.Url.SetNull()
			}
			if s := before.OutgoingHeartbeat.Proxy.PasswordStatus; s == nil || !s.Set {
				in.OutgoingHeartbeat.Proxy.Password.SetNull()
			}
		})
	})
	return before
}

func organizationConfig(body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_organization" "this" {
%s
}
`, body)
}

func checkOrganization(t *testing.T, c *client.Client, check func(o *gen.Organization) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		o, _ := readOrganization(t, c)
		return check(o)
	}
}

func markedBy(mark nullable.Nullable[string]) string {
	if !mark.IsSpecified() || mark.IsNull() {
		return "null"
	}
	return mark.MustGet()
}

func actionsText(actions []gen.NotificationRuleAction) string {
	out := ""
	for _, a := range actions {
		out += string(a.Kind)
		if a.WaitSeconds != nil {
			out += fmt.Sprintf("(%d)", *a.WaitSeconds)
		}
		out += " "
	}
	return out
}

// createUser creates a responder with a login of its own, deleted when the test ends.
func createUser(t *testing.T, c *client.Client, prefix string) string {
	t.Helper()
	login := prefix + "-" + randomString(8)
	resp, err := c.CreateUserWithResponse(t.Context(), gen.UserCreate{Name: login, Login: login, Role: "responder"})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	id := resp.JSON201.User.Id
	t.Cleanup(func() {
		_, _ = c.DeleteUserWithResponse(cleanupContext(), id, &gen.DeleteUserParams{})
	})
	return id
}

func userRules(t *testing.T, c *client.Client, id string) (*gen.NotificationRules, string) {
	t.Helper()
	resp, err := c.GetUserNotificationRulesWithResponse(cleanupContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	return resp.JSON200, client.ETag(resp.HTTPResponse)
}

// TestAccOrganization_adopt: a configuration with only name and notification_rules adopts the Organization; every
// other setting keeps its value and is read into the state, a second plan shows no change, the default rules reach a
// User without rules of their own and leave a User's own rules alone (C-33.FR-13, FR-14, AC-12).
func TestAccOrganization_adopt(t *testing.T) {
	c := accTest(t)
	before := keepOrganization(t, c)
	follower := createUser(t, c, "tf-acc-follower")
	own := createUser(t, c, "tf-acc-own")
	ownRules, etag := userRules(t, c, own)
	mention := []gen.NotificationRuleAction{{Kind: "mention"}}
	resp, err := c.UpdateUserNotificationRulesWithResponse(t.Context(), own,
		&gen.UpdateUserNotificationRulesParams{IfMatch: etag},
		gen.NotificationRulesUpdate{State: gen.NotificationRulesStateCustom, Normal: &mention, Important: &mention})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	if ownRules.State != gen.NotificationRulesStateOrganization {
		t.Fatalf("a new User's rules are %s", ownRules.State)
	}

	name := "Example Org " + randomString(6)
	config := organizationConfig(fmt.Sprintf(`
  name = %q
  notification_rules = {
    normal    = [{ kind = "mention" }, { kind = "wait", wait_seconds = 60 }, { kind = "mention" }]
    important = [{ kind = "mention" }, { kind = "wait", wait_seconds = 120 }, { kind = "mention" }]
  }
`, name))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(organizationResource, plancheck.ResourceActionCreate),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					checkOrganization(t, c, func(o *gen.Organization) error {
						if o.Name != name || markedBy(o.ManagedBy) != "terraform" {
							return fmt.Errorf("name %q, managed_by %s", o.Name, markedBy(o.ManagedBy))
						}
						if got := actionsText(o.NotificationRules.Normal) + "/ " +
							actionsText(o.NotificationRules.Important); got !=
							"mention wait(60) mention / mention wait(120) mention " {
							return fmt.Errorf("rules %s", got)
						}
						return sameJSON(t, "the settings left out", before, o, "name", "notification_rules",
							"managed_by", "etag")
					}),
					func(*terraform.State) error {
						rules, _ := userRules(t, c, follower)
						if rules.State != gen.NotificationRulesStateOrganization ||
							actionsText(rules.Normal) != "mention wait(60) mention " {
							return fmt.Errorf("a User without rules of their own: %s %s", rules.State,
								actionsText(rules.Normal))
						}
						rules, _ = userRules(t, c, own)
						if rules.State != gen.NotificationRulesStateCustom || actionsText(rules.Normal) != "mention " ||
							actionsText(rules.Important) != "mention " {
							return fmt.Errorf("a User's own rules: %s %s", rules.State, actionsText(rules.Normal))
						}
						return nil
					},
				),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(organizationResource, tfjsonpath.New("time_zone"),
						knownvalue.StringExact(before.TimeZone)),
					statecheck.ExpectKnownValue(organizationResource, tfjsonpath.New("team_label"),
						knownvalue.StringExact(before.TeamLabel)),
					statecheck.ExpectKnownValue(organizationResource,
						tfjsonpath.New("retention").AtMapKey("audit_log_days"),
						knownvalue.Int64Exact(int64(before.Retention.AuditLogDays))),
					statecheck.ExpectKnownValue(organizationResource, tfjsonpath.New("outgoing_heartbeat"),
						knownvalue.Null()),
				},
			},
			{
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
		},
	})
}

// TestAccOrganization_destroy: destroying the resource changes no setting, clears managed_by and leaves the
// Organization in Muster (C-33.FR-14, AC-2); the warning's text is TestOrganizationResource_release's.
func TestAccOrganization_destroy(t *testing.T) {
	c := accTest(t)
	keepOrganization(t, c)
	var applied *gen.Organization
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{{
			Config: organizationConfig(`
  name      = "Example Org destroy"
  time_zone = "Europe/Berlin"
`),
			Check: func(*terraform.State) error {
				applied, _ = readOrganization(t, c)
				if markedBy(applied.ManagedBy) != "terraform" {
					return fmt.Errorf("managed_by %s after the apply", markedBy(applied.ManagedBy))
				}
				return nil
			},
		}},
		CheckDestroy: func(*terraform.State) error {
			o, _ := readOrganization(t, c)
			if markedBy(o.ManagedBy) != "null" {
				return fmt.Errorf("managed_by %s after the destroy", markedBy(o.ManagedBy))
			}
			return sameJSON(t, "the Organization", applied, o, "managed_by", "etag")
		},
	})
}

// TestAccOrganization_drift: a time_zone changed through the API shows in the next plan and the apply undoes it; a
// setting that the configuration leaves out follows Muster without a difference; critical_is_urgent, working_hours
// and id are not attributes (C-33.FR-7, AC-5).
func TestAccOrganization_drift(t *testing.T) {
	c := accTest(t)
	before := keepOrganization(t, c)
	config := organizationConfig(`
  name      = "Example Org drift"
  time_zone = "Europe/Berlin"
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: config,
				Check:  noAttributes(organizationResource, "critical_is_urgent", "working_hours", "id"),
			},
			{
				PreConfig: func() {
					changeOrganization(t, c, func(in *gen.OrganizationInput) { in.TimeZone = "Asia/Tokyo" })
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(organizationResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue(organizationResource, tfjsonpath.New("time_zone"),
						knownvalue.StringExact("Europe/Berlin")),
				}},
				Check: checkOrganization(t, c, func(o *gen.Organization) error {
					if o.TimeZone != "Europe/Berlin" {
						return fmt.Errorf("time_zone %s after the apply", o.TimeZone)
					}
					return nil
				}),
			},
			{
				PreConfig: func() {
					changeOrganization(t, c, func(in *gen.OrganizationInput) {
						in.OidcTokenGraceSeconds = before.OidcTokenGraceSeconds + 60
					})
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(organizationResource, tfjsonpath.New("oidc_token_grace_seconds"),
						knownvalue.Int64Exact(int64(before.OidcTokenGraceSeconds+60))),
				},
			},
		},
	})
}

// TestAccOrganization_normalized: values that Muster stores in its own form apply and plan no change: a call without
// a gateway_id takes the only Notification gateway of muster dev, "Example Gateway", and working days out of the
// order of the week come back in it.
func TestAccOrganization_normalized(t *testing.T) {
	c := accTest(t)
	keepOrganization(t, c)
	config := func(first string) string {
		return organizationConfig(fmt.Sprintf(`
  working_days = ["sunday", "saturday"]
  notification_rules = {
    normal    = [{ kind = "mention" }]
    important = [{ kind = %q }, { kind = "wait", wait_seconds = 300 }, { kind = "mention" }]
  }
`, first))
	}
	gateway := tfjsonpath.New("notification_rules").AtMapKey("important").AtSliceIndex(0).AtMapKey("gateway_id")
	called := helperresource.ComposeTestCheckFunc(checkOrganization(t, c, func(o *gen.Organization) error {
		days := fmt.Sprint(o.WorkingDays)
		if len(o.WorkingDays) != 2 || !slices.Contains(o.WorkingDays, "saturday") ||
			!slices.Contains(o.WorkingDays, "sunday") {
			return fmt.Errorf("working_days %s", days)
		}
		if first := o.NotificationRules.Important[0]; first.Kind != "call" || first.GatewayId == nil {
			return fmt.Errorf("the call %+v has no gateway", first)
		}
		return nil
	}))
	days := statecheck.ExpectKnownValue(organizationResource, tfjsonpath.New("working_days"),
		knownvalue.SetExact([]knownvalue.Check{knownvalue.StringExact("saturday"), knownvalue.StringExact("sunday")}))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: config("call"),
				Check:  called,
				ConfigStateChecks: []statecheck.StateCheck{days,
					statecheck.ExpectKnownValue(organizationResource, gateway, knownvalue.NotNull())},
			},
			{
				Config: config("call"),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: config("mention"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(organizationResource, gateway, knownvalue.Null())},
			},
			{
				Config: config("call"),
				Check:  called,
				ConfigStateChecks: []statecheck.StateCheck{days,
					statecheck.ExpectKnownValue(organizationResource, gateway, knownvalue.NotNull())},
			},
		},
	})
}

// TestAccOrganization_heartbeatURL: the URL of the Outgoing heartbeat as a Secret in both ways (C-33.FR-10): the
// sensitive one stays in the state, hidden in the plan, and is set again after Muster cleared it; the write-only one
// never reaches the state and is sent once per version; setting both fails validation.
func TestAccOrganization_heartbeatURL(t *testing.T) {
	c := accTest(t)
	keepOrganization(t, c)
	const action, pointer = "organization.updated", "/outgoing_heartbeat/url"
	url := "http://127.0.0.1:18093/heartbeat/tf-acc-" + randomString(8)
	before := secretChanges(t, c, action, pointer)
	urlStatus := func(set bool) helperresource.TestCheckFunc {
		return checkOrganization(t, c, func(o *gen.Organization) error {
			if o.OutgoingHeartbeat.UrlStatus.Set != set {
				return fmt.Errorf("url_status.set %v", o.OutgoingHeartbeat.UrlStatus.Set)
			}
			return nil
		})
	}
	sensitive := organizationConfig(fmt.Sprintf(`
  outgoing_heartbeat = {
    url = %q
  }
`, url))
	writeOnly := func(value string, version int) string {
		return organizationConfig(fmt.Sprintf(`
  outgoing_heartbeat = {
    url_wo         = %q
    url_wo_version = %d
  }
`, value, version))
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				// First, since the destroy at the end plans the configuration of the last step.
				Config: organizationConfig(fmt.Sprintf(`
  outgoing_heartbeat = {
    url            = %q
    url_wo         = %q
    url_wo_version = 3
  }
`, url, url)),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Conflicting Secret attributes`),
			},
			{
				Config: sensitive,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectSensitiveValue(organizationResource,
						tfjsonpath.New("outgoing_heartbeat").AtMapKey("url")),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					helperresource.TestCheckResourceAttr(organizationResource, "outgoing_heartbeat.url", url),
					urlStatus(true),
					expectSecretChanges(t, c, action, pointer, &before, 1),
				),
			},
			{
				PreConfig: func() {
					changeOrganization(t, c, func(in *gen.OrganizationInput) { in.OutgoingHeartbeat.Url.SetNull() })
				},
				Config: sensitive,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(organizationResource, plancheck.ResourceActionUpdate),
				}},
				Check: helperresource.ComposeTestCheckFunc(urlStatus(true),
					expectSecretChanges(t, c, action, pointer, &before, 3)),
			},
			{
				Config: writeOnly(url+"-wo", 1),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(url), urlStatus(true),
					expectSecretChanges(t, c, action, pointer, &before, 4)),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(organizationResource,
						tfjsonpath.New("outgoing_heartbeat").AtMapKey("url_wo"), knownvalue.Null()),
				},
			},
			{
				Config: writeOnly(url+"-wo", 1),
				Check:  expectSecretChanges(t, c, action, pointer, &before, 4),
			},
			{
				Config: writeOnly(url+"-wo2", 2),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(url),
					expectSecretChanges(t, c, action, pointer, &before, 5)),
			},
		},
	})
}

// TestAccOrganization_import: imported with any id, the Organization plans without changes (C-33.FR-9, AC-7).
func TestAccOrganization_import(t *testing.T) {
	c := accTest(t)
	keepOrganization(t, c)
	config := organizationConfig(`
  name = "Example Org import"
  notification_rules = {
    normal    = [{ kind = "mention" }]
    important = [{ kind = "mention" }, { kind = "wait", wait_seconds = 300 }, { kind = "mention" }]
  }
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: config},
			{
				Config:          config,
				ResourceName:    organizationResource,
				ImportState:     true,
				ImportStateKind: helperresource.ImportBlockWithID,
				ImportStateId:   "anything",
			},
			{
				Config:                               config,
				ResourceName:                         organizationResource,
				ImportState:                          true,
				ImportStateId:                        "organization",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "etag",
			},
		},
	})
}

func TestAccMessageProfileOrganization(t *testing.T) {
	c := accTest(t)
	before := keepOrganization(t, c)
	if before.DefaultMessageProfileId == nil || before.MessageStatusStyles == nil {
		t.Fatal("active Message profiles required")
	}
	next := builtinProfileID(t, c, "detailed")
	if next == *before.DefaultMessageProfileId {
		next = builtinProfileID(t, c, "compact")
	}
	omitted := organizationConfig("  name = " + fmt.Sprintf("%q", before.Name))
	defaults := organizationConfig(fmt.Sprintf("  default_message_profile_id = %q", next))
	styles := before.MessageStatusStyles
	style := func(s gen.StatusStyle) string { return fmt.Sprintf("{ color = %q, emoji = %q }", s.Color, s.Emoji) }
	palette := organizationConfig(fmt.Sprintf(`
  message_label_exclusions = ["k8s.*", "app.kubernetes.io/name"]
  message_status_styles = {
    acknowledged = %s
    firing       = %s
    resolved     = %s
    snoozed      = %s
    storm        = %s
  }`, style(styles.Acknowledged), style(styles.Firing), style(styles.Resolved), style(styles.Snoozed), style(styles.Storm)))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: omitted, Check: checkOrganization(t, c, func(o *gen.Organization) error {
				return sameJSON(t, "Organization adoption", before, o, "etag", "managed_by")
			})},
			{Config: defaults, Check: helperresource.TestCheckResourceAttr(organizationResource, "default_message_profile_id", next)},
			{Config: palette, Check: checkOrganization(t, c, func(o *gen.Organization) error {
				if o.DefaultMessageProfileId == nil || *o.DefaultMessageProfileId != next || o.MessageLabelExclusions == nil || len(*o.MessageLabelExclusions) != 2 {
					return fmt.Errorf("presentation settings did not survive the palette update")
				}
				return nil
			})},
			{Config: omitted, ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
	})
}
