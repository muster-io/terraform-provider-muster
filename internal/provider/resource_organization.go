// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"maps"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure      = (*organizationResource)(nil)
	_ resource.ResourceWithImportState    = (*organizationResource)(nil)
	_ resource.ResourceWithValidateConfig = (*organizationResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*organizationResource)(nil)
)

// organizationResource is muster_organization: the Organization's settings with the default Notification rules,
// which exist once.
type organizationResource struct {
	configuredClient
}

func newOrganizationResource() resource.Resource {
	return &organizationResource{}
}

type organizationModel struct {
	ManagedBy              types.String `tfsdk:"managed_by"`
	Review                 types.String `tfsdk:"profile_change_id"`
	DefaultProfile         types.String `tfsdk:"default_message_profile_id"`
	ResetRoutes            types.List   `tfsdk:"reset_route_ids"`
	MessageStatusStyles    types.Object `tfsdk:"message_status_styles"`
	MessageLabelExclusions types.List   `tfsdk:"message_label_exclusions"`
	ETag                   types.String `tfsdk:"etag"`
	Name                   types.String `tfsdk:"name"`
	TimeZone               types.String `tfsdk:"time_zone"`
	WorkdayStart           types.String `tfsdk:"workday_start"`
	WorkdayEnd             types.String `tfsdk:"workday_end"`
	WeekStart              types.String `tfsdk:"week_start"`
	WorkingDays            types.Set    `tfsdk:"working_days"`
	Buttons                types.Object `tfsdk:"buttons"`
	TeamLabel              types.String `tfsdk:"team_label"`
	SeverityLabel          types.String `tfsdk:"severity_label"`
	SeverityMapping        types.List   `tfsdk:"severity_mapping"`
	SeverityStyles         types.List   `tfsdk:"severity_styles"`
	InstanceLabels         types.List   `tfsdk:"instance_labels"`
	Retention              types.Object `tfsdk:"retention"`
	TotpRequired           types.String `tfsdk:"totp_required"`
	OidcTokenGraceSeconds  types.Int64  `tfsdk:"oidc_token_grace_seconds"`
	NotificationRules      types.Object `tfsdk:"notification_rules"`
	OutgoingHeartbeat      types.Object `tfsdk:"outgoing_heartbeat"`
}

type buttonsModel struct {
	All   types.Bool `tfsdk:"all"`
	Items types.List `tfsdk:"items"`
}

type buttonItemModel struct {
	Button        types.String `tfsdk:"button"`
	SnoozeSeconds types.Int64  `tfsdk:"snooze_seconds"`
	Preset        types.String `tfsdk:"preset"`
}

type severityMappingModel struct {
	Value types.String `tfsdk:"value"`
	Level types.String `tfsdk:"level"`
}

type severityStyleModel struct {
	Level types.String `tfsdk:"level"`
	Emoji types.String `tfsdk:"emoji"`
	Color types.String `tfsdk:"color"`
}

type retentionModel struct {
	StoredSnapshotsDays     types.Int64 `tfsdk:"stored_snapshots_days"`
	AlertDetailsDays        types.Int64 `tfsdk:"alert_details_days"`
	AlertGroupSummariesDays types.Int64 `tfsdk:"alert_group_summaries_days"`
	AuditLogDays            types.Int64 `tfsdk:"audit_log_days"`
}

type ruleSetModel struct {
	Normal    types.List `tfsdk:"normal"`
	Important types.List `tfsdk:"important"`
}

type ruleActionModel struct {
	Kind        types.String `tfsdk:"kind"`
	GatewayID   types.String `tfsdk:"gateway_id"`
	WaitSeconds types.Int64  `tfsdk:"wait_seconds"`
}

type heartbeatModel struct {
	URL          types.String `tfsdk:"url"`
	URLWO        types.String `tfsdk:"url_wo"`
	URLWOVersion types.Int64  `tfsdk:"url_wo_version"`
	Proxy        types.Object `tfsdk:"proxy"`
}

// callGateway plans the gateway_id of an action that the configuration leaves out: null for an action other than a
// call, which Muster reads without one; for a call that was a call before, the gateway Muster took then; otherwise
// unknown, Muster's choice of the only Notification gateway.
type callGateway struct{}

