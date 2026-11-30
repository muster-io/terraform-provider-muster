// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure   = (*escalationChainResource)(nil)
	_ resource.ResourceWithImportState = (*escalationChainResource)(nil)
)

// escalationChainResource is muster_escalation_chain: an Escalation chain with its steps. The Routes and Teams that
// name it do so in their own resources; what Muster computes of it — those referrers, the Destinations it writes in
// and its warnings — is not an attribute.
type escalationChainResource struct {
	configuredClient
}

func newEscalationChainResource() resource.Resource {
	return &escalationChainResource{}
}

type escalationChainModel struct {
	ID           types.String `tfsdk:"id"`
	ETag         types.String `tfsdk:"etag"`
	Name         types.String `tfsdk:"name"`
	Description  types.String `tfsdk:"description"`
	OwningTeamID types.String `tfsdk:"owning_team_id"`
	Steps        types.List   `tfsdk:"steps"`
}

type escalationStepModel struct {
	Kind              types.String `tfsdk:"kind"`
	Importance        types.String `tfsdk:"importance"`
	ScheduleID        types.String `tfsdk:"schedule_id"`
	UserIDs           types.List   `tfsdk:"user_ids"`
	TeamID            types.String `tfsdk:"team_id"`
	Everyone          types.String `tfsdk:"everyone"`
	CallTarget        types.String `tfsdk:"call_target"`
	GatewayID         types.String `tfsdk:"gateway_id"`
	WaitSeconds       types.Int64  `tfsdk:"wait_seconds"`
	DestinationID     types.String `tfsdk:"destination_id"`
	RepeatFrom        types.Int64  `tfsdk:"repeat_from"`
	RepeatTimes       types.Int64  `tfsdk:"repeat_times"`
	WorkingHoursOnly  types.Bool   `tfsdk:"working_hours_only"`
	SeverityCondition types.String `tfsdk:"severity_condition"`
}

var escalationStepType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
	"kind": types.StringType, "importance": types.StringType, "schedule_id": types.StringType,
	"user_ids": types.ListType{ElemType: types.StringType}, "team_id": types.StringType, "everyone": types.StringType,
	"call_target": types.StringType, "gateway_id": types.StringType, "wait_seconds": types.Int64Type,
	"destination_id": types.StringType, "repeat_from": types.Int64Type, "repeat_times": types.Int64Type,
	"working_hours_only": types.BoolType, "severity_condition": types.StringType,
}}

// The step kinds that Page a person and take an importance, and those that Page or send and take
// working_hours_only and a Severity condition: every kind but wait and repeat.
var (
	pagingStepKinds  = []string{string(gen.EscalationStepKindPageOnCall), string(gen.EscalationStepKindPagePeople)}
	sendingStepKinds = []string{string(gen.EscalationStepKindPageOnCall), string(gen.EscalationStepKindPagePeople), string(gen.EscalationStepKindPageTeam),
		string(gen.EscalationStepKindCall), string(gen.EscalationStepKindWebhook)}
)

// stepDefault plans a field of an Escalation step that the configuration leaves out as Muster reads it back: value
// for the step kinds that take the field, null for the others, which refuse it.
type stepDefault struct {
	kinds []string
	value attr.Value
}

func (d stepDefault) Description(context.Context) string {
	return fmt.Sprintf("defaults to %s with the kinds %s", d.value, strings.Join(d.kinds, ", "))
}

func (d stepDefault) MarkdownDescription(ctx context.Context) string {
	return d.Description(ctx)
}

// planned is the value of a field at p that the configuration leaves out, false while the step's kind is unknown.
func (d stepDefault) planned(ctx context.Context, p path.Path, plan tfsdk.Plan, diags *diag.Diagnostics) (bool, bool) {
	var kind types.String
	diags.Append(plan.GetAttribute(ctx, p.ParentPath().AtName("kind"), &kind)...)
	if diags.HasError() || !known(kind) {
		return false, false
	}
	return slices.Contains(d.kinds, kind.ValueString()), true
}

func (d stepDefault) PlanModifyString(ctx context.Context, req planmodifier.StringRequest,
	resp *planmodifier.StringResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	takes, ok := d.planned(ctx, req.Path, req.Plan, &resp.Diagnostics)
	switch {
	case !ok:
	case takes:
		resp.PlanValue, _ = d.value.(types.String)
	default:
		resp.PlanValue = types.StringNull()
	}
}

