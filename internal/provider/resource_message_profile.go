// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type messageProfileResource struct{ configuredClient }

func newMessageProfileResource() resource.Resource { return &messageProfileResource{} }

type messageProfileModel struct {
	ID           types.String `tfsdk:"id"`
	ETag         types.String `tfsdk:"etag"`
	ManagedBy    types.String `tfsdk:"managed_by"`
	Review       types.String `tfsdk:"profile_change_id"`
	Name         types.String `tfsdk:"name"`
	Owner        types.String `tfsdk:"owning_team_id"`
	Document     types.Object `tfsdk:"document"`
	Revision     types.Int64  `tfsdk:"content_revision"`
	Default      types.String `tfsdk:"default_profile_id"`
	Replacements types.List   `tfsdk:"replacements"`
	Reset        types.List   `tfsdk:"reset_route_ids"`
}

type replacementModel struct {
	Route   types.String `tfsdk:"route_id"`
	Profile types.String `tfsdk:"profile_id"`
	Inherit types.Bool   `tfsdk:"inherit"`
}

func resetRoutesAttribute() schema.ListAttribute {
	return schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "When replacing the Organization default, reset these customized inheriting Routes to the new default instead of pinning their old choice."}
}

var messageProfileSchema = schema.Schema{
	MarkdownDescription: "A custom Message profile. Creation requires message-profiles:read and message-profiles:write. Import by public ID. Transfer or delete one profile or delete one block per plan. Apply replacement choices before removing this resource so destroy can use them from state.",
	Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Message profile public ID.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag":               ETagAttribute(),
		"managed_by":         managedAttribute(),
		"profile_change_id":  reviewAttribute(),
		"name":               schema.StringAttribute{Required: true, MarkdownDescription: "The unique name of this Message profile."},
		"owning_team_id":     schema.StringAttribute{Optional: true, MarkdownDescription: "The owning Team. Omit for an Organization profile."},
		"content_revision":   schema.Int64Attribute{Computed: true, MarkdownDescription: "Revision of the saved document."},
		"document":           documentAttribute(),
		"default_profile_id": schema.StringAttribute{Optional: true, MarkdownDescription: "Replacement when transfer or destroy removes the current Organization default."},
		"replacements": schema.ListNestedAttribute{Optional: true, MarkdownDescription: "Replacement assignments for incompatible Routes on transfer or destroy.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"route_id":   schema.StringAttribute{Required: true, MarkdownDescription: "The incompatible Route."},
				"profile_id": schema.StringAttribute{Optional: true, MarkdownDescription: "The replacement profile ID."},
				"inherit":    schema.BoolAttribute{Optional: true, MarkdownDescription: "Set true to inherit the final Organization default instead of setting profile_id."},
			}}},
		"reset_route_ids": resetRoutesAttribute(),
	},
}

func (r *messageProfileResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_message_profile"
}

func (r *messageProfileResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = messageProfileSchema
}

func (m messageProfileModel) object() Object {
	return Object{Kind: "Message profile", Name: m.Name.ValueString(), Schema: &messageProfileSchema}
}

func (m messageProfileModel) replacements(ctx context.Context, op *gen.ProfileChange, diags *diag.Diagnostics) {
	op.DefaultProfileId = pointerOf[string](m.Default)
	if ids, ok := asList[string](ctx, m.Reset, diags); ok {
		op.ResetRouteIds = &ids
	}
	items, ok := asList[replacementModel](ctx, m.Replacements, diags)
	if !ok {
		return
	}
	choices := make([]gen.ProfileReplacement, len(items))
	for i, item := range items {
		if item.Inherit.ValueBool() == known(item.Profile) || item.Route.IsNull() {
			diags.AddAttributeError(path.Root("replacements").AtListIndex(i), "Incomplete Message profile replacement",
				"Choose a Route and either profile_id or inherit = true.")
			continue
		}
		choices[i].RouteId = item.Route.ValueString()
		if item.Inherit.ValueBool() {
			choices[i].ProfileId.SetNull()
		} else {
			choices[i].ProfileId.Set(item.Profile.ValueString())
		}
	}
	op.Replacements = &choices
}

func (r *messageProfileResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg messageProfileModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cfg.validate(ctx, &resp.Diagnostics)
}

