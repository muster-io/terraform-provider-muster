// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

func messageProfileAssignmentAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{Optional: true, Computed: true,
		MarkdownDescription: "Message presentation, independent of the Route profile. A new Route inherits by default. Omission on update or adoption keeps the current choice and differences.",
		Attributes: map[string]schema.Attribute{
			"profile_id": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "Explicit Message profile ID. Null or omitted keeps the choice."},
			"inherit":    schema.BoolAttribute{Optional: true, Computed: true, MarkdownDescription: "Set true to return to the Organization default. Review the loss of local settings in the plan."},
			"route_override": schema.SingleNestedAttribute{Optional: true, Computed: true, Attributes: overrideAttributes(),
				MarkdownDescription: "Common Route differences. Omit to keep them, use {} to clear them."},
			"route_channels": channelsAttribute(true),
		}}
}

func assignmentState(ctx context.Context, p *gen.RouteMessageProfile, prior types.Object, diags *diag.Diagnostics) types.Object {
	typ := nestedType(ctx, defaultRouteSchema, path.Root("message_profile"))
	if p == nil {
		return types.ObjectNull(typ.AttrTypes)
	}
	fields := map[string]any{"inherit": true, "route_override": gen.ProfileOverride{}, "route_channels": gen.ProfileChannels{}}
	if id := nullableStringOf(p.ProfileId); known(id) {
		fields["profile_id"], fields["inherit"] = id.ValueString(), false
	}
	if p.RouteOverride != nil {
		fields["route_override"] = p.RouteOverride
	}
	if p.RouteChannels != nil {
		fields["route_channels"] = p.RouteChannels
	}
	return profileObject(ctx, typ, fields, prior, diags)
}

// Read configuration, not the merged plan, to distinguish an omitted layer
// from an explicit empty layer and an absent choice from inheritance.
func configuredAssignment(ctx context.Context, cfg tfsdk.Config, diags *diag.Diagnostics) types.Object {
	var v types.Object
	diags.Append(cfg.GetAttribute(ctx, path.Root("message_profile"), &v)...)
	return v
}

func assignmentInput(cfg types.Object, diags *diag.Diagnostics) *gen.RouteMessageProfile {
	if cfg.IsNull() {
		return nil
	}
	p := new(gen.RouteMessageProfile)
	decodeProfile(cfg, p, diags)
	if diags.HasError() {
		return nil
	}
	inherit, _ := cfg.Attributes()["inherit"].(types.Bool)
	if inherit.ValueBool() {
		if p.ProfileId.IsSpecified() {
			diags.AddAttributeError(path.Root("message_profile"), "Conflicting Message profile choices", "Choose either profile_id or inherit = true.")
		}
		p.ProfileId.SetNull()
	} else if known(inherit) && !p.ProfileId.IsSpecified() {
		diags.AddAttributeError(path.Root("message_profile").AtName("inherit"), "Missing Message profile ID", "Set profile_id, choose inherit = true, or omit both attributes.")
	}
	return p
}

func writeAssignment(ctx context.Context, c *client.Client, cfg tfsdk.Config, in *gen.RouteInput, diags *diag.Diagnostics) {
	v := configuredAssignment(ctx, cfg, diags)
	if !v.IsNull() && profilesReady(ctx, c, diags) {
		in.MessageProfile = assignmentInput(v, diags)
	}
}