func (callGateway) Description(context.Context) string {
	return "keeps the gateway that Muster took for a call left without one"
}

func (m callGateway) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (callGateway) PlanModifyString(ctx context.Context, req planmodifier.StringRequest,
	resp *planmodifier.StringResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	kindPath := req.Path.ParentPath().AtName("kind")
	var kind types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, kindPath, &kind)...)
	if resp.Diagnostics.HasError() || kind.IsUnknown() {
		return
	}
	if kind.ValueString() != string(gen.NotificationRuleActionKindCall) {
		resp.PlanValue = types.StringNull()
		return
	}
	if req.State.Raw.IsNull() || !known(req.StateValue) {
		return
	}
	var priorKind types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, kindPath, &priorKind)...)
	if priorKind.ValueString() == string(gen.NotificationRuleActionKindCall) {
		resp.PlanValue = req.StateValue
	}
}

func ruleActionAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"kind": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`mention`, a Mention in the " +
			"Thread; `call`, a call through a Notification gateway; `wait`, a wait before the next action. Actions " +
			"without a wait between them happen at the same moment."}, gen.NotificationRuleActionKindValues()),
		"gateway_id": schema.StringAttribute{
			Optional: true, Computed: true,
			MarkdownDescription: "With `call`, the `public_id` of the Notification gateway's Connection; needed when " +
				"more than one exists. Left out, Muster takes the only one, which is read into the state and kept; set " +
				"it again after replacing that gateway's Connection.",
			PlanModifiers: []planmodifier.String{callGateway{}},
		},
		"wait_seconds": schema.Int64Attribute{Optional: true, MarkdownDescription: "With `wait`, the wait in " +
			"seconds, a whole number of minutes."},
	}
}

var organizationSchema = schema.Schema{
	MarkdownDescription: "The Organization's settings with its default Notification rules (`getOrganization`, " +
		"`updateOrganization`). They exist once: creating the resource adopts them and writes the attributes of the " +
		"configuration onto them, each attribute that the configuration leaves out keeping its value in Muster; " +
		"destroying the resource changes none of them and only clears their `managed_by` mark. Any import id " +
		"imports them. Import before changing the default Message profile.",
	Attributes: map[string]schema.Attribute{
		"etag":                       ETagAttribute(),
		"managed_by":                 managedAttribute(),
		"profile_change_id":          reviewAttribute(),
		"default_message_profile_id": keptString("An Organization or built-in Message profile ID. Review the effects on inheriting Routes before applying a change."),
		"reset_route_ids":            resetRoutesAttribute(),
		"message_label_exclusions":   keptStringList("Label names or wildcard patterns to exclude. An empty list clears the exclusions."),
		"message_status_styles":      messageStatusStylesAttribute(),
		"name":                       keptString("The Organization's name."),
		"time_zone":                  keptString("The IANA time zone of the times in messages, such as `Europe/Berlin`."),
		"workday_start": keptString("The start of the working day, `HH:MM` on the 24-hour clock, at which the " +
			"Snooze presets end."),
		"workday_end": keptString("The end of the working day, `HH:MM`, later than `workday_start`."),
		"week_start": OneOf(keptString("The first day of the week, such as `monday`, on which the Snooze preset "+
			"`week_start` ends."), gen.WeekdayValues()),
		"working_days": OneOf(keptStringSet("The days of the Organization's Working hours, such as `monday`, "+
			"which every Team without Working hours of its own follows."), gen.WeekdayValues()),
		"buttons": keptObject("The Organization's button set: the buttons that the Root messages of the "+
			"Destinations that follow it show.", map[string]schema.Attribute{
			"all": keptBool("Whether every button shows, the Snooze durations that a Route gains later included."),
			"items": schema.ListNestedAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "The buttons that show, in order, when `all` is false.",
				NestedObject:        schema.NestedAttributeObject{Attributes: buttonItemAttributes()},
			},
		}),
		"team_label":     keptString("The Team label, whose value names a Team by its slug."),
		"severity_label": keptString("The label that carries the severity of an Alert."),
		"severity_mapping": keptList("The values of the severity label mapped to Severity levels; a value "+
			"without an entry counts as `warning`.", map[string]schema.Attribute{
			"value": schema.StringAttribute{Required: true, MarkdownDescription: "A value of the severity label."},
			"level": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "Its Severity level: " +
				"`critical`, `warning` or `info`."}, gen.SeverityLevelValues()),
		}),
		"severity_styles": keptList("The emoji and colour of each Severity level.", map[string]schema.Attribute{
			"level": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "The Severity level."},
				gen.SeverityLevelValues()),
			"emoji": schema.StringAttribute{Required: true, MarkdownDescription: "Its emoji."},
			"color": schema.StringAttribute{Required: true, MarkdownDescription: "Its CSS hex colour, such as " +
				"`#d32f2f`."},
		}),
		"instance_labels": keptStringList("The labels whose values name the instance of an Alert."),
		"retention": keptObject("The retention periods, in days.", map[string]schema.Attribute{
			"stored_snapshots_days": keptInt64("Stored Snapshots."),
			"alert_details_days": keptInt64("The Alerts inside Alert Groups, Timeline entries and delivery " +
				"events."),
			"alert_group_summaries_days": keptInt64("The Alert Group summary rows with their Notes; at least " +
				"`alert_details_days`."),
			"audit_log_days": keptInt64("The Audit log."),
		}),
		"totp_required": OneOf(keptString("Who must enrol TOTP: `nobody`, `local_users` or `everyone`."),
			gen.TotpPolicyValues()),
		"oidc_token_grace_seconds": keptInt64("How long the Personal access tokens of an account that signs in " +
			"through OIDC, without an offline token, keep working after its last OIDC sign-in."),
		"notification_rules": keptObject("The default Notification rules, which every User whose rules are \"As "+
			"in the Organization\" follows at once; a User with rules of their own keeps them.",
			map[string]schema.Attribute{
				"normal":    keptList("The normal rule: its actions, in order.", ruleActionAttributes()),
				"important": keptList("The important rule: its actions, in order.", ruleActionAttributes()),
			}),
		"outgoing_heartbeat": schema.SingleNestedAttribute{
			Optional: true,
			MarkdownDescription: "The Outgoing heartbeat: Muster's own regular signal to an external dead man's " +
				"switch. Left out, it keeps its settings in Muster and is not read into the state; set, the " +
				"attributes it leaves out keep their values in Muster.",
			Attributes: heartbeatAttributes(),
		},
	},
}

