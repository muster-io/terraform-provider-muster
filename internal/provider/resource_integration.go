// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"maps"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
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
	_ resource.ResourceWithConfigure   = (*integrationResource)(nil)
	_ resource.ResourceWithImportState = (*integrationResource)(nil)
)

// integrationResource is muster_integration: an Integration, where Alertmanager sends its alerts.
type integrationResource struct {
	configuredClient
}

func newIntegrationResource() resource.Resource {
	return &integrationResource{}
}

type integrationModel struct {
	ID                     types.String `tfsdk:"id"`
	ETag                   types.String `tfsdk:"etag"`
	Name                   types.String `tfsdk:"name"`
	Description            types.String `tfsdk:"description"`
	ConnectionMode         types.String `tfsdk:"connection_mode"`
	StaticLabels           types.Map    `tfsdk:"static_labels"`
	DuplicateWindowSeconds types.Int64  `tfsdk:"duplicate_window_seconds"`
	Heartbeat              types.Object `tfsdk:"heartbeat"`
	IngestURL              types.String `tfsdk:"ingest_url"`
}

type integrationHeartbeatModel struct {
	Enabled        types.Bool  `tfsdk:"enabled"`
	TimeoutSeconds types.Int64 `tfsdk:"timeout_seconds"`
}

// The defaults of an Integration: those of Muster's form, integration.duplicate_window and
// integration.heartbeat_timeout.
const (
	integrationDuplicateWindow  = 45
	integrationHeartbeatTimeout = 300
)

var integrationHeartbeatType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
	"enabled": types.BoolType, "timeout_seconds": types.Int64Type,
}}

var integrationSchema = schema.Schema{
	MarkdownDescription: "An Integration: where Alertmanager sends its alerts, with an Integration token " +
		"(`muster_integration_token`). An optional attribute that the configuration leaves out takes the default " +
		"it states, so that a change made elsewhere is undone by the next apply. Its warnings, counts and the " +
		"Heartbeat's state are not attributes. Imported by its `public_id`; the built-in Integration \"Muster\" of " +
		"Internal alerts cannot be managed.",
	Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Integration's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag": ETagAttribute(),
		"name": schema.StringAttribute{Required: true, MarkdownDescription: "The Integration's name, unique in " +
			"the Organization."},
		"description": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""),
			MarkdownDescription: "The description. Defaults to empty."},
		"connection_mode": OneOf(schema.StringAttribute{Optional: true, Computed: true,
			Default:             stringdefault.StaticString(string(gen.IntegrationInputConnectionModeWebhookOnly)),
			MarkdownDescription: "The Connection mode; the only one is `webhook_only`, the default."},
			gen.IntegrationInputConnectionModeValues()),
		"static_labels": schema.MapAttribute{Optional: true, Computed: true, ElementType: types.StringType,
			Default: mapdefault.StaticValue(types.MapValueMust(types.StringType, map[string]attr.Value{})),
			MarkdownDescription: "Labels that Muster adds to every Alert of the Integration; an Alert's own value " +
				"wins. Defaults to none."},
		"duplicate_window_seconds": schema.Int64Attribute{Optional: true, Computed: true,
			Default: int64default.StaticInt64(integrationDuplicateWindow),
			MarkdownDescription: fmt.Sprintf("How long a copy of the same webhook, such as from the other "+
				"Alertmanager of an HA pair, counts as a duplicate. Defaults to %d.", integrationDuplicateWindow)},
		"heartbeat": schema.SingleNestedAttribute{Optional: true, Computed: true,
			MarkdownDescription: fmt.Sprintf("The Heartbeat: an always-firing alert that tells Muster that "+
				"Alertmanager reaches it. Defaults to disabled with a timeout of %d seconds.",
				integrationHeartbeatTimeout),
			Attributes: map[string]schema.Attribute{
				"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
					MarkdownDescription: "Whether Muster expects the Heartbeat. Defaults to `false`."},
				"timeout_seconds": schema.Int64Attribute{Optional: true, Computed: true,
					Default: int64default.StaticInt64(integrationHeartbeatTimeout),
					MarkdownDescription: fmt.Sprintf("How long without a signal the Heartbeat is lost. Defaults "+
						"to %d.", integrationHeartbeatTimeout)},
			},
			Default: objectdefault.StaticValue(types.ObjectValueMust(integrationHeartbeatType.AttrTypes, map[string]attr.Value{
				"enabled": types.BoolValue(false), "timeout_seconds": types.Int64Value(integrationHeartbeatTimeout),
			})),
		},
		"ingest_url": schema.StringAttribute{Computed: true, MarkdownDescription: "The ingestion endpoint, " +
			"`MUSTER_INGEST_URL` with `/api/v1/ingest`, where Alertmanager sends its webhooks with a token of the " +
			"Integration.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
	},
}

func (r *integrationResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_integration"
}

func (r *integrationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = integrationSchema
}

func integrationObject(name types.String) Object {
	return Object{Kind: "Integration", Name: name.ValueString(), Schema: &integrationSchema}
}

func integrationETag(in *gen.Integration) *string {
	return in.Etag
}