// An owner change can require a replacement even when the assignment is
// omitted. An inheritor without a change of choice cannot become incompatible.
func routeOperation(prior routeSettings, owner types.String, choice *gen.RouteMessageProfile, diags *diag.Diagnostics) gen.ProfileChange {
	var op gen.ProfileChange
	if !known(prior.MessageProfile) {
		if choice != nil {
			diags.AddError("Cannot read the Route's Message profile", "Check profile read access and run a new plan with refresh.")
		}
		return op
	}
	id, _ := prior.MessageProfile.Attributes()["profile_id"].(types.String)
	assign := choice != nil && choice.ProfileId.IsSpecified() && !nullableStringOf(choice.ProfileId).Equal(id)
	if !owner.Equal(prior.OwningTeamID) && (known(id) || assign) {
		if owner.IsUnknown() {
			diags.AddError("Unknown Route owner", "Resolve the new owning Team before reviewing this Message profile change.")
			return op
		}
		op.Action = gen.ChangeRouteOwner
		if owner.IsNull() {
			op.OwningTeamId.SetNull()
		} else {
			op.OwningTeamId.Set(owner.ValueString())
		}
		if assign {
			op.Replacements = &[]gen.ProfileReplacement{{RouteId: prior.ID.ValueString(), ProfileId: choice.ProfileId}}
		}
	} else if assign {
		op.Action, op.ProfileId = gen.AssignRoute, choice.ProfileId
	}
	if op.Action != "" {
		op.RouteId = new(prior.ID.ValueString())
	}
	return op
}

// A legacy label edit can add or remove block settings in either Route
// layer. Muster chooses their block IDs from the effective presentations.
// Keep explicit layers and the choice, but read back any derived layers.
func plannedAssignment(ctx context.Context, prior, cfg types.Object, projectLabels bool, diags *diag.Diagnostics) types.Object {
	if !known(prior) {
		return prior
	}
	fields := prior.Attributes()
	config := cfg.Attributes()
	for name, value := range fields {
		if v := config[name]; v != nil && !v.IsNull() {
			fields[name] = v
			continue
		}
		if !projectLabels {
			continue
		}
		switch layer := value.(type) {
		case types.Object:
			fields[name] = types.ObjectUnknown(layer.AttributeTypes(ctx))
		case types.Map:
			fields[name] = types.MapUnknown(layer.ElementType(ctx))
		}
	}
	value, d := types.ObjectValue(prior.AttributeTypes(ctx), fields)
	diags.Append(d...)
	return value
}

func planAssignment(ctx context.Context, c *client.Client, o Object, prior, plan routeSettings,
	req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || resp.Diagnostics.HasError() {
		return
	}
	planManagement(ctx, req, resp)
	cfg := configuredAssignment(ctx, req.Config, &resp.Diagnostics)
	if !cfg.IsNull() && !profilesReady(ctx, c, &resp.Diagnostics) {
		return
	}
	if req.State.Raw.IsNull() {
		return
	}
	choice := assignmentInput(cfg, &resp.Diagnostics)
	op := routeOperation(prior, plan.OwningTeamID, choice, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if op.Action == "" {
		projectLabels := !plan.OwnMessageLabels.Equal(prior.OwnMessageLabels) ||
			plan.OwnMessageLabels.ValueBool() && !plan.MessageLabels.Equal(prior.MessageLabels)
		if known(plan.OwnMessageLabels) && !plan.OwnMessageLabels.ValueBool() && !plan.MessageLabels.IsNull() {
			// On the Default route the omitted list otherwise keeps the old
			// value even when its ownership is explicitly cleared.
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("message_labels"), types.ListNull(types.StringType))...)
		}
		value := plannedAssignment(ctx, prior.MessageProfile, cfg, projectLabels, &resp.Diagnostics)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("message_profile"), value)...)
	} else {
		if !onlyProfileChange(req, resp, "message_profile", "owning_team_id", "own_message_labels", "message_labels") {
			return
		}
		impact := reviewProfileChange(ctx, c, o, prior.ETag.ValueString(), op, resp)
		if impact == nil {
			return
		}
		planRouteImpact(ctx, prior.ID.ValueString(), *impact, cfg, req, resp)
	}
	planETag(ctx, req, resp)
}