func heartbeatAttributes() map[string]schema.Attribute {
	attributes := SecretAttributes("url", "The URL that the Outgoing heartbeat calls, a Secret, since such URLs "+
		"carry tokens.")
	maps.Copy(attributes, map[string]schema.Attribute{
		"proxy": proxyAttribute("The proxy of the Outgoing heartbeat."),
	})
	return attributes
}

func (r *organizationResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization"
}

func (r *organizationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = organizationSchema
}

func (r *organizationResource) singleton(name types.String) Singleton[gen.Organization, gen.OrganizationInput] {
	etagOf := func(o *gen.Organization) *string { return o.Etag }
	return Singleton[gen.Organization, gen.OrganizationInput]{
		Object: Object{Kind: "Organization", Name: name.ValueString(), Schema: &organizationSchema},
		NameOf: func(o *gen.Organization) string { return o.Name },
		Get: func(ctx context.Context) (*gen.Organization, string, error) {
			resp, err := r.client.GetOrganizationWithResponse(ctx)
			if err != nil {
				return nil, "", err
			}
			return answerOf(resp.HTTPResponse, resp.Body, resp.JSON200, etagOf)
		},
		Put: func(ctx context.Context, etag string, body gen.OrganizationInput) (*gen.Organization, string, error) {
			resp, err := r.client.UpdateOrganizationWithResponse(ctx, &gen.UpdateOrganizationParams{IfMatch: etag},
				body)
			if err != nil {
				return nil, "", err
			}
			return answerOf(resp.HTTPResponse, resp.Body, resp.JSON200, etagOf)
		},
		Input: organizationInputOf,
	}
}

func (r *organizationResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse) {
	heartbeat := path.Root("outgoing_heartbeat")
	ValidateWriteOnly(ctx, req, resp, heartbeat.AtName("url_wo"), heartbeat.AtName("proxy").AtName("password_wo"))
}