func (d stepDefault) PlanModifyBool(ctx context.Context, req planmodifier.BoolRequest,
	resp *planmodifier.BoolResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	takes, ok := d.planned(ctx, req.Path, req.Plan, &resp.Diagnostics)
	switch {
	case !ok:
	case takes:
		resp.PlanValue, _ = d.value.(types.Bool)
	default:
		resp.PlanValue = types.BoolNull()
	}
}

var escalationChainSchema = schema.Schema{
	MarkdownDescription: "An Escalation chain with its steps (the Escalation chain operations): whom Muster Pages, " +
		"calls or sends to, and when, for the Alert Groups of the Routes and Teams that name it in their " +
		"`chain_entries`. An optional attribute that the configuration leaves out takes the default it states, so " +
		"that a change made elsewhere is undone by the next apply. Each step takes the fields of its kind only, " +
		"and every bound — the number of steps, the length of a wait, the times of a repeat — is Muster's " +
		"(`escalation.limits`), which refuses a value outside it with the diagnostic at that step's attribute. The " +
		"Routes and Teams that name the chain, the Destinations it writes in and its warnings are not attributes. " +
		"Muster refuses to delete a chain that a Route or a Team names (`chain_in_use`). Imported by its `public_id`.",
	Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The chain's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag": ETagAttribute(),
		"name": schema.StringAttribute{Required: true, MarkdownDescription: "The chain's name, unique in the " +
			"Organization, ignoring case."},
		"description": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""),
			MarkdownDescription: "The description. Defaults to empty."},
		"owning_team_id": schema.StringAttribute{Optional: true, MarkdownDescription: "The `public_id` of the Team " +
			"that owns the chain, whose Working hours its steps with `working_hours_only` use, and whose Team " +
			"mention a `page_team` step without `team_id` writes. Left out, none."},
		"steps": schema.ListNestedAttribute{
			Required: true,
			MarkdownDescription: "The steps, in order, numbered from 1, which `repeat_from` names. `[]` leaves the " +
				"chain without any, which Pages nobody.",
			NestedObject: schema.NestedAttributeObject{Attributes: escalationStepAttributes()},
		},
	},
}

func escalationStepAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"kind": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`page_on_call`, Page the " +
			"On-call of `schedule_id`; `page_people`, Page the people of `user_ids`; `page_team`, Page the Team of " +
			"`team_id`, else the chain's owning Team, through its Team mention, or everyone in the chat " +
			"(`everyone`); `call`, call through a Notification gateway; `wait`, wait `wait_seconds`; `webhook`, " +
			"send to the outgoing webhook Destination `destination_id`; `repeat`, go back to the step " +
			"`repeat_from`, `repeat_times` times."}, gen.EscalationStepKindValues()),
		"importance": OneOf(schema.StringAttribute{Optional: true, Computed: true,
			PlanModifiers: []planmodifier.String{stepDefault{kinds: pagingStepKinds,
				value: types.StringValue(string(gen.PageImportanceNormal))}},
			MarkdownDescription: "With `page_on_call` and `page_people`: `normal` or `important`, the Notification " +
				"rule of each person that the Page runs. Defaults to `normal` with those kinds, and to none with the " +
				"others, which refuse it."}, gen.PageImportanceValues()),
		"schedule_id": schema.StringAttribute{Optional: true, MarkdownDescription: "With `page_on_call`, and with " +
			"`call` and `call_target` `on_call`: the `public_id` of the Schedule, of any Team, whose On-call it " +
			"Pages or calls."},
		"user_ids": schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "With " +
			"`page_people`, and with `call` and `call_target` `people`: the `public_id`s of the people, in order, " +
			"each once. Muster refuses a Viewer or a disabled User that the save adds."},
		"team_id": schema.StringAttribute{Optional: true, MarkdownDescription: "With `page_team`: the `public_id` " +
			"of the Team whose Team mention the step writes. Left out, and without `everyone`, the chain's owning " +
			"Team."},
		"everyone": OneOf(schema.StringAttribute{Optional: true, MarkdownDescription: "With `page_team`, instead " +
			"of `team_id`: the word for everyone in the chat, `channel`, `here`, `all` or `everyone`."},
			gen.EscalationStepInputEveryoneValues()),
		"call_target": OneOf(schema.StringAttribute{Optional: true, MarkdownDescription: "With `call`: `on_call`, " +
			"the On-call of `schedule_id`, or `people`, the people of `user_ids`."}, gen.EscalationStepInputCallTargetValues()),
		"gateway_id": schema.StringAttribute{Optional: true, Computed: true,
			PlanModifiers: []planmodifier.String{callGateway{}},
			MarkdownDescription: "With `call`: the `public_id` of the Notification gateway's Connection it calls " +
				"through, needed while more than one exists. Left out, Muster takes the only one, which is read into " +
				"the state and kept; set it again after replacing that gateway's Connection."},
		"wait_seconds": schema.Int64Attribute{Optional: true, MarkdownDescription: "With `wait`: the wait in " +
			"seconds, a whole number of minutes within Muster's `escalation.limits`, such as `600`."},
		"destination_id": schema.StringAttribute{Optional: true, MarkdownDescription: "With `webhook`: the " +
			"`public_id` of an outgoing webhook Destination in the mode `events` or `both`."},
		"repeat_from": schema.Int64Attribute{Optional: true, MarkdownDescription: "With `repeat`: the number of an " +
			"earlier step, from 1, to go back to."},
		"repeat_times": schema.Int64Attribute{Optional: true, MarkdownDescription: "With `repeat`: how many times " +
			"it goes back, within Muster's `escalation.limits`."},
		"working_hours_only": schema.BoolAttribute{Optional: true, Computed: true,
			PlanModifiers: []planmodifier.Bool{stepDefault{kinds: sendingStepKinds, value: types.BoolValue(false)}},
			MarkdownDescription: "With every kind but `wait` and `repeat`: whether the step happens only in the " +
				"Working hours of the chain's owning Team, else the Organization's. Defaults to `false` with those " +
				"kinds, and to none with `wait` and `repeat`, which refuse it."},
		"severity_condition": OneOf(schema.StringAttribute{Optional: true, Computed: true,
			PlanModifiers: []planmodifier.String{stepDefault{kinds: sendingStepKinds,
				value: types.StringValue(conditionAny)}},
			MarkdownDescription: "With every kind but `wait` and `repeat`: the Severity levels of the Alert Groups " +
				"the step happens for, `any`, only `critical`, or `below_critical`. Defaults to `any` with those " +
				"kinds, and to none with `wait` and `repeat`, which refuse it."}, gen.SeverityConditionValues()),
	}
}

