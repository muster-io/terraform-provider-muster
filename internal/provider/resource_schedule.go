// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure   = (*scheduleResource)(nil)
	_ resource.ResourceWithImportState = (*scheduleResource)(nil)
)

// scheduleResource is muster_schedule: a Schedule of a Team with its Rotation layers, never its Overrides, which
// Responders make while they work (C-33.FR-5).
type scheduleResource struct {
	configuredClient
}

func newScheduleResource() resource.Resource {
	return &scheduleResource{}
}

type scheduleModel struct {
	ID             types.String `tfsdk:"id"`
	ETag           types.String `tfsdk:"etag"`
	TeamID         types.String `tfsdk:"team_id"`
	Name           types.String `tfsdk:"name"`
	TimeZone       types.String `tfsdk:"time_zone"`
	Main           types.Bool   `tfsdk:"main"`
	GapAlert       types.String `tfsdk:"gap_alert"`
	RotationLayers types.List   `tfsdk:"rotation_layers"`
}

type rotationLayerModel struct {
	ID           types.String `tfsdk:"id"`
	Name         types.String `tfsdk:"name"`
	UserIDs      types.List   `tfsdk:"user_ids"`
	ShiftLength  types.String `tfsdk:"shift_length"`
	ShiftSeconds types.Int64  `tfsdk:"shift_seconds"`
	HandoverTime types.String `tfsdk:"handover_time"`
	HandoverDay  types.String `tfsdk:"handover_day"`
	StartDate    types.String `tfsdk:"start_date"`
	Limits       types.Object `tfsdk:"limits"`
}

type rotationLimitsModel struct {
	Days  types.Set    `tfsdk:"days"`
	Start types.String `tfsdk:"start"`
	End   types.String `tfsdk:"end"`
}

var (
	rotationLimitsType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"days": types.SetType{ElemType: types.StringType}, "start": types.StringType, "end": types.StringType,
	}}
	rotationLayerType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"id": types.StringType, "name": types.StringType, "user_ids": types.ListType{ElemType: types.StringType},
		"shift_length": types.StringType, "shift_seconds": types.Int64Type, "handover_time": types.StringType,
		"handover_day": types.StringType, "start_date": types.StringType, "limits": rotationLimitsType,
	}}
)

var scheduleSchema = schema.Schema{
	MarkdownDescription: "A Schedule of a Team with its Rotation layers (the Schedule operations). Its Overrides " +
		"are operations, not configuration: the provider never writes them, and an Override made in the web UI " +
		"or through the API stays and shows no change. The next gap, whether the gap alert is active now and the " +
		"On-call are not attributes. The people of a Rotation layer must be able to be Paged — in the Team, not " +
		"Viewers and not disabled — when a save adds them, so a configuration that adds them to the Team with " +
		"`muster_team_member` names those resources in the Schedule's `depends_on`. Imported by its `public_id`.",
	Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Schedule's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag": ETagAttribute(),
		"team_id": schema.StringAttribute{Required: true, MarkdownDescription: "The `public_id` of the Team of the " +
			"Schedule. Muster refuses to move a Schedule, so a change replaces the resource.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
		"name": schema.StringAttribute{Required: true, MarkdownDescription: "The Schedule's name, unique in the " +
			"Team, ignoring case."},
		"time_zone": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The IANA time " +
			"zone of the Schedule, such as `Europe/Berlin`, in which its handovers and limits are wall-clock " +
			"times. Left out, the Organization's time zone when the Schedule is created, which it keeps after.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"main": schema.BoolAttribute{Optional: true, Computed: true, MarkdownDescription: "Whether the Schedule " +
			"is its Team's main Schedule, whose On-call is the Team's. `true` makes it main and the previous main " +
			"Schedule not, which changes that Schedule in Muster: a write or a destroy of it in the same apply stops " +
			"as changed in Muster since Terraform last read it, and the next plan reads it. Muster refuses `false` " +
			"on the main Schedule: set `true` on another one. Left out, Muster's: the first Schedule of a Team is " +
			"main, and stays main until another one is made main.",
			PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}},
		"gap_alert": OneOf(schema.StringAttribute{Optional: true, Computed: true,
			Default: stringdefault.StaticString(string(gen.ByDefault)),
			MarkdownDescription: "Whether the Schedule reports its gaps as the Internal alert `MusterScheduleGap`: " +
				"`by_default`, while it is its Team's main Schedule, `on` or `off`. Defaults to `by_default`."},
			gen.ScheduleGapAlertValues()),
		"rotation_layers": schema.ListNestedAttribute{
			Optional: true, Computed: true,
			MarkdownDescription: "The Rotation layers, from the lowest to the highest; a higher one overrides those " +
				"below. A layer is matched to the state by its position and keeps its `id` there; a layer added " +
				"after the last is new, and one left out at the end is deleted. Defaults to none.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Rotation layer's " +
					"`public_id`, which the next update sends back so that the layer keeps its identity.",
					PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
				"name": schema.StringAttribute{Required: true, MarkdownDescription: "The layer's name."},
				"user_ids": schema.ListAttribute{Required: true, ElementType: types.StringType,
					MarkdownDescription: "The `public_id`s of the people who take Shifts in turn, the first first."},
				"shift_length": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "How long a " +
					"Shift lasts: a `day`, a `week` handed over on `handover_day`, or `hours`, `shift_seconds` long."},
					gen.ShiftLengthValues()),
				"shift_seconds": schema.Int64Attribute{Optional: true, MarkdownDescription: "With `hours`, the " +
					"length of a Shift in seconds, whole hours, such as `43200`; Muster refuses it with the others."},
				"handover_time": schema.StringAttribute{Required: true, MarkdownDescription: "The wall-clock time " +
					"of the handovers, such as `10:00`."},
				"handover_day": OneOf(schema.StringAttribute{Optional: true, MarkdownDescription: "With `week`, " +
					"the day of the handover, such as `monday`; Muster refuses it with the others."},
					gen.WeekdayValues()),
				"start_date": schema.StringAttribute{Required: true, MarkdownDescription: "The day the first Shift " +
					"starts, at `handover_time`, with the first person, such as `2026-11-23`."},
				"limits": schema.SingleNestedAttribute{
					Optional: true,
					MarkdownDescription: "The days of the week, and optionally a time of day, to which the Shifts " +
						"are cut. Left out, none.",
					Attributes: map[string]schema.Attribute{
						"days": OneOf(schema.SetAttribute{Required: true, ElementType: types.StringType,
							MarkdownDescription: "The days, from `monday` to `sunday`."}, gen.WeekdayValues()),
						"start": schema.StringAttribute{Optional: true, MarkdownDescription: "With `end`, the " +
							"start of the time of day, such as `11:00`."},
						"end": schema.StringAttribute{Optional: true, MarkdownDescription: "With `start`, the end, " +
							"such as `19:00`; earlier than the start, it crosses midnight."},
					},
				},
			}},
			Default: listdefault.StaticValue(types.ListValueMust(rotationLayerType, []attr.Value{})),
		},
	},
}