func (r *organizationResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || r.client == nil {
		return
	}
	planManagement(ctx, req, resp)
	var cfg, prior organizationModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || !r.presentationReady(ctx, cfg, &resp.Diagnostics) {
		return
	}
	if req.State.Raw.IsNull() {
		if !cfg.DefaultProfile.IsNull() {
			r.planAdoption(ctx, cfg, resp)
		}
		return
	}
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	op := cfg.defaultOperation(ctx, prior.DefaultProfile, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if op.Action != "" {
		if !onlyProfileChange(req, resp, "default_message_profile_id", "reset_route_ids") {
			return
		}
		reviewProfileChange(ctx, r.client, r.singleton(prior.Name).Object, prior.ETag.ValueString(), op, resp)
	}
	planETag(ctx, req, resp)
}

func (r *organizationResource) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var plan organizationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	r.write(ctx, plan, change{config: req.Config, plan: req.Plan}, "", &resp.State, &resp.Diagnostics)
}

func (r *organizationResource) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var plan, state organizationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	var cfg organizationModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	op := cfg.defaultOperation(ctx, state.DefaultProfile, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if op.Action != "" {
		s := r.singleton(state.Name)
		applyProfileChange(ctx, r.client, s.Object, state.ETag.ValueString(), op, req.Private, &req.Plan, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		read, tag, err := s.Get(ctx)
		if err != nil {
			resp.Diagnostics.Append(s.Object.ErrorDiagnostics(ctx, "read", err)...)
			return
		}
		m, d := organizationStateOf(ctx, read, tag, plan, false)
		resp.Diagnostics.Append(d...)
		if !resp.Diagnostics.HasError() {
			resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
		}
		return
	}
	r.write(ctx, plan, change{config: req.Config, plan: req.Plan, state: &req.State}, state.ETag.ValueString(),
		&resp.State, &resp.Diagnostics)
}

func (r *organizationResource) write(ctx context.Context, plan organizationModel, c change, etag string,
	state *tfsdk.State, diags *diag.Diagnostics) {
	var cfg organizationModel
	diags.Append(c.config.Get(ctx, &cfg)...)
	if diags.HasError() || !r.presentationReady(ctx, cfg, diags) {
		return
	}
	if c.state == nil && known(cfg.DefaultProfile) {
		etag = adoptionETag(plan.Review, diags)
		if diags.HasError() {
			return
		}
	}
	written, writtenETag, d := r.singleton(plan.Name).Write(ctx, etag, func(body *gen.OrganizationInput) diag.Diagnostics {
		d := plan.applyTo(ctx, body, c)
		body.DefaultMessageProfileId = pointerOf[string](cfg.DefaultProfile)
		if known(cfg.MessageStatusStyles) {
			body.MessageStatusStyles = &gen.MessageStatusStylesInput{}
			decodeProfile(cfg.MessageStatusStyles, body.MessageStatusStyles, &d)
		}
		if labels, ok := asList[string](ctx, cfg.MessageLabelExclusions, &d); ok {
			body.MessageLabelExclusions = &labels
		}
		return d
	})
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	m, d := organizationStateOf(ctx, written, writtenETag, plan, false)
	diags.Append(d...)
	diags.Append(state.Set(ctx, m)...)
}

func (r *organizationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior organizationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	read, etag, found, d := r.singleton(prior.Name).Read(ctx, &resp.State)
	resp.Diagnostics.Append(d...)
	if !found || resp.Diagnostics.HasError() {
		return
	}
	m, d := organizationStateOf(ctx, read, etag, prior, true)
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *organizationResource) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var state organizationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(r.singleton(state.Name).Release(ctx, state.ETag.ValueString())...)
}

func (r *organizationResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportSingleton(ctx, req, resp)
}

