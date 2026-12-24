// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
	"github.com/muster-io/terraform-provider-muster/internal/provider"
)

// enumAttribute is an attribute whose value, or each element of whose set, is an enumeration: the request field it is
// sent as, and the values it accepts, those of the field's enumeration in the pinned specification.
type enumAttribute struct {
	// attribute is the resource or data source and the attribute's path, "[]" standing for any element of a list or
	// set, such as "muster_oidc_settings group_mappings[].role".
	attribute string
	// request is the field of the request body, in the same notation after the body's type, such as
	// "OidcSettingsInput.group_mappings[].role"; empty for an attribute that only the provider knows.
	request string
	values  []string
}

// enumAttributes are every attribute whose API field is an enumeration. A request body's enumeration that none of them
// is sent as is in requestEnumsNotOffered.
func enumAttributes() []enumAttribute {
	var out []enumAttribute
	add := func(resource, attribute, request string, values []string) {
		out = append(out, enumAttribute{"muster_" + resource + " " + attribute, request, values})
	}
	for _, c := range []struct{ name, input string }{{"mattermost", "MattermostConnectionInput"},
		{"slack", "SlackConnectionInput"}, {"telegram", "TelegramConnectionInput"}, {"bridge", "BridgeConnectionInput"}} {
		add(c.name+"_connection", "proxy.type", c.input+".proxy.type", gen.ProxyTypeValues())
	}
	add("slack_connection", "event_mode", "SlackConnectionInput.event_mode", gen.SlackEventModeValues())
	add("telegram_connection", "update_mode", "TelegramConnectionInput.update_mode", gen.TelegramUpdateModeValues())
	add("bridge_connection", "event_delivery", "BridgeConnectionInput.event_delivery", gen.BridgeEventDeliveryValues())
	for _, d := range []struct {
		name, input string
		buttons     bool
	}{{"mattermost", "MattermostDestinationInput", true}, {"slack", "SlackDestinationInput", true},
		{"telegram", "TelegramDestinationInput", true}, {"bridge", "BridgeDestinationInput", true},
		{"webhook", "WebhookDestinationInput", false}} {
		resource := d.name + "_destination"
		add(resource, "mention_entries[].target.kind", d.input+".mention_entries[].target.kind",
			gen.MentionTargetKindValues())
		add(resource, "mention_entries[].target.everyone", d.input+".mention_entries[].target.everyone",
			gen.MentionTargetInputEveryoneValues())
		add(resource, "mention_entries[].events", d.input+".mention_entries[].events[]", gen.MentionEventValues())
		if d.buttons {
			add(resource, "buttons.source", d.input+".buttons.source", gen.DestinationButtonSetSourceValues())
			add(resource, "buttons.items[].button", d.input+".buttons.items[].button", gen.ButtonSetItemButtonValues())
			add(resource, "buttons.items[].preset", d.input+".buttons.items[].preset", gen.SnoozePresetValues())
		}
	}
	add("webhook_destination", "mode", "WebhookDestinationInput.mode", gen.WebhookDestinationInputModeValues())
	add("webhook_destination", "proxy.type", "WebhookDestinationInput.proxy.type", gen.ProxyTypeValues())
	for _, request := range []string{"create", "update", "open_thread", "reply_in_thread"} {
		add("webhook_destination", "template."+request+".method", "WebhookDestinationInput.template."+request+
			".method", gen.RequestTemplateMethodValues())
	}
	add("escalation_chain", "steps[].kind", "EscalationChainInput.steps[].kind", gen.EscalationStepKindValues())
	add("escalation_chain", "steps[].importance", "EscalationChainInput.steps[].importance",
		gen.PageImportanceValues())
	add("escalation_chain", "steps[].everyone", "EscalationChainInput.steps[].everyone",
		gen.EscalationStepInputEveryoneValues())
	add("escalation_chain", "steps[].call_target", "EscalationChainInput.steps[].call_target",
		gen.EscalationStepInputCallTargetValues())
	add("escalation_chain", "steps[].severity_condition", "EscalationChainInput.steps[].severity_condition",
		gen.SeverityConditionValues())
	add("integration", "connection_mode", "IntegrationInput.connection_mode",
		gen.IntegrationInputConnectionModeValues())
	add("link_rule", "matchers[].op", "LinkRuleBase.matchers[].op", gen.MatcherOpValues())
	add("link_rule", "scope.type", "LinkRuleBase.scope.type", gen.LinkRuleScopeTypeValues())
	add("oidc_settings", "group_mappings[].role", "OidcSettingsInput.group_mappings[].role", gen.RoleNameValues())
	add("oidc_settings", "unmatched_role", "OidcSettingsInput.unmatched_role", gen.OidcUnmatchedRoleValues())
	add("oidc_settings", "proxy.type", "OidcSettingsInput.proxy.type", gen.ProxyTypeValues())
	add("organization", "week_start", "OrganizationInput.week_start", gen.WeekdayValues())
	add("organization", "working_days", "OrganizationInput.working_days[]", gen.WeekdayValues())
	add("organization", "buttons.items[].button", "OrganizationInput.buttons.items[].button",
		gen.ButtonSetItemButtonValues())
	add("organization", "buttons.items[].preset", "OrganizationInput.buttons.items[].preset",
		gen.SnoozePresetValues())
	add("organization", "severity_mapping[].level", "OrganizationInput.severity_mapping[].level",
		gen.SeverityLevelValues())
	add("organization", "severity_styles[].level", "OrganizationInput.severity_styles[].level",
		gen.SeverityLevelValues())
	add("organization", "totp_required", "OrganizationInput.totp_required", gen.TotpPolicyValues())
	for _, rule := range []string{"normal", "important"} {
		add("organization", "notification_rules."+rule+"[].kind", "OrganizationInput.notification_rules."+rule+
			"[].kind", gen.NotificationRuleActionKindValues())
	}
	add("organization", "outgoing_heartbeat.proxy.type", "OrganizationInput.outgoing_heartbeat.proxy.type",
		gen.ProxyTypeValues())
	add("outbound_policy", "policy", "OutboundPolicy.policy", gen.OutboundPolicyPolicyValues())
	for _, route := range []string{"route", "default_route"} {
		add(route, "minimum_severity", "RouteInput.minimum_severity", gen.MinimumSeverityValues())
		add(route, "destination_entries[].severity_condition", "RouteInput.destination_entries[].severity_condition",
			gen.SeverityConditionValues())
		add(route, "chain_entries[].severity_condition", "RouteInput.chain_entries[].severity_condition",
			gen.SeverityConditionValues())
		add(route, "policy.language", "RouteInput.policy.language", gen.LanguageValues())
	}
	add("route", "matchers[].op", "RouteInput.matchers[].op", gen.MatcherOpValues())
	// The profile exists only in the provider: it names one of listRouteProfiles, whose ids are this enumeration.
	add("route", "profile", "", gen.RouteProfileIdValues())
	add("schedule", "gap_alert", "ScheduleInput.gap_alert", gen.ScheduleGapAlertValues())
	add("schedule", "rotation_layers[].shift_length", "ScheduleInput.rotation_layers[].shift_length",
		gen.ShiftLengthValues())
	add("schedule", "rotation_layers[].handover_day", "ScheduleInput.rotation_layers[].handover_day",
		gen.WeekdayValues())
	add("schedule", "rotation_layers[].limits.days", "ScheduleInput.rotation_layers[].limits.days[]",
		gen.WeekdayValues())
	add("team", "matchers[].op", "TeamInput.matchers[].op", gen.MatcherOpValues())
	add("team", "working_hours.days", "TeamInput.working_hours.days[]", gen.WeekdayValues())
	add("team_destinations", "entries[].severity_condition", "TeamInput.destination_entries[].severity_condition",
		gen.SeverityConditionValues())
	add("team_escalation_chains", "entries[].severity_condition", "TeamInput.chain_entries[].severity_condition",
		gen.SeverityConditionValues())
	return out
}