func (m messageProfileModel) validate(ctx context.Context, diags *diag.Diagnostics) {
	if known(m.Name) && strings.TrimSpace(m.Name.ValueString()) != m.Name.ValueString() {
		diags.AddAttributeError(path.Root("name"), "Invalid Message profile name", "Remove leading and trailing whitespace.")
	}
	if known(m.Owner) && !canonicalProfileID(m.Owner.ValueString()) {
		diags.AddAttributeError(path.Root("owning_team_id"), "Noncanonical owning Team ID", profileIDHint)
	}
	if fullyKnown(ctx, m.Document) {
		decodeProfile(m.Document, &gen.MessageProfileDocument{}, diags)
	}
	if fullyKnown(ctx, m.Replacements) && fullyKnown(ctx, m.Reset) {
		m.replacements(ctx, &gen.ProfileChange{}, diags)
	}
}

func blockIDs(doc gen.MessageProfileDocument) map[string]bool {
	ids := map[string]bool{}
	for _, b := range doc.Blocks {
		ids[b.Id] = true
	}
	if doc.ProfileChannels != nil {
		for _, channel := range *doc.ProfileChannels {
			if channel.Blocks != nil {
				for _, b := range *channel.Blocks {
					ids[b.Id] = true
				}
			}
		}
	}
	return ids
}

func (m messageProfileModel) operation(ctx context.Context, prior messageProfileModel, destroy bool,
	diags *diag.Diagnostics) gen.ProfileChange {
	var op gen.ProfileChange
	if destroy {
		op.Action = gen.DeleteProfile
	} else {
		if !fullyKnown(ctx, m.Document) || m.Owner.IsUnknown() {
			diags.AddError("Message profile change is unknown", "Resolve the owner and document before planning a change to an existing profile.")
			return op
		}
		if !m.Owner.Equal(prior.Owner) {
			op.Action = gen.TransferProfile
			if m.Owner.IsNull() {
				op.OwningTeamId.SetNull()
			} else {
				op.OwningTeamId.Set(m.Owner.ValueString())
			}
		}
		if !m.Document.Equal(prior.Document) {
			var before, after gen.MessageProfileDocument
			decodeProfile(prior.Document, &before, diags)
			decodeProfile(m.Document, &after, diags)
			ids := blockIDs(before)
			for id := range blockIDs(after) {
				delete(ids, id)
			}
			if len(ids) > 1 || op.Action != "" {
				diags.AddError("Plan one Message profile operation at a time", "Separate a transfer or a block deletion from other edits.")
				return op
			}
			if len(ids) == 1 {
				op.Action = gen.DeleteBlock
				op.BlockId = new(slices.Collect(maps.Keys(ids))[0])
			}
		}
	}
	if op.Action != "" {
		op.ProfileId.Set(prior.ID.ValueString())
		if op.Action != gen.DeleteBlock {
			if m.Default.IsUnknown() || !fullyKnown(ctx, m.Replacements) || !fullyKnown(ctx, m.Reset) {
				diags.AddError("Unknown Message profile replacement", "Resolve the replacement choices before saving this plan.")
			} else {
				m.replacements(ctx, &op, diags)
			}
		}
	}
	return op
}