// organizationInputOf is the request body that writes the Organization back as read: the Secrets of the Outgoing
// heartbeat are left out, which keeps them, and so is the deprecated critical_is_urgent.
func organizationInputOf(o *gen.Organization) gen.OrganizationInput {
	days := nonNil(o.WorkingDays)
	buttons := gen.OrganizationButtonSet{All: o.Buttons.All, Items: o.Buttons.Items}
	rules := gen.NotificationRuleSet{Normal: ruleActionsInputOf(o.NotificationRules.Normal),
		Important: ruleActionsInputOf(o.NotificationRules.Important)}
	in := gen.OrganizationInput{
		Name: o.Name, TimeZone: o.TimeZone, WorkdayStart: new(o.WorkdayStart), WorkdayEnd: new(o.WorkdayEnd),
		WeekStart: new(o.WeekStart), WorkingDays: &days, Buttons: &buttons, TeamLabel: new(o.TeamLabel),
		SeverityLabel: o.SeverityLabel, SeverityMapping: nonNil(o.SeverityMapping),
		SeverityStyles: nonNil(o.SeverityStyles), InstanceLabels: nonNil(o.InstanceLabels), Retention: o.Retention,
		TotpRequired: o.TotpRequired, OidcTokenGraceSeconds: o.OidcTokenGraceSeconds, NotificationRules: &rules,
	}
	in.OutgoingHeartbeat.Proxy = proxyInputOf(o.OutgoingHeartbeat.Proxy)
	return in
}

// ruleActionsInputOf are the actions of a rule as a request takes them, without the fields that only reads set.
func ruleActionsInputOf(actions []gen.NotificationRuleAction) []gen.NotificationRuleAction {
	out := make([]gen.NotificationRuleAction, 0, len(actions))
	for _, a := range actions {
		out = append(out, gen.NotificationRuleAction{Kind: a.Kind, GatewayId: a.GatewayId, WaitSeconds: a.WaitSeconds})
	}
	return out
}

func (m organizationModel) applyTo(ctx context.Context, in *gen.OrganizationInput, c change) diag.Diagnostics {
	var diags diag.Diagnostics
	assignString(m.Name, &in.Name)
	assignString(m.TimeZone, &in.TimeZone)
	if v := pointerOf[string](m.WorkdayStart); v != nil {
		in.WorkdayStart = v
	}
	if v := pointerOf[string](m.WorkdayEnd); v != nil {
		in.WorkdayEnd = v
	}
	if v := pointerOf[gen.Weekday](m.WeekStart); v != nil {
		in.WeekStart = v
	}
	if days, ok := asSet[string](ctx, m.WorkingDays, &diags); ok {
		weekdays := make([]gen.Weekday, 0, len(days))
		for _, d := range days {
			weekdays = append(weekdays, gen.Weekday(d))
		}
		in.WorkingDays = &weekdays
	}
	if b, ok := asObject[buttonsModel](ctx, m.Buttons, &diags); ok {
		if in.Buttons == nil {
			in.Buttons = &gen.OrganizationButtonSet{}
		}
		assignBool(b.All, &in.Buttons.All)
		if items, ok := asList[buttonItemModel](ctx, b.Items, &diags); ok {
			out := make([]gen.ButtonSetItem, 0, len(items))
			for _, it := range items {
				item := gen.ButtonSetItem{Button: gen.ButtonSetItemButton(it.Button.ValueString()),
					Preset: pointerOf[gen.SnoozePreset](it.Preset)}
				if known(it.SnoozeSeconds) {
					item.SnoozeSeconds = new(it.SnoozeSeconds.ValueInt64())
				}
				out = append(out, item)
			}
			in.Buttons.Items = &out
		}
	}
	if v := pointerOf[string](m.TeamLabel); v != nil {
		in.TeamLabel = v
	}
	assignString(m.SeverityLabel, &in.SeverityLabel)
	if entries, ok := asList[severityMappingModel](ctx, m.SeverityMapping, &diags); ok {
		in.SeverityMapping = make([]gen.SeverityMappingEntry, 0, len(entries))
		for _, e := range entries {
			in.SeverityMapping = append(in.SeverityMapping, gen.SeverityMappingEntry{Value: e.Value.ValueString(),
				Level: gen.SeverityLevel(e.Level.ValueString())})
		}
	}
	if styles, ok := asList[severityStyleModel](ctx, m.SeverityStyles, &diags); ok {
		in.SeverityStyles = make([]gen.SeverityLevelStyle, 0, len(styles))
		for _, s := range styles {
			in.SeverityStyles = append(in.SeverityStyles, gen.SeverityLevelStyle{
				Level: gen.SeverityLevel(s.Level.ValueString()), Emoji: s.Emoji.ValueString(),
				Color: s.Color.ValueString()})
		}
	}
	if labels, ok := asList[string](ctx, m.InstanceLabels, &diags); ok {
		in.InstanceLabels = labels
	}
	if r, ok := asObject[retentionModel](ctx, m.Retention, &diags); ok {
		assignInt(r.StoredSnapshotsDays, &in.Retention.StoredSnapshotsDays)
		assignInt(r.AlertDetailsDays, &in.Retention.AlertDetailsDays)
		assignInt(r.AlertGroupSummariesDays, &in.Retention.AlertGroupSummariesDays)
		assignInt(r.AuditLogDays, &in.Retention.AuditLogDays)
	}
	if v := pointerOf[gen.TotpPolicy](m.TotpRequired); v != nil {
		in.TotpRequired = *v
	}
	assignInt(m.OidcTokenGraceSeconds, &in.OidcTokenGraceSeconds)
	if rules, ok := asObject[ruleSetModel](ctx, m.NotificationRules, &diags); ok {
		if in.NotificationRules == nil {
			in.NotificationRules = &gen.NotificationRuleSet{Normal: []gen.NotificationRuleAction{},
				Important: []gen.NotificationRuleAction{}}
		}
		if actions, ok := asList[ruleActionModel](ctx, rules.Normal, &diags); ok {
			in.NotificationRules.Normal = ruleActionsOf(actions)
		}
		if actions, ok := asList[ruleActionModel](ctx, rules.Important, &diags); ok {
			in.NotificationRules.Important = ruleActionsOf(actions)
		}
	}
	if hb, ok := asObject[heartbeatModel](ctx, m.OutgoingHeartbeat, &diags); ok {
		base := path.Root("outgoing_heartbeat")
		if url, send := c.secret(ctx, base, "url", &diags); send {
			in.OutgoingHeartbeat.Url.Set(url)
		}
		applyProxy(ctx, base.AtName("proxy"), hb.Proxy, c, &in.OutgoingHeartbeat.Proxy, &diags)
	}
	return diags
}