func (r *escalationChainResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_escalation_chain"
}

func (r *escalationChainResource) Schema(_ context.Context, _ resource.SchemaRequest,
	resp *resource.SchemaResponse) {
	resp.Schema = escalationChainSchema
}

func escalationChainObject(name types.String) Object {
	return Object{Kind: "Escalation chain", Name: name.ValueString(), Schema: &escalationChainSchema}
}

func escalationChainETag(c *gen.EscalationChain) *string {
	return c.Etag
}

func (r *escalationChainResource) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var plan escalationChainModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateEscalationChainWithResponse(ctx, body)
	var chain *gen.EscalationChain
	var etag string
	if err == nil {
		chain, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, escalationChainETag)
	}
	if err != nil {
		resp.Diagnostics.Append(escalationChainObject(plan.Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	storeEscalationChain(ctx, chain, etag, &resp.State, &resp.Diagnostics)
}

func (r *escalationChainResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior escalationChainModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	answer, err := r.client.GetEscalationChainWithResponse(ctx, prior.ID.ValueString())
	var chain *gen.EscalationChain
	var etag string
	if err == nil {
		chain, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, escalationChainETag)
	}
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		name := prior.Name
		if !known(name) {
			name = prior.ID
		}
		resp.Diagnostics.Append(escalationChainObject(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	storeEscalationChain(ctx, chain, etag, &resp.State, &resp.Diagnostics)
}

func (r *escalationChainResource) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var plan, state escalationChainModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.UpdateEscalationChainWithResponse(ctx, state.ID.ValueString(),
		&gen.UpdateEscalationChainParams{IfMatch: state.ETag.ValueString()}, body)
	var chain *gen.EscalationChain
	var etag string
	if err == nil {
		chain, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, escalationChainETag)
	}
	if err != nil {
		resp.Diagnostics.Append(escalationChainObject(state.Name).ErrorDiagnostics(ctx, "update", err)...)
		return
	}
	storeEscalationChain(ctx, chain, etag, &resp.State, &resp.Diagnostics)
}

// Delete deletes the chain with its steps; Muster refuses one that a Route or a Team names, as it gives it.
func (r *escalationChainResource) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var state escalationChainModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	etag := state.ETag.ValueString()
	answer, err := r.client.DeleteEscalationChainWithResponse(ctx, state.ID.ValueString(),
		&gen.DeleteEscalationChainParams{IfMatch: &etag})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(escalationChainObject(state.Name).ErrorDiagnostics(ctx, "delete", err)...)
	}
}