func (r *messageProfileResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.client == nil {
		return
	}
	destroy := req.Plan.Raw.IsNull()
	if !destroy {
		planManagement(ctx, req, resp)
		var cfg messageProfileModel
		resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
		if !resp.Diagnostics.HasError() {
			cfg.validate(ctx, &resp.Diagnostics)
		}
		if resp.Diagnostics.HasError() {
			return
		}
	}
	if req.State.Raw.IsNull() {
		if profilesReady(ctx, r.client, &resp.Diagnostics) {
			profileCatalogue(ctx, r.client, &resp.Diagnostics)
		}
		return
	}
	var prior messageProfileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	m := prior
	if !destroy {
		resp.Diagnostics.Append(resp.Plan.Get(ctx, &m)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	op := m.operation(ctx, prior, destroy, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if op.Action == "" {
		if m.Document.Equal(prior.Document) {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("content_revision"), prior.Revision)...)
		}
		planETag(ctx, req, resp)
		return
	}
	if !destroy && !m.Name.Equal(prior.Name) {
		resp.Diagnostics.AddError("Plan one Message profile operation at a time", "Rename the profile in a separate plan.")
		return
	}
	impact := reviewProfileChange(ctx, r.client, prior.object(), prior.ETag.ValueString(), op, resp)
	if impact == nil || destroy {
		return
	}
	if op.Action == gen.DeleteBlock {
		for _, p := range impact.Profiles {
			if p.Id == prior.ID.ValueString() && p.After != nil && m.Document.Equal(
				profileObject(ctx, nestedType(ctx, messageProfileSchema, path.Root("document")), p.After, m.Document, &resp.Diagnostics)) {
				planETag(ctx, req, resp)
				return
			}
		}
		resp.Diagnostics.AddAttributeError(path.Root("document"), "The plan differs from the block deletion",
			"Match the resulting document shown in the analysis, including changes to saved positions. Apply other edits separately.")
		return
	}
	planETag(ctx, req, resp)
}

func messageProfileETag(p *gen.MessageProfile) *string { return p.Etag }

func (m messageProfileModel) store(ctx context.Context, p *gen.MessageProfile, etag string, state *tfsdk.State, diags *diag.Diagnostics) {
	if known(nullableStringOf(p.SystemKey)) {
		diags.AddError("Built-in Message profiles are read-only", "Use data.muster_message_profile_builtin to select the preset.")
		return
	}
	m.ID, m.ETag, m.Name = types.StringValue(p.Id), types.StringValue(etag), types.StringValue(p.Name)
	m.ManagedBy, m.Owner = nullableStringOf(p.ManagedBy), nullableStringOf(p.OwningTeamId)
	m.Revision = types.Int64Value(p.ContentRevision)
	m.Document = profileObject(ctx, nestedType(ctx, messageProfileSchema, path.Root("document")), p.Document, m.Document, diags)
	if m.Review.IsUnknown() {
		m.Review = types.StringNull()
	}
	if !diags.HasError() {
		diags.Append(state.Set(ctx, m)...)
	}
}

func (r *messageProfileResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan messageProfileModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) || !profilesReady(ctx, r.client, &resp.Diagnostics) {
		return
	}
	plan.validate(ctx, &resp.Diagnostics)
	if profileCatalogue(ctx, r.client, &resp.Diagnostics) == nil {
		return
	}
	body := gen.CreateMessageProfileInput{Name: plan.Name.ValueString(), Document: &gen.MessageProfileDocument{}}
	if known(plan.Owner) {
		body.OwningTeamId.Set(plan.Owner.ValueString())
	}
	decodeProfile(plan.Document, body.Document, &resp.Diagnostics)
	resp.Diagnostics.Append(RequireManagedBy(&body)...)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateMessageProfileWithResponse(ctx, body)
	var p *gen.MessageProfile
	var etag string
	if err == nil {
		p, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, messageProfileETag)
	}
	if err != nil {
		resp.Diagnostics.Append(plan.object().ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	plan.store(ctx, p, etag, &resp.State, &resp.Diagnostics)
}

func (r *messageProfileResource) read(ctx context.Context, m messageProfileModel, refresh bool, state *tfsdk.State, diags *diag.Diagnostics) {
	answer, err := r.client.GetMessageProfileWithResponse(ctx, m.ID.ValueString())
	var p *gen.MessageProfile
	var etag string
	if err == nil {
		p, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, messageProfileETag)
	}
	if refresh && RemoveIfNotFound(ctx, err, state) {
		return
	}
	if err != nil {
		diags.Append(m.object().ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	m.store(ctx, p, etag, state, diags)
}

func (r *messageProfileResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior messageProfileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) || !profilesReady(ctx, r.client, &resp.Diagnostics) {
		return
	}
	r.read(ctx, prior, true, &resp.State, &resp.Diagnostics)
}

func (r *messageProfileResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior messageProfileModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	plan.validate(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	op := plan.operation(ctx, prior, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if op.Action != "" {
		applyProfileChange(ctx, r.client, prior.object(), prior.ETag.ValueString(), op, req.Private, &req.Plan, &resp.Diagnostics)
		if !resp.Diagnostics.HasError() {
			r.read(ctx, plan, false, &resp.State, &resp.Diagnostics)
		}
		return
	}
	if !profilesReady(ctx, r.client, &resp.Diagnostics) {
		return
	}
	body := gen.UpdateMessageProfileInput{Name: new(plan.Name.ValueString())}
	if !plan.Document.Equal(prior.Document) {
		body.Document = &gen.MessageProfileDocument{}
		decodeProfile(plan.Document, body.Document, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(RequireManagedBy(&body)...)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.UpdateMessageProfileWithResponse(ctx, prior.ID.ValueString(),
		&gen.UpdateMessageProfileParams{IfMatch: prior.ETag.ValueString()}, body)
	var p *gen.MessageProfile
	var etag string
	if err == nil {
		p, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, messageProfileETag)
	}
	if err != nil {
		resp.Diagnostics.Append(prior.object().ErrorDiagnostics(ctx, "update", err)...)
		return
	}
	plan.store(ctx, p, etag, &resp.State, &resp.Diagnostics)
}

func (r *messageProfileResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior messageProfileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	op := prior.operation(ctx, prior, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	applyProfileChange(ctx, r.client, prior.object(), prior.ETag.ValueString(), op, req.Private, nil, &resp.Diagnostics)
}

func (r *messageProfileResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}