func (r *integrationResource) get(ctx context.Context, id string) (*gen.Integration, string, error) {
	answer, err := r.client.GetIntegrationWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, integrationETag)
}

func (r *integrationResource) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var plan integrationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateIntegrationWithResponse(ctx, body)
	var in *gen.Integration
	var etag string
	if err == nil {
		in, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, integrationETag)
	}
	if err != nil {
		resp.Diagnostics.Append(integrationObject(plan.Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	storeIntegration(ctx, in, etag, &resp.State, &resp.Diagnostics)
}

func (r *integrationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior integrationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	in, etag, err := r.get(ctx, prior.ID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		name := prior.Name
		if !known(name) {
			name = prior.ID
		}
		resp.Diagnostics.Append(integrationObject(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	storeIntegration(ctx, in, etag, &resp.State, &resp.Diagnostics)
}

func (r *integrationResource) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var plan, state integrationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.UpdateIntegrationWithResponse(ctx, state.ID.ValueString(),
		&gen.UpdateIntegrationParams{IfMatch: state.ETag.ValueString()}, body)
	var in *gen.Integration
	var etag string
	if err == nil {
		in, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, integrationETag)
	}
	if err != nil {
		resp.Diagnostics.Append(integrationObject(state.Name).ErrorDiagnostics(ctx, "update", err)...)
		return
	}
	storeIntegration(ctx, in, etag, &resp.State, &resp.Diagnostics)
}

func (r *integrationResource) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var state integrationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	etag := state.ETag.ValueString()
	answer, err := r.client.DeleteIntegrationWithResponse(ctx, state.ID.ValueString(),
		&gen.DeleteIntegrationParams{IfMatch: &etag})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(integrationObject(state.Name).ErrorDiagnostics(ctx, "delete", err)...)
	}
}

// ImportState imports an Integration by its public_id; the built-in one, which cannot be edited or deleted, is
// refused (C-33.FR-14).
func (r *integrationResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	in, _, err := r.get(ctx, req.ID)
	switch {
	case err == nil && in.Builtin:
		resp.Diagnostics.AddError("The built-in Integration cannot be managed",
			fmt.Sprintf("%s is the built-in Integration %q of Muster's Internal alerts, which cannot be edited or "+
				"deleted: no resource manages it.", req.ID, in.Name))
		return
	case err != nil && !NotFound(err):
		resp.Diagnostics.Append(Object{Kind: "Integration", Name: req.ID}.ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	ImportByID(ctx, req, resp)
}

// input is the request body of the planned Integration; an attribute that the plan does not know yet takes its
// default.
func (m integrationModel) input(ctx context.Context, diags *diag.Diagnostics) gen.IntegrationInput {
	in := gen.IntegrationInput{Name: m.Name.ValueString(), ConnectionMode: gen.IntegrationInputConnectionModeWebhookOnly,
		StaticLabels: gen.Labels{}, DuplicateWindowSeconds: integrationDuplicateWindow,
		Heartbeat: gen.HeartbeatSettingsInput{TimeoutSeconds: new(integrationHeartbeatTimeout)}}
	description := ""
	assignString(m.Description, &description)
	in.Description = &description
	if v := pointerOf[gen.IntegrationInputConnectionMode](m.ConnectionMode); v != nil {
		in.ConnectionMode = *v
	}
	if known(m.StaticLabels) {
		labels := map[string]string{}
		diags.Append(m.StaticLabels.ElementsAs(ctx, &labels, false)...)
		in.StaticLabels = labels
	}
	assignInt(m.DuplicateWindowSeconds, &in.DuplicateWindowSeconds)
	if hb, ok := asObject[integrationHeartbeatModel](ctx, m.Heartbeat, diags); ok {
		assignBool(hb.Enabled, &in.Heartbeat.Enabled)
		assignInt(hb.TimeoutSeconds, in.Heartbeat.TimeoutSeconds)
	}
	diags.Append(RequireManagedBy(&in)...)
	return in
}

func storeIntegration(ctx context.Context, in *gen.Integration, etag string, state *tfsdk.State,
	diags *diag.Diagnostics) {
	description := ""
	if in.Description != nil {
		description = *in.Description
	}
	labels := map[string]string{}
	maps.Copy(labels, in.StaticLabels)
	staticLabels, d := types.MapValueFrom(ctx, types.StringType, labels)
	diags.Append(d...)
	m := integrationModel{
		ID: types.StringValue(in.Id), ETag: types.StringValue(etag), Name: types.StringValue(in.Name),
		Description: types.StringValue(description), ConnectionMode: types.StringValue(string(in.ConnectionMode)),
		StaticLabels: staticLabels, DuplicateWindowSeconds: types.Int64Value(int64(in.DuplicateWindowSeconds)),
		Heartbeat: objectOf(ctx, integrationHeartbeatType, integrationHeartbeatModel{
			Enabled:        types.BoolValue(in.Heartbeat.Enabled),
			TimeoutSeconds: types.Int64Value(int64(in.Heartbeat.TimeoutSeconds))}, diags),
		IngestURL: stringOf(in.IngestUrl),
	}
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}