func (r *scheduleResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_schedule"
}

func (r *scheduleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = scheduleSchema
}

func scheduleObject(name types.String) Object {
	return Object{Kind: "Schedule", Name: name.ValueString(), Schema: &scheduleSchema}
}

func scheduleETag(s *gen.Schedule) *string {
	return s.Etag
}

func (r *scheduleResource) get(ctx context.Context, id string) (*gen.Schedule, string, error) {
	answer, err := r.client.GetScheduleWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, scheduleETag)
}

func (r *scheduleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan scheduleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateScheduleWithResponse(ctx, body)
	var schedule *gen.Schedule
	var etag string
	if err == nil {
		schedule, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, scheduleETag)
	}
	if err != nil {
		resp.Diagnostics.Append(scheduleObject(plan.Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	storeSchedule(ctx, schedule, etag, &resp.State, &resp.Diagnostics)
}

func (r *scheduleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior scheduleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	schedule, etag, err := r.get(ctx, prior.ID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		name := prior.Name
		if !known(name) {
			name = prior.ID
		}
		resp.Diagnostics.Append(scheduleObject(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	storeSchedule(ctx, schedule, etag, &resp.State, &resp.Diagnostics)
}

func (r *scheduleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state scheduleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	prior, _ := asList[rotationLayerModel](ctx, state.RotationLayers, &resp.Diagnostics)
	body := plan.input(ctx, prior, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.UpdateScheduleWithResponse(ctx, state.ID.ValueString(),
		&gen.UpdateScheduleParams{IfMatch: state.ETag.ValueString()}, body)
	var schedule *gen.Schedule
	var etag string
	if err == nil {
		schedule, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, scheduleETag)
	}
	if err != nil {
		resp.Diagnostics.Append(scheduleObject(state.Name).ErrorDiagnostics(ctx, "update", err)...)
		return
	}
	storeSchedule(ctx, schedule, etag, &resp.State, &resp.Diagnostics)
}

// Delete deletes the Schedule with its Rotation layers and Overrides; Muster refuses one that an Escalation step names.
func (r *scheduleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state scheduleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	etag := state.ETag.ValueString()
	answer, err := r.client.DeleteScheduleWithResponse(ctx, state.ID.ValueString(),
		&gen.DeleteScheduleParams{IfMatch: &etag})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(scheduleObject(state.Name).ErrorDiagnostics(ctx, "delete", err)...)
	}
}

func (r *scheduleResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}

// input is the request body of the planned Schedule. Each Rotation layer takes the id of the layer at its position in
// prior, the state's layers (nil on create), so that it keeps its identity. A time zone or main that the plan does not
// know is left out: Muster's on create, kept on update.
func (m scheduleModel) input(ctx context.Context, prior []rotationLayerModel, diags *diag.Diagnostics) gen.ScheduleInput {
	in := gen.ScheduleInput{TeamId: m.TeamID.ValueString(), Name: m.Name.ValueString(),
		TimeZone: pointerOf[string](m.TimeZone), GapAlert: new(gen.ByDefault), RotationLayers: []gen.RotationLayerInput{}}
	if v := pointerOf[gen.ScheduleGapAlert](m.GapAlert); v != nil {
		in.GapAlert = v
	}
	if known(m.Main) {
		in.Main = new(m.Main.ValueBool())
	}
	layers, _ := asList[rotationLayerModel](ctx, m.RotationLayers, diags)
	for i, l := range layers {
		at := path.Root("rotation_layers").AtListIndex(i)
		users, _ := asList[string](ctx, l.UserIDs, diags)
		layer := gen.RotationLayerInput{Name: l.Name.ValueString(), UserIds: nonNil(users),
			ShiftLength: gen.ShiftLength(l.ShiftLength.ValueString()), ShiftSeconds: intOf(l.ShiftSeconds),
			HandoverTime: l.HandoverTime.ValueString(), HandoverDay: pointerOf[gen.Weekday](l.HandoverDay)}
		if i < len(prior) && known(prior[i].ID) {
			layer.Id = new(prior[i].ID.ValueString())
		}
		start, err := time.Parse(time.DateOnly, l.StartDate.ValueString())
		if err != nil {
			diags.AddAttributeError(at.AtName("start_date"), "Invalid start_date",
				fmt.Sprintf("%q is not a date YYYY-MM-DD, such as 2026-11-23.", l.StartDate.ValueString()))
			continue
		}
		layer.StartDate = openapi_types.Date{Time: start}
		layer.Limits.SetNull()
		if lm, ok := asObject[rotationLimitsModel](ctx, l.Limits, diags); ok {
			days, _ := asSet[string](ctx, lm.Days, diags)
			weekdays := make([]gen.Weekday, len(days))
			for j, d := range days {
				weekdays[j] = gen.Weekday(d)
			}
			layer.Limits.Set(gen.RotationLimits{Days: weekdays, Start: pointerOf[string](lm.Start),
				End: pointerOf[string](lm.End)})
		}
		in.RotationLayers = append(in.RotationLayers, layer)
	}
	diags.Append(RequireManagedBy(&in)...)
	return in
}

func storeSchedule(ctx context.Context, s *gen.Schedule, etag string, state *tfsdk.State, diags *diag.Diagnostics) {
	if etag == "" && s.Etag != nil {
		etag = *s.Etag
	}
	layers := make([]rotationLayerModel, 0, len(s.RotationLayers))
	for _, l := range s.RotationLayers {
		layer := rotationLayerModel{ID: types.StringValue(l.Id), Name: types.StringValue(l.Name),
			UserIDs: listOf(ctx, nil, l.UserIds, diags), ShiftLength: types.StringValue(string(l.ShiftLength)),
			ShiftSeconds: int64Of(l.ShiftSeconds), HandoverTime: types.StringValue(l.HandoverTime),
			HandoverDay: stringOf(l.HandoverDay), StartDate: types.StringValue(l.StartDate.Format(time.DateOnly)),
			Limits: types.ObjectNull(rotationLimitsType.AttrTypes)}
		if l.Limits.IsSpecified() && !l.Limits.IsNull() {
			lm := l.Limits.MustGet()
			days := make([]string, len(lm.Days))
			for i, d := range lm.Days {
				days[i] = string(d)
			}
			layer.Limits = objectOf(ctx, rotationLimitsType, rotationLimitsModel{Days: setOf(ctx, days, diags),
				Start: stringOf(lm.Start), End: stringOf(lm.End)}, diags)
		}
		layers = append(layers, layer)
	}
	m := scheduleModel{ID: types.StringValue(s.Id), ETag: types.StringValue(etag), TeamID: types.StringValue(s.TeamId),
		Name: types.StringValue(s.Name), TimeZone: types.StringValue(s.TimeZone), Main: types.BoolValue(s.Main),
		GapAlert: types.StringValue(string(s.GapAlert)), RotationLayers: listOf(ctx, rotationLayerType, layers, diags)}
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}