// requestBodies are the request bodies that the provider sends, each variant of a union by itself.
var requestBodies = []reflect.Type{
	reflect.TypeFor[gen.MattermostConnectionInput](), reflect.TypeFor[gen.SlackConnectionInput](),
	reflect.TypeFor[gen.TelegramConnectionInput](), reflect.TypeFor[gen.BridgeConnectionInput](),
	reflect.TypeFor[gen.MattermostDestinationInput](), reflect.TypeFor[gen.SlackDestinationInput](),
	reflect.TypeFor[gen.TelegramDestinationInput](), reflect.TypeFor[gen.BridgeDestinationInput](),
	reflect.TypeFor[gen.WebhookDestinationInput](), reflect.TypeFor[gen.DestinationSecretInput](),
	reflect.TypeFor[gen.EscalationChainInput](), reflect.TypeFor[gen.IntegrationInput](),
	reflect.TypeFor[gen.IntegrationTokenCreate](), reflect.TypeFor[gen.LinkRuleBase](),
	reflect.TypeFor[gen.LookupTableBase](), reflect.TypeFor[gen.OidcSettingsInput](),
	reflect.TypeFor[gen.OrganizationInput](), reflect.TypeFor[gen.OutboundPolicy](), reflect.TypeFor[gen.RouteOrder](),
	reflect.TypeFor[gen.RouteInput](), reflect.TypeFor[gen.ScheduleInput](), reflect.TypeFor[gen.TeamInput](),
	reflect.TypeFor[gen.TeamUserAdd](),
	reflect.TypeFor[gen.CreateMessageProfileInput](), reflect.TypeFor[gen.UpdateMessageProfileInput](),
	reflect.TypeFor[gen.ProfileChange](), reflect.TypeFor[gen.ConfirmedProfileChange](),
}