func planRouteImpact(ctx context.Context, id string, impact gen.ProfileImpact, cfg types.Object,
	req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	for _, route := range impact.Routes {
		if route.Id != id || route.After == nil {
			continue
		}
		a := route.After
		after := assignmentState(ctx, &gen.RouteMessageProfile{ProfileId: a.ProfileId, RouteOverride: a.RouteOverride,
			RouteChannels: a.RouteChannels}, cfg, &resp.Diagnostics)
		for name, v := range cfg.Attributes() {
			if !v.IsNull() && !v.Equal(after.Attributes()[name]) {
				resp.Diagnostics.AddAttributeError(path.Root("message_profile").AtName(name), "Plan one Message profile operation at a time",
					"Apply local differences separately after the new assignment.")
			}
		}
		var own types.Bool
		var labels types.List
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("own_message_labels"), &own)...)
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("message_labels"), &labels)...)
		final := types.ListNull(types.StringType)
		if a.MessageLabels != nil {
			final = listOf(ctx, nil, *a.MessageLabels, &resp.Diagnostics)
		}
		if !own.IsNull() && !own.Equal(types.BoolValue(a.MessageLabels != nil)) || !labels.IsNull() && !labels.Equal(final) {
			resp.Diagnostics.AddError("Plan one Message profile operation at a time", "Apply the Route's label settings separately after the new assignment.")
			return
		}
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("message_profile"), after)...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("own_message_labels"), types.BoolValue(a.MessageLabels != nil))...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("message_labels"), final)...)
		return
	}
	resp.Diagnostics.AddError("Missing Route in Message profile analysis", "Run a new plan before changing this Route.")
}

func confirmRoute(ctx context.Context, c *client.Client, o Object, prior, plan routeSettings, req resource.UpdateRequest,
	resp *resource.UpdateResponse) (*gen.Route, string, bool) {
	cfg := configuredAssignment(ctx, req.Config, &resp.Diagnostics)
	op := routeOperation(prior, plan.OwningTeamID, assignmentInput(cfg, &resp.Diagnostics), &resp.Diagnostics)
	if resp.Diagnostics.HasError() || op.Action == "" {
		return nil, "", false
	}
	applyProfileChange(ctx, c, o, prior.ETag.ValueString(), op, req.Private, &req.Plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return nil, "", true
	}
	route, tag, err := getRoute(ctx, c, prior.ID.ValueString())
	if err != nil {
		resp.Diagnostics.Append(o.ErrorDiagnostics(ctx, "read", err)...)
	}
	return route, tag, true
}

// Create has no planned private data. Direct adoption can safely use the
// ordinary endpoint only if there is no dependent change or loss to confirm.
func (r *defaultRouteResource) adoptionETag(ctx context.Context, cfg tfsdk.Config, diags *diag.Diagnostics) string {
	var config routeSettings
	diags.Append(cfg.Get(ctx, &config)...)
	if diags.HasError() || config.MessageProfile.IsNull() && config.OwningTeamID.IsNull() {
		return ""
	}
	s := r.singleton()
	read, tag, err := s.Get(ctx)
	if err != nil {
		diags.Append(s.Object.ErrorDiagnostics(ctx, "read", err)...)
		return ""
	}
	if !config.MessageProfile.IsNull() && !profilesReady(ctx, r.client, diags) {
		return ""
	}
	prior := routeSettingsOf(ctx, read, tag, routeSettings{}, diags)
	owner := config.OwningTeamID
	if owner.IsNull() {
		owner = prior.OwningTeamID
	}
	op := routeOperation(prior, owner, assignmentInput(config.MessageProfile, diags), diags)
	if diags.HasError() || op.Action == "" {
		return tag
	}
	if !profilesReady(ctx, r.client, diags) {
		return ""
	}
	impact := analyzeProfileChange(ctx, r.client, s.Object, tag, op, diags)
	if impact == nil {
		importBeforeChange(s.Object, "muster_default_route", diags)
		return ""
	}
	for _, e := range impact.Routes {
		b := e.Before
		if e.Effect == gen.ImpactedRouteEffectReplace && (op.Action == gen.ChangeRouteOwner || b.RouteOverride != nil || b.RouteChannels != nil ||
			b.MessageLabels != nil || b.MessageLayout != nil || b.Legacy != nil || b.LegacyPositions != nil) {
			importBeforeChange(s.Object, "muster_default_route", diags)
		}
	}
	return tag
}