func ruleActionsOf(actions []ruleActionModel) []gen.NotificationRuleAction {
	out := make([]gen.NotificationRuleAction, 0, len(actions))
	for _, a := range actions {
		out = append(out, gen.NotificationRuleAction{Kind: gen.NotificationRuleActionKind(a.Kind.ValueString()),
			GatewayId: pointerOf[string](a.GatewayID), WaitSeconds: intOf(a.WaitSeconds)})
	}
	return out
}

func ruleActionModelsOf(actions []gen.NotificationRuleAction) []ruleActionModel {
	out := make([]ruleActionModel, 0, len(actions))
	for _, a := range actions {
		out = append(out, ruleActionModel{Kind: types.StringValue(string(a.Kind)), GatewayID: stringOf(a.GatewayId),
			WaitSeconds: int64Of(a.WaitSeconds)})
	}
	return out
}

// organizationStateOf is the state of the Organization as read. The Outgoing heartbeat is read only while prior, the
// plan or the prior state, has one, with its Secrets from prior; a refresh that reads a Secret unset clears it, so
// that the next apply sets it again.
func organizationStateOf(ctx context.Context, o *gen.Organization, etag string, prior organizationModel,
	refresh bool) (organizationModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	sch := organizationSchema
	days := make([]string, 0, len(o.WorkingDays))
	for _, d := range o.WorkingDays {
		days = append(days, string(d))
	}
	m := organizationModel{
		ManagedBy: nullableStringOf(o.ManagedBy), Review: prior.Review,
		DefaultProfile: stringOf(o.DefaultMessageProfileId), ResetRoutes: prior.ResetRoutes,
		MessageStatusStyles:    profileObject(ctx, nestedType(ctx, sch, path.Root("message_status_styles")), o.MessageStatusStyles, prior.MessageStatusStyles, &diags),
		MessageLabelExclusions: types.ListNull(types.StringType),
		ETag:                   types.StringValue(etag), Name: types.StringValue(o.Name), TimeZone: types.StringValue(o.TimeZone),
		WorkdayStart: types.StringValue(o.WorkdayStart), WorkdayEnd: types.StringValue(o.WorkdayEnd),
		WeekStart: types.StringValue(string(o.WeekStart)), WorkingDays: setOf(ctx, days, &diags),
		TeamLabel: types.StringValue(o.TeamLabel), SeverityLabel: types.StringValue(o.SeverityLabel),
		InstanceLabels:        listOf(ctx, nil, o.InstanceLabels, &diags),
		TotpRequired:          types.StringValue(string(o.TotpRequired)),
		OidcTokenGraceSeconds: types.Int64Value(int64(o.OidcTokenGraceSeconds)),
	}

	if m.Review.IsUnknown() {
		m.Review = types.StringNull()
	}
	if o.MessageLabelExclusions != nil {
		m.MessageLabelExclusions = listOf(ctx, nil, *o.MessageLabelExclusions, &diags)
	}
	itemType := nestedType(ctx, sch, path.Root("buttons").AtName("items"))
	buttons := buttonsModel{All: types.BoolValue(o.Buttons.All), Items: types.ListNull(itemType)}
	if o.Buttons.Items != nil {
		items := make([]buttonItemModel, 0, len(*o.Buttons.Items))
		for _, it := range *o.Buttons.Items {
			item := buttonItemModel{Button: types.StringValue(string(it.Button)), SnoozeSeconds: types.Int64Null(),
				Preset: stringOf(it.Preset)}
			if it.SnoozeSeconds != nil {
				item.SnoozeSeconds = types.Int64Value(*it.SnoozeSeconds)
			}
			items = append(items, item)
		}
		buttons.Items = listOf(ctx, itemType, items, &diags)
	}
	m.Buttons = objectOf(ctx, nestedType(ctx, sch, path.Root("buttons")), buttons, &diags)

	mapping := make([]severityMappingModel, 0, len(o.SeverityMapping))
	for _, e := range o.SeverityMapping {
		mapping = append(mapping, severityMappingModel{Value: types.StringValue(e.Value),
			Level: types.StringValue(string(e.Level))})
	}
	m.SeverityMapping = listOf(ctx, nestedType(ctx, sch, path.Root("severity_mapping")), mapping, &diags)
	styles := make([]severityStyleModel, 0, len(o.SeverityStyles))
	for _, s := range o.SeverityStyles {
		styles = append(styles, severityStyleModel{Level: types.StringValue(string(s.Level)),
			Emoji: types.StringValue(s.Emoji), Color: types.StringValue(s.Color)})
	}
	m.SeverityStyles = listOf(ctx, nestedType(ctx, sch, path.Root("severity_styles")), styles, &diags)

	m.Retention = objectOf(ctx, nestedType(ctx, sch, path.Root("retention")), retentionModel{
		StoredSnapshotsDays:     types.Int64Value(int64(o.Retention.StoredSnapshotsDays)),
		AlertDetailsDays:        types.Int64Value(int64(o.Retention.AlertDetailsDays)),
		AlertGroupSummariesDays: types.Int64Value(int64(o.Retention.AlertGroupSummariesDays)),
		AuditLogDays:            types.Int64Value(int64(o.Retention.AuditLogDays)),
	}, &diags)

	actionType := nestedType(ctx, sch, path.Root("notification_rules").AtName("normal"))
	m.NotificationRules = objectOf(ctx, nestedType(ctx, sch, path.Root("notification_rules")), ruleSetModel{
		Normal:    listOf(ctx, actionType, ruleActionModelsOf(o.NotificationRules.Normal), &diags),
		Important: listOf(ctx, actionType, ruleActionModelsOf(o.NotificationRules.Important), &diags),
	}, &diags)

	heartbeatType := nestedType(ctx, sch, path.Root("outgoing_heartbeat"))
	m.OutgoingHeartbeat = types.ObjectNull(heartbeatType.AttrTypes)
	if hb, ok := asObject[heartbeatModel](ctx, prior.OutgoingHeartbeat, &diags); ok {
		read := heartbeatModel{URL: hb.URL, URLWO: types.StringNull(), URLWOVersion: hb.URLWOVersion,
			Proxy: proxyStateOf(ctx, nestedType(ctx, sch, path.Root("outgoing_heartbeat").AtName("proxy")),
				o.OutgoingHeartbeat.Proxy, hb.Proxy, refresh, &diags)}
		if refresh && !o.OutgoingHeartbeat.UrlStatus.Set {
			read.URL = types.StringNull()
		}
		m.OutgoingHeartbeat = objectOf(ctx, heartbeatType, read, &diags)
	}
	return m, diags
}