// requestEnumsNotOffered are the enumerations of the request bodies that no attribute is sent as, with the reason.
func requestEnumsNotOffered() map[string]string {
	out := map[string]string{
		"OrganizationInput.notification_rules.normal[].unavailable_reason":    "set in reads only",
		"OrganizationInput.notification_rules.important[].unavailable_reason": "set in reads only",
		"ProfileChange.action":                     "derived from the resource change and checked against its impact",
		"ConfirmedProfileChange.change.action":     "replayed from the exact analyzed change",
		"RouteInput.message_layout.order[]":        "the legacy layout projection is never sent by the provider",
		"RouteInput.message_layout.fields[].field": "the legacy layout projection is never sent by the provider",
		"RouteInput.policy.loud_events[]":          "the provider preserves the server's Loud and Quiet choices",
	}
	for _, rule := range []string{"important", "normal"} {
		for _, field := range []string{"connection.type", "direct_messages.reason", "direct_messages.state", "messenger"} {
			out["OrganizationInput.notification_rules."+rule+"[].account_link."+field] = "Account link details appear only in reads"
		}
	}
	for _, input := range []string{"MattermostConnectionInput", "SlackConnectionInput", "TelegramConnectionInput",
		"BridgeConnectionInput", "MattermostDestinationInput", "SlackDestinationInput", "TelegramDestinationInput",
		"BridgeDestinationInput", "WebhookDestinationInput"} {
		out[input+".type"] = "the type of the union, which the resource sets"
	}
	for _, input := range []string{"MattermostDestinationInput", "SlackDestinationInput", "TelegramDestinationInput",
		"BridgeDestinationInput", "WebhookDestinationInput"} {
		for _, event := range []string{"new_alert_group", "new_alerts", "reopen", "ack_timeout", "snooze_ended",
			"rise_to_urgent"} {
			out[input+".mentions."+event+".everyone"] = "the deprecated mentions, which mention_entries replace"
		}
	}
	return out
}

// schemaAttribute is an attribute found in a schema: whether a configuration sets it, its kind and the descriptions
// of its validators that check an enumeration.
type schemaAttribute struct {
	configurable bool
	kind         string
	checks       []string
}

const oneOfText = "value must be one of"

// schemaAttributes walks the schema of every resource and data source of the provider.
func schemaAttributes(t *testing.T) map[string]schemaAttribute {
	t.Helper()
	ctx := t.Context()
	p := provider.New("test")()
	out := map[string]schemaAttribute{}
	for _, newResource := range p.Resources(ctx) {
		r := newResource()
		meta := &resource.MetadataResponse{}
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "muster"}, meta)
		resp := &resource.SchemaResponse{}
		r.Schema(ctx, resource.SchemaRequest{}, resp)
		walkResourceAttributes(ctx, meta.TypeName+" ", resp.Schema.Attributes, out)
	}
	for _, newDataSource := range p.DataSources(ctx) {
		d := newDataSource()
		meta := &datasource.MetadataResponse{}
		d.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "muster"}, meta)
		resp := &datasource.SchemaResponse{}
		d.Schema(ctx, datasource.SchemaRequest{}, resp)
		for name, a := range resp.Schema.Attributes {
			found := schemaAttribute{configurable: a.IsOptional() || a.IsRequired(), kind: fmt.Sprintf("%T", a)}
			switch a := a.(type) {
			case dsschema.StringAttribute:
				found.checks = enumChecks(ctx, a.Validators)
			case dsschema.ListAttribute:
				found.checks = enumChecks(ctx, a.Validators)
			}
			out[meta.TypeName+" "+name] = found
		}
	}
	return out
}