func (r *escalationChainResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}

// input is the request body of the planned chain: each step with the fields the plan sets, and none other, since
// Muster refuses a field that the step's kind does not take.
func (m escalationChainModel) input(ctx context.Context, diags *diag.Diagnostics) gen.EscalationChainInput {
	description := ""
	assignString(m.Description, &description)
	in := gen.EscalationChainInput{Name: m.Name.ValueString(), Description: &description,
		Steps: []gen.EscalationStepInput{}}
	if known(m.OwningTeamID) {
		in.OwningTeamId.Set(m.OwningTeamID.ValueString())
	} else {
		in.OwningTeamId.SetNull()
	}
	steps, _ := asList[escalationStepModel](ctx, m.Steps, diags)
	for _, s := range steps {
		in.Steps = append(in.Steps, s.input(ctx, diags))
	}
	diags.Append(RequireManagedBy(&in)...)
	return in
}

func (s escalationStepModel) input(ctx context.Context, diags *diag.Diagnostics) gen.EscalationStepInput {
	in := gen.EscalationStepInput{Kind: gen.EscalationStepKind(s.Kind.ValueString()),
		Importance: pointerOf[gen.PageImportance](s.Importance), ScheduleId: pointerOf[string](s.ScheduleID),
		TeamId: pointerOf[string](s.TeamID), Everyone: pointerOf[gen.EscalationStepInputEveryone](s.Everyone),
		CallTarget: pointerOf[gen.EscalationStepInputCallTarget](s.CallTarget),
		GatewayId:  pointerOf[string](s.GatewayID), WaitSeconds: intOf(s.WaitSeconds),
		DestinationId: pointerOf[string](s.DestinationID), RepeatFrom: intOf(s.RepeatFrom),
		RepeatTimes: intOf(s.RepeatTimes), SeverityCondition: pointerOf[gen.SeverityCondition](s.SeverityCondition)}
	if known(s.WorkingHoursOnly) {
		in.WorkingHoursOnly = new(s.WorkingHoursOnly.ValueBool())
	}
	if users, ok := asList[string](ctx, s.UserIDs, diags); ok {
		in.UserIds = &users
	}
	return in
}

// escalationStepModelOf is a step as read: the fields of its kind, without the objects they name.
func escalationStepModelOf(ctx context.Context, st gen.EscalationStep, diags *diag.Diagnostics) escalationStepModel {
	m := escalationStepModel{Kind: types.StringValue(string(st.Kind)), Importance: stringOf(st.Importance),
		ScheduleID: stringOf(st.ScheduleId), UserIDs: types.ListNull(types.StringType), TeamID: stringOf(st.TeamId),
		Everyone: stringOf(st.Everyone), CallTarget: stringOf(st.CallTarget), GatewayID: stringOf(st.GatewayId),
		WaitSeconds: int64Of(st.WaitSeconds), DestinationID: stringOf(st.DestinationId),
		RepeatFrom: int64Of(st.RepeatFrom), RepeatTimes: int64Of(st.RepeatTimes), WorkingHoursOnly: types.BoolNull(),
		SeverityCondition: stringOf(st.SeverityCondition)}
	if st.UserIds != nil {
		m.UserIDs = listOf(ctx, nil, *st.UserIds, diags)
	}
	if st.WorkingHoursOnly != nil {
		m.WorkingHoursOnly = types.BoolValue(*st.WorkingHoursOnly)
	}
	return m
}

func storeEscalationChain(ctx context.Context, c *gen.EscalationChain, etag string, state *tfsdk.State,
	diags *diag.Diagnostics) {
	if etag == "" && c.Etag != nil {
		etag = *c.Etag
	}
	steps := make([]escalationStepModel, 0, len(c.Steps))
	for _, st := range c.Steps {
		steps = append(steps, escalationStepModelOf(ctx, st, diags))
	}
	m := escalationChainModel{ID: types.StringValue(c.Id), ETag: types.StringValue(etag),
		Name: types.StringValue(c.Name), Description: types.StringValue(c.Description),
		OwningTeamID: nullableStringOf(c.OwningTeamId), Steps: listOf(ctx, escalationStepType, steps, diags)}
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}