func messageStatusStylesAttribute() schema.SingleNestedAttribute {
	styles := map[string]schema.Attribute{}
	for _, name := range []string{"firing", "acknowledged", "snoozed", "resolved", "storm"} {
		styles[name] = schema.SingleNestedAttribute{Required: true, MarkdownDescription: "The " + name + " style.", Attributes: map[string]schema.Attribute{
			"color": schema.StringAttribute{Required: true, MarkdownDescription: "A number sign and six hexadecimal digits."},
			"emoji": schema.StringAttribute{Required: true, MarkdownDescription: "One status emoji."},
		}}
	}
	return keptObject("Colors and emoji for all five message statuses.", styles)
}

func (r *organizationResource) presentationReady(ctx context.Context, cfg organizationModel, diags *diag.Diagnostics) bool {
	if known(cfg.DefaultProfile) && !canonicalProfileID(cfg.DefaultProfile.ValueString()) {
		diags.AddAttributeError(path.Root("default_message_profile_id"), "Noncanonical Message profile ID", profileIDHint)
		return false
	}
	if fullyKnown(ctx, cfg.ResetRoutes) {
		if ids, ok := asList[string](ctx, cfg.ResetRoutes, diags); ok {
			validateChangeIDs(gen.ProfileChange{ResetRouteIds: &ids}, diags)
		}
		if diags.HasError() {
			return false
		}
	}
	if !cfg.ResetRoutes.IsNull() && cfg.DefaultProfile.IsNull() {
		diags.AddAttributeError(path.Root("reset_route_ids"), "Missing replacement default", "Set default_message_profile_id when choosing Routes to reset.")
		return false
	}
	if cfg.MessageStatusStyles.IsNull() && cfg.MessageLabelExclusions.IsNull() {
		return cfg.DefaultProfile.IsNull() || profilesReady(ctx, r.client, diags)
	}
	if !profilesReady(ctx, r.client, diags) {
		return false
	}
	// A successful Organization PUT can still hide these fields. Check the
	// actual read before planning and before sending any such write.
	s := r.singleton(cfg.Name)
	current, _, err := s.Get(ctx)
	if err != nil {
		diags.Append(s.Object.ErrorDiagnostics(ctx, "read", err)...)
		return false
	}
	if !cfg.MessageStatusStyles.IsNull() && current.MessageStatusStyles == nil ||
		!cfg.MessageLabelExclusions.IsNull() && current.MessageLabelExclusions == nil {
		diags.AddError("Cannot read the Organization's presentation",
			"Grant message-profiles:read to manage status styles or label exclusions, then run a new plan.")
		return false
	}
	return true
}