func walkResourceAttributes(ctx context.Context, prefix string, attrs map[string]schema.Attribute,
	out map[string]schemaAttribute) {
	for name, a := range attrs {
		full := prefix + name
		found := schemaAttribute{configurable: a.IsOptional() || a.IsRequired()}
		switch a := a.(type) {
		case schema.StringAttribute:
			found.kind, found.checks = "string", enumChecks(ctx, a.Validators)
		case schema.ListAttribute:
			found.kind, found.checks = "list", enumChecks(ctx, a.Validators)
		case schema.SetAttribute:
			found.kind, found.checks = "set", enumChecks(ctx, a.Validators)
		case schema.SingleNestedAttribute:
			walkResourceAttributes(ctx, full+".", a.Attributes, out)
		case schema.ListNestedAttribute:
			walkResourceAttributes(ctx, full+"[].", a.NestedObject.Attributes, out)
		case schema.SetNestedAttribute:
			walkResourceAttributes(ctx, full+"[].", a.NestedObject.Attributes, out)
		case schema.MapNestedAttribute:
			walkResourceAttributes(ctx, full+"{}.", a.NestedObject.Attributes, out)
		}
		out[full] = found
	}
}

func enumChecks[V interface{ Description(context.Context) string }](ctx context.Context, validators []V) []string {
	var out []string
	for _, v := range validators {
		if d := v.Description(ctx); strings.Contains(d, oneOfText) {
			out = append(out, d)
		}
	}
	return out
}

// oneOfDescription is the description of the check that OneOf gives an attribute of the kind.
func oneOfDescription(ctx context.Context, kind string, values []string) string {
	check := stringvalidator.OneOf(values...)
	var v validator.Describer = check
	switch kind {
	case "list":
		v = listvalidator.ValueStringsAre(check)
	case "set":
		v = setvalidator.ValueStringsAre(check)
	}
	return v.Description(ctx)
}

// TestEnumAttributes: every attribute whose API field is an enumeration checks it at plan time with exactly the values
// of the pinned specification, and no other attribute, computed ones included, checks an enumeration (C-33.FR-7).
func TestEnumAttributes(t *testing.T) {
	ctx := t.Context()
	found := schemaAttributes(t)
	want := map[string]bool{}
	for _, e := range enumAttributes() {
		want[e.attribute] = true
		a, ok := found[e.attribute]
		switch {
		case !ok:
			t.Errorf("%s: no such attribute", e.attribute)
		case !a.configurable:
			t.Errorf("%s: computed only, yet listed as an enumeration", e.attribute)
		case len(a.checks) != 1 || a.checks[0] != oneOfDescription(ctx, a.kind, e.values):
			t.Errorf("%s: checks %q, want %q", e.attribute, a.checks, oneOfDescription(ctx, a.kind, e.values))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if len(found[name].checks) > 0 && !want[name] {
			t.Errorf("%s checks an enumeration that enumAttributes does not list: %q", name, found[name].checks)
		}
	}
}

// TestEnumAttributes_requests: every enumeration of the request bodies is the field of an attribute in
// enumAttributes, which accepts every value of the field's enumeration and no other, or is in requestEnumsNotOffered
// with its reason.
func TestEnumAttributes_requests(t *testing.T) {
	fields := map[string]reflect.Type{}
	for _, body := range requestBodies {
		requestEnums(body, body.Name(), map[reflect.Type]bool{}, fields)
	}
	constants := clientConstants(t)
	notOffered := requestEnumsNotOffered()
	sent := map[string]bool{}
	for _, e := range enumAttributes() {
		if e.request == "" {
			continue
		}
		sent[e.request] = true
		typ, ok := fields[e.request]
		if !ok {
			t.Errorf("%s: %s is not an enumeration of a request body", e.attribute, e.request)
			continue
		}
		if got, want := slices.Sorted(slices.Values(e.values)), constants[typ.Name()]; !slices.Equal(got, want) {
			t.Errorf("%s: checks %q, want every value of %s, the enumeration of %s: %q", e.attribute, got,
				typ.Name(), e.request, want)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		switch {
		case fields[name].Kind() != reflect.String:
			t.Errorf("%s: the enumeration %s is not of strings, which OneOf does not check", name, fields[name])
		case sent[name] && notOffered[name] != "":
			t.Errorf("%s: both sent by an attribute and not offered", name)
		case !sent[name] && notOffered[name] == "":
			t.Errorf("%s: the enumeration %s is sent by no attribute: give the attribute OneOf and list it in "+
				"enumAttributes, or list the field in requestEnumsNotOffered with the reason", name, fields[name].Name())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(notOffered)) {
		if _, ok := fields[name]; !ok {
			t.Errorf("requestEnumsNotOffered: %s is not an enumeration of a request body", name)
		}
	}
}

// requestEnums adds to out the path of every field of typ, under prefix, whose type is an enumeration, which has a
// Valid method.
func requestEnums(typ reflect.Type, prefix string, seen map[reflect.Type]bool, out map[string]reflect.Type) {
	if _, ok := typ.MethodByName("Valid"); ok && typ.Kind() != reflect.Pointer && typ.Kind() != reflect.Struct {
		out[prefix] = typ
		return
	}
	switch typ.Kind() {
	case reflect.Pointer:
		requestEnums(typ.Elem(), prefix, seen, out)
	case reflect.Map:
		if typ.Key().Kind() == reflect.Bool { // nullable.Nullable
			requestEnums(typ.Elem(), prefix, seen, out)
		} else {
			requestEnums(typ.Elem(), prefix+"{}", seen, out)
		}
	case reflect.Slice:
		requestEnums(typ.Elem(), prefix+"[]", seen, out)
	case reflect.Struct:
		if seen[typ] {
			return
		}
		seen[typ] = true
		defer delete(seen, typ)
		for f := range typ.Fields() {
			if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); f.IsExported() && name != "-" {
				requestEnums(f.Type, prefix+"."+name, seen, out)
			}
		}
	default:
	}
}

// clientConstants are the values of the string constants of each type of the generated client, sorted, read from its
// source: every value of an enumeration, found without enums.gen.go.
func clientConstants(t *testing.T) map[string][]string {
	t.Helper()
	src, err := fs.ReadFile(repo, "internal/client/gen/client.gen.go")
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "client.gen.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, decl := range file.Decls {
		d, ok := decl.(*ast.GenDecl)
		if !ok || d.Tok != token.CONST {
			continue
		}
		for _, spec := range d.Specs {
			s, ok := spec.(*ast.ValueSpec)
			typ, typed := s.Type.(*ast.Ident)
			if !ok || !typed {
				continue
			}
			for _, v := range s.Values {
				if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					value, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					out[typ.Name] = append(out[typ.Name], value)
				}
			}
		}
	}
	for _, values := range out {
		slices.Sort(values)
	}
	return out
}

// validateConfig validates cfg as the configuration of the resource typeName through the provider's server, as
// terraform validate and plan do, and returns the error diagnostics.
func validateConfig(t *testing.T, typeName string, cfg map[string]any) []*tfprotov6.Diagnostic {
	t.Helper()
	ctx := t.Context()
	resp := &resource.SchemaResponse{}
	resourceNamed(t, typeName).Schema(ctx, resource.SchemaRequest{}, resp)
	typ := resp.Schema.Type().TerraformType(ctx)
	config, err := tfprotov6.NewDynamicValue(typ, tfValue(t, typ, cfg))
	if err != nil {
		t.Fatal(err)
	}
	server := providerserver.NewProtocol6(provider.New("test")())()
	answer, err := server.ValidateResourceConfig(ctx, &tfprotov6.ValidateResourceConfigRequest{TypeName: typeName,
		Config: &config, ClientCapabilities: &tfprotov6.ValidateResourceConfigClientCapabilities{
			WriteOnlyAttributesAllowed: true}})
	if err != nil {
		t.Fatal(err)
	}
	var errs []*tfprotov6.Diagnostic
	for _, d := range answer.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			errs = append(errs, d)
		}
	}
	return errs
}