func (m organizationModel) defaultOperation(ctx context.Context, prior types.String, diags *diag.Diagnostics) gen.ProfileChange {
	var op gen.ProfileChange
	if m.DefaultProfile.IsNull() || prior.Equal(m.DefaultProfile) {
		return op
	}
	if m.DefaultProfile.IsUnknown() || !fullyKnown(ctx, m.ResetRoutes) {
		diags.AddError("Unknown Message profile choice", "Resolve the replacement default and Route IDs before saving the plan.")
		return op
	}
	if !known(prior) {
		diags.AddError("Cannot read the Organization's Message profile", "Check profile read access and run a new plan with refresh.")
		return op
	}
	op.Action, op.DefaultProfileId = gen.ChangeDefault, pointerOf[string](m.DefaultProfile)
	if ids, ok := asList[string](ctx, m.ResetRoutes, diags); ok {
		op.ResetRouteIds = &ids
	}
	return op
}

func (r *organizationResource) planAdoption(ctx context.Context, cfg organizationModel, resp *resource.ModifyPlanResponse) {
	diags := &resp.Diagnostics
	s := r.singleton(cfg.Name)
	read, tag, err := s.Get(ctx)
	if err != nil {
		diags.Append(s.Object.ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	op := cfg.defaultOperation(ctx, stringOf(read.DefaultMessageProfileId), diags)
	if op.Action != "" {
		importBeforeChange(s.Object, "muster_organization", diags)
		return
	}
	planAdoption(ctx, tag, resp)
}