// TestEnumAttributes_validate: a value outside an enumeration fails the validation of the configuration, before any
// request, with the error at the attribute: a nested attribute, an element of a set, an attribute of a union's
// variant and the provider's own profile; the values of the enumerations and unknown values pass.
func TestEnumAttributes_validate(t *testing.T) {
	at := func(steps ...any) *tftypes.AttributePath {
		p := tftypes.NewAttributePath()
		for _, s := range steps {
			switch s := s.(type) {
			case string:
				p = p.WithAttributeName(s)
			case int:
				p = p.WithElementKeyInt(s)
			case tftypes.Value:
				p = p.WithElementKeyValue(s)
			}
		}
		return p
	}
	str := func(v string) tftypes.Value { return tftypes.NewValue(tftypes.String, v) }
	mention := func(kind string, everyone any, events ...any) map[string]any {
		return map[string]any{"target": map[string]any{"kind": kind, "everyone": everyone}, "events": events}
	}
	destination := map[string]any{"name": "Alerts", "connection_id": "CN0000000000AA", "team_id": "team-a",
		"channel_id": "ch-alerts"}
	for _, tc := range []struct {
		name, typeName string
		cfg            map[string]any
		path           *tftypes.AttributePath
		detail         string
	}{
		{"a nested attribute", "muster_oidc_settings", map[string]any{"group_mappings": []any{
			map[string]any{"group": "sre", "role": "admin"}, map[string]any{"group": "owners", "role": "owner"}}},
			at("group_mappings", 1, "role"), `value must be one of: ["admin" "responder" "viewer"], got: "owner"`},
		{"an element of a set", "muster_organization", map[string]any{"working_days": []any{"monday", "funday"}},
			at("working_days", str("funday")), `got: "funday"`},
		{"a nested object of a union's variant", "muster_mattermost_destination",
			withEntries(destination, mention("all_hands", nil)), at("mention_entries", 0, "target", "kind"),
			`got: "all_hands"`},
		{"a set in a list of a union's variant", "muster_mattermost_destination",
			withEntries(destination, mention("everyone", "channel", "new_alerts", "page_sent")),
			at("mention_entries", 0, "events", str("page_sent")), `got: "page_sent"`},
		{"a nested object of a nested object", "muster_webhook_destination", map[string]any{"name": "Hook",
			"mode": "template", "template": map[string]any{
				"create": map[string]any{"method": "post", "url": "https://example.org"},
				"update": map[string]any{"method": "PUT", "url": "https://example.org"}}},
			at("template", "create", "method"), `got: "post"`},
		{"the provider's own profile", "muster_route", map[string]any{"name": "Payments", "matchers": []any{},
			"profile": "urgent"}, at("profile"), `value must be one of: ["informational" "paging"], got: "urgent"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs := validateConfig(t, tc.typeName, tc.cfg)
			if len(errs) != 1 || errs[0].Summary != "Invalid Attribute Value Match" ||
				!errs[0].Attribute.Equal(tc.path) || !strings.Contains(errs[0].Detail, tc.detail) {
				t.Fatalf("errors %s, want one at %s with %q", diagnosticsText(errs), tc.path, tc.detail)
			}
		})
	}
	for _, tc := range []struct {
		typeName string
		cfg      map[string]any
	}{
		{"muster_oidc_settings", map[string]any{"unmatched_role": "none", "group_mappings": []any{
			map[string]any{"group": "sre", "role": "admin"},
			map[string]any{"group": "ops", "role": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}}}},
		{"muster_organization", map[string]any{"week_start": "monday", "working_days": []any{"monday", "friday"},
			"totp_required": "local_users"}},
		{"muster_mattermost_destination", withEntries(destination, mention("everyone", "here", "new_alerts"))},
		{"muster_route", map[string]any{"name": "Payments", "matchers": []any{}, "profile": "paging",
			"minimum_severity": "warning"}},
	} {
		if errs := validateConfig(t, tc.typeName, tc.cfg); len(errs) > 0 {
			t.Errorf("%s: errors %s", tc.typeName, diagnosticsText(errs))
		}
	}
}

func withEntries(cfg map[string]any, entries ...any) map[string]any {
	out := maps.Clone(cfg)
	out["mention_entries"] = entries
	return out
}

func diagnosticsText(diags []*tfprotov6.Diagnostic) string {
	var b strings.Builder
	for _, d := range diags {
		fmt.Fprintf(&b, "[%s at %s: %s] ", d.Summary, d.Attribute, d.Detail)
	}
	return b.String()
}
