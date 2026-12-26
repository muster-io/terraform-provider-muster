// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"maps"
	"slices"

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
			"route_override": schema.SingleNestedAttribute{Optional: true, Computed: true, Attributes: overrideAttributes(true),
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
	root := path.Root("message_profile")
	if p.RouteOverride != nil {
		checkRouteLayer(*p.RouteOverride, root.AtName("route_override"), false, diags)
	}
	if p.RouteChannels != nil {
		for name, layer := range *p.RouteChannels {
			checkRouteLayer(layer, root.AtName("route_channels").AtMapKey(name), true, diags)
		}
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

// An edit can target an inherited Alerts block, where labels can also
// be a mode name. Null is never a list or a mode.
func checkRouteLabelList(settings map[string]any, at path.Path, allowMode bool, diags *diag.Diagnostics) {
	raw, set := settings["labels"]
	if !set {
		return
	}
	if _, mode := raw.(string); mode && allowMode {
		return
	}
	list, ok := raw.([]any)
	if !ok || slices.ContainsFunc(list, func(item any) bool { _, text := item.(string); return !text }) {
		diags.AddAttributeError(at, "Invalid Route label list", "Use a JSON array of strings for labels. Use [] for an empty list or omit the key to remove the setting.")
	}
}

func checkRouteLayer(layer gen.ProfileOverride, at path.Path, channel bool, diags *diag.Diagnostics) {
	if layer.Blocks != nil {
		for i, block := range *layer.Blocks {
			if block.Kind == "labels" {
				checkRouteLabelList(block.Settings, at.AtName("blocks").AtListIndex(i).AtName("settings"), false, diags)
			}
		}
	}
	if layer.Changes != nil {
		for i, edit := range *layer.Changes {
			if edit.Settings != nil {
				checkRouteLabelList(*edit.Settings, at.AtName("changes").AtListIndex(i).AtName("settings"), true, diags)
			}
			if edit.Before == nil && edit.After == nil && (edit.Settings == nil || len(*edit.Settings) == 0) {
				diags.AddAttributeError(at.AtName("changes").AtListIndex(i), "Empty Message block change",
					"Remove the entry to reset the block, or keep at least one setting or position.")
			}
		}
	}
	if channel && (layer.Blocks == nil || len(*layer.Blocks) == 0) && (layer.Thread == nil || len(*layer.Thread) == 0) &&
		(layer.Order == nil || len(*layer.Order) == 0) && (layer.Changes == nil || len(*layer.Changes) == 0) {
		diags.AddAttributeError(at, "Empty Route channel", "Remove this channel from route_channels to reset it. Use route_channels = {} to clear all channels.")
	}
}

// Legacy label ownership exposes one setting twice. Keep that projection
// in message_labels and leave all other block settings and moves intact.
// Alerts also accepts a labels list. Only a Labels occurrence in the
// effective layer can carry this projection.
func labelBlockIDs(doc gen.MessageProfileDocument, p gen.RouteMessageProfile, channel string) []string {
	var ids []string
	collect := func(blocks []gen.MessageBlock) {
		for _, b := range blocks {
			if b.Kind == "labels" {
				ids = append(ids, b.Id)
			}
		}
	}
	collect(doc.Blocks)
	if p.RouteOverride != nil && p.RouteOverride.Blocks != nil {
		collect(*p.RouteOverride.Blocks)
	}
	if channel != "" {
		for _, channels := range []*gen.ProfileChannels{doc.ProfileChannels, p.RouteChannels} {
			if channels != nil {
				if blocks := (*channels)[channel].Blocks; blocks != nil {
					collect(*blocks)
				}
			}
		}
	}
	return ids
}

// Only a saved change missing from the previous declarations can be a
// legacy pin. Without state, equal lists on repeated Labels cannot prove
// ownership, even if only one matching change remains after an import.
func labelPin(layer *gen.ProfileOverride, ids []string, labels []string, prior *gen.RouteMessageProfile, channel string) (string, bool) {
	if layer == nil || layer.Changes == nil {
		return "", false
	}
	declared := routeLayer(prior, channel)
	var id string
	for _, edit := range *layer.Changes {
		if !slices.Contains(ids, edit.Id) || !projectsLabels(edit, labels) || declaresLabels(declared, edit.Id) {
			continue
		}
		if prior == nil && len(ids) > 1 || id != "" && id != edit.Id {
			return "", true
		}
		id = edit.Id
	}
	return id, false
}

// An inheriting Route has no explicit profile ID. Read its current default
// and document on each refresh, including after a parent's document edit.
func routeDocument(ctx context.Context, c *client.Client, p gen.RouteMessageProfile, diags *diag.Diagnostics) gen.MessageProfileDocument {
	id := nullableStringOf(p.ProfileId).ValueString()
	if id == "" {
		catalogue := profileCatalogue(ctx, c, diags)
		if catalogue == nil {
			return gen.MessageProfileDocument{}
		}
		id = catalogue.DefaultMessageProfileId
	}
	reply, err := c.GetMessageProfileWithResponse(ctx, id)
	var profile *gen.MessageProfile
	if err == nil {
		profile, _, err = answerOf(reply.HTTPResponse, reply.Body, reply.JSON200, messageProfileETag)
	}
	if err != nil {
		diags.Append(Object{Kind: "Message profile", Name: id}.ErrorDiagnostics(ctx, "read", err)...)
		return gen.MessageProfileDocument{}
	}
	return profile.Document
}

func projectsLabels(edit gen.MessageBlockChange, labels []string) bool {
	if edit.Settings == nil {
		return false
	}
	return equalLabelList((*edit.Settings)["labels"], labels)
}

func equalLabelList(value any, labels []string) bool {
	values, ok := value.([]any)
	if !ok || len(values) != len(labels) {
		return false
	}
	for i, label := range labels {
		if values[i] != label {
			return false
		}
	}
	return true
}

func separateLabels(layer *gen.ProfileOverride, id string, labels []string) {
	if id == "" || layer.Changes == nil {
		return
	}
	var edits []gen.MessageBlockChange
	for _, edit := range *layer.Changes {
		if edit.Id == id && projectsLabels(edit, labels) {
			settings := maps.Clone(*edit.Settings)
			delete(settings, "labels")
			if len(settings) == 0 && edit.Before == nil && edit.After == nil {
				continue
			}
			edit.Settings = nil
			if len(settings) != 0 {
				edit.Settings = &settings
			}
		}
		edits = append(edits, edit)
	}
	layer.Changes = nil
	if len(edits) > 0 {
		layer.Changes = &edits
	}
}

func changedLabelSelection(layer *gen.ProfileOverride, id string) (any, bool) {
	if layer != nil && layer.Changes != nil {
		for _, edit := range *layer.Changes {
			if edit.Id == id && edit.Settings != nil {
				if list, set := (*edit.Settings)["labels"]; set {
					return list, true
				}
			}
		}
	}
	return nil, false
}

func declaresLabels(layer *gen.ProfileOverride, id string) bool {
	_, set := changedLabelSelection(layer, id)
	return set
}

func routeLayer(p *gen.RouteMessageProfile, name string) *gen.ProfileOverride {
	if p == nil {
		return nil
	}
	if name == "" {
		return p.RouteOverride
	}
	if p.RouteChannels == nil {
		return nil
	}
	layer := (*p.RouteChannels)[name]
	return &layer
}

func routeAssignmentState(ctx context.Context, c *client.Client, route *gen.Route, prior types.Object, diags *diag.Diagnostics) types.Object {
	if !route.OwnMessageLabels || route.MessageProfile == nil {
		return assignmentState(ctx, route.MessageProfile, prior, diags)
	}
	doc := routeDocument(ctx, c, *route.MessageProfile, diags)
	return projectedAssignment(ctx, doc, route, prior, nil, diags)
}

func declaredLayers(ctx context.Context, prior types.Object, diags *diag.Diagnostics) gen.RouteMessageProfile {
	var requested gen.RouteMessageProfile
	if known(prior) {
		for name, value := range prior.Attributes() {
			if !fullyKnown(ctx, value) || value.IsNull() {
				continue
			}
			switch name {
			case "route_override":
				decodeProfile(value, &requested.RouteOverride, diags)
			case "route_channels":
				decodeProfile(value, &requested.RouteChannels, diags)
			}
		}
	}
	return requested
}

// For a replaced layer an empty ID means that no legacy pin was carried
// over. The write response must not reclassify a removed explicit setting.
type retainedLabels map[string]string

// A committed Route must remain in state even if a subsequent lookup of
// its profile fails. Start with the actual assignment and the declared
// layers. A refresh can then separate server-added pins from explicit edits.
func storeRouteState(ctx context.Context, c *client.Client, route *gen.Route, model any, prior types.Object, committed bool, retained retainedLabels, state *tfsdk.State, diags *diag.Diagnostics) {
	if diags.HasError() {
		return
	}
	if committed || !route.OwnMessageLabels || route.MessageProfile == nil {
		diags.Append(state.Set(ctx, model)...)
	}
	if diags.HasError() || !route.OwnMessageLabels || route.MessageProfile == nil {
		return
	}
	var read diag.Diagnostics
	doc := routeDocument(ctx, c, *route.MessageProfile, &read)
	if read.HasError() {
		if !committed {
			diags.Append(read...)
			return
		}
		for _, d := range read {
			diags.AddWarning("Route saved, Message profile refresh incomplete", d.Summary()+". "+d.Detail()+" Run a new plan with refresh to read the saved label settings.")
		}
		return
	}
	projected := projectedAssignment(ctx, doc, route, prior, retained, diags)
	if diags.HasError() {
		return
	}
	if !committed {
		diags.Append(state.Set(ctx, model)...)
	}
	diags.Append(state.SetAttribute(ctx, path.Root("message_profile"), projected)...)
}

func projectedAssignment(ctx context.Context, doc gen.MessageProfileDocument, route *gen.Route, prior types.Object, retained retainedLabels, diags *diag.Diagnostics) types.Object {
	var declared *gen.RouteMessageProfile
	if known(prior) {
		declared = new(declaredLayers(ctx, prior, diags))
	}
	p := *route.MessageProfile
	separate := func(layer *gen.ProfileOverride, channel string) {
		ids := labelBlockIDs(doc, p, channel)
		id, replaced := retained[channel]
		if !replaced {
			id, _ = labelPin(layer, ids, route.MessageLabels, declared, channel)
		}
		if slices.Contains(ids, id) && !declaresLabels(routeLayer(declared, channel), id) {
			separateLabels(layer, id, route.MessageLabels)
		}
	}
	if p.RouteOverride != nil {
		layer := *p.RouteOverride
		separate(&layer, "")
		p.RouteOverride = &layer
	}
	if p.RouteChannels != nil {
		channels := gen.ProfileChannels{}
		for name, layer := range *p.RouteChannels {
			separate(&layer, name)
			if layer != (gen.ProfileOverride{}) {
				channels[name] = layer
			}
		}
		p.RouteChannels = &channels
	}
	return assignmentState(ctx, &p, prior, diags)
}

// A Route-local change overrides settings on a Route-local block too.
func localLabelSelection(layer *gen.ProfileOverride, id string) (any, bool) {
	if list, set := changedLabelSelection(layer, id); set {
		return list, true
	}
	if layer.Blocks != nil {
		for _, block := range *layer.Blocks {
			if block.Id == id {
				list, set := block.Settings["labels"]
				return list, set
			}
		}
	}
	return nil, false
}

func checkLabelSelection(layer *gen.ProfileOverride, channel, id string, labels []string, diags *diag.Diagnostics) bool {
	list, set := localLabelSelection(layer, id)
	if !set {
		return false
	}
	if !equalLabelList(list, labels) {
		root := path.Root("message_profile")
		at := root.AtName("route_override")
		if channel != "" {
			at = root.AtName("route_channels").AtMapKey(channel)
		}
		diags.AddAttributeError(at, "Conflicting Route label selections",
			"Labels block "+id+" conflicts with message_labels. Use the same list in both settings or remove the block's labels setting.")
	}
	return true
}

func bindLabels(dst *gen.ProfileOverride, id string, labels []string) {
	var edits []gen.MessageBlockChange
	if dst.Changes != nil {
		edits = *dst.Changes
	}
	i := slices.IndexFunc(edits, func(e gen.MessageBlockChange) bool { return e.Id == id })
	if i < 0 {
		i = len(edits)
		edits = append(edits, gen.MessageBlockChange{Id: id})
	}
	if edits[i].Settings == nil {
		edits[i].Settings = &map[string]any{}
	}
	values := make([]any, len(labels))
	for i, label := range labels {
		values[i] = label
	}
	(*edits[i].Settings)["labels"] = values
	dst.Changes = &edits
}

func writeAssignment(ctx context.Context, c *client.Client, cfg tfsdk.Config, id string, prior types.Object, in *gen.RouteInput, diags *diag.Diagnostics) (retained retainedLabels) {
	v := configuredAssignment(ctx, cfg, diags)
	if v.IsNull() || !profilesReady(ctx, c, diags) {
		return
	}
	p := assignmentInput(v, diags)
	in.MessageProfile = p
	if diags.HasError() || id == "" || in.OwnMessageLabels == nil ||
		p.RouteOverride == nil && p.RouteChannels == nil {
		return
	}
	current, _, err := getRoute(ctx, c, id)
	if err != nil {
		diags.Append(routeObject(types.StringValue(id)).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	if !current.OwnMessageLabels && !*in.OwnMessageLabels {
		return
	}
	if current.MessageProfile == nil {
		diags.AddError("Cannot read the Route's Message profile", "Check profile read access and run a new plan with refresh.")
		return
	}
	before := *current.MessageProfile
	doc := routeDocument(ctx, c, before, diags)
	if diags.HasError() {
		return
	}
	labels := current.MessageLabels
	if in.MessageLabels != nil {
		labels = *in.MessageLabels
	}
	if current.OwnMessageLabels != *in.OwnMessageLabels {
		checkLabelOwnership(doc, before, p, *in.OwnMessageLabels, labels, diags)
		return
	}
	var declared *gen.RouteMessageProfile
	if known(prior) {
		declared = new(declaredLayers(ctx, prior, diags))
	}
	return retainLegacyProjection(doc, current, declared, p, labels, diags)
}

func replacedLayers(after gen.RouteMessageProfile, p *gen.RouteMessageProfile) gen.RouteMessageProfile {
	if p.RouteOverride != nil {
		after.RouteOverride = p.RouteOverride
	}
	if p.RouteChannels != nil {
		after.RouteChannels = p.RouteChannels
	}
	return after
}

// Changing legacy ownership edits even unchanged Labels selections on
// the server. A reset deletes the change, while enabling sets the list.
// Check only configured layers and only Labels IDs, never Alerts.
func checkLabelOwnership(doc gen.MessageProfileDocument, before gen.RouteMessageProfile, p *gen.RouteMessageProfile, own bool, labels []string, diags *diag.Diagnostics) {
	after := replacedLayers(before, p)
	check := func(layer *gen.ProfileOverride, channel string) {
		if layer == nil {
			return
		}
		for _, id := range labelBlockIDs(doc, after, channel) {
			if own {
				checkLabelSelection(layer, channel, id, labels, diags)
			} else if declaresLabels(layer, id) {
				diags.AddAttributeError(path.Root("message_profile"), "Conflicting Route label selections",
					"Clearing own_message_labels removes the labels setting on Labels block "+id+". Remove it from the layer for this apply, then set it in a separate plan.")
			}
		}
	}
	check(p.RouteOverride, "")
	if p.RouteChannels != nil {
		for name, layer := range *p.RouteChannels {
			check(&layer, name)
		}
	}
}

func retainLegacyProjection(doc gen.MessageProfileDocument, current *gen.Route, prior, p *gen.RouteMessageProfile, labels []string, diags *diag.Diagnostics) retainedLabels {
	changed := !slices.Equal(labels, current.MessageLabels)
	retained := retainedLabels{}
	before := *current.MessageProfile
	after := replacedLayers(before, p)
	common := labelBlockIDs(doc, after, "")
	retain := func(dst, source *gen.ProfileOverride, channel string) {
		if dst == nil {
			return
		}
		retained[channel] = ""
		ids := common
		if channel != "" {
			ids = labelBlockIDs(doc, after, channel)
		}
		// A single common Labels block determines message_labels. Replacing
		// its layer must carry the desired list even on a change: removing
		// the old value and supplying a different list are conflicting edits.
		// Without a common block, a changed list binds to the channel's own
		// occurrence. An inherited common block needs no extra channel pin.
		if len(ids) == 1 && (channel == "" || changed) {
			id := ids[0]
			explicit := checkLabelSelection(dst, channel, id, labels, diags)
			if !explicit && (channel == "" || len(common) == 0) {
				bindLabels(dst, id, labels)
				retained[channel] = id
			}
			return
		}
		if changed || len(ids) == 0 {
			return
		}
		// Other layers preserve only a proven old pin that still has its
		// block. An explicit channel selection can be reset independently.
		id, ambiguous := labelPin(source, labelBlockIDs(doc, before, channel), current.MessageLabels, prior, channel)
		if ambiguous {
			diags.AddAttributeError(path.Root("message_profile"), "Ambiguous legacy label selection",
				"Cannot determine which Labels block owns the saved list. Import or refresh the Route and review its selections by block ID before replacing this layer.")
			return
		}
		if id != "" && slices.Contains(ids, id) && !declaresLabels(dst, id) {
			bindLabels(dst, id, labels)
			retained[channel] = id
		}
	}
	retain(p.RouteOverride, before.RouteOverride, "")
	if p.RouteChannels != nil {
		for name, layer := range *p.RouteChannels {
			retain(&layer, routeLayer(&before, name), name)
			(*p.RouteChannels)[name] = layer
		}
		if before.RouteChannels != nil {
			for name, source := range *before.RouteChannels {
				if _, kept := (*p.RouteChannels)[name]; kept {
					continue
				}
				var layer gen.ProfileOverride
				retain(&layer, &source, name)
				if layer.Changes != nil {
					(*p.RouteChannels)[name] = layer
				}
			}
		}
	}
	if changed {
		return nil
	}
	return retained
}

// Even a compatible owner change depends on the effective profile and
// Organization revision. Only a server without profiles can use a plain PUT.
func routeOperation(ctx context.Context, c *client.Client, prior routeSettings, owner types.String, choice *gen.RouteMessageProfile, diags *diag.Diagnostics) gen.ProfileChange {
	var op gen.ProfileChange
	validateOwnerID(owner, diags)
	if diags.HasError() {
		return op
	}
	ownerChanged := !owner.Equal(prior.OwningTeamID)
	if !known(prior.MessageProfile) {
		if choice != nil || ownerChanged && (prior.MessageProfile.IsUnknown() || profileActivation(ctx, c, true, diags)) {
			diags.AddError("Cannot read the Route's Message profile", "Check profile read access and run a new plan with refresh.")
		}
		return op
	}
	id, _ := prior.MessageProfile.Attributes()["profile_id"].(types.String)
	assign := choice != nil && choice.ProfileId.IsSpecified() && !nullableStringOf(choice.ProfileId).Equal(id)
	if ownerChanged {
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
		if fullyKnown(ctx, cfg) {
			assignmentInput(cfg, &resp.Diagnostics)
		}
		return
	}
	choice := assignmentInput(cfg, &resp.Diagnostics)
	op := routeOperation(ctx, c, prior, plan.OwningTeamID, choice, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if op.Action == "" {
		ownershipChanged := !plan.OwnMessageLabels.Equal(prior.OwnMessageLabels)
		if ownershipChanged && known(plan.OwnMessageLabels) && choice != nil && (choice.RouteOverride != nil || choice.RouteChannels != nil) {
			before := assignmentInput(prior.MessageProfile, &resp.Diagnostics)
			if before == nil || resp.Diagnostics.HasError() {
				return
			}
			doc := routeDocument(ctx, c, *before, &resp.Diagnostics)
			labels, _ := asList[string](ctx, plan.MessageLabels, &resp.Diagnostics)
			if !resp.Diagnostics.HasError() && (!plan.OwnMessageLabels.ValueBool() || known(plan.MessageLabels)) {
				checkLabelOwnership(doc, *before, choice, plan.OwnMessageLabels.ValueBool(), labels, &resp.Diagnostics)
			}
		}
		projectLabels := ownershipChanged ||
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
		planRouteImpact(ctx, c, prior, *impact, cfg, req, resp)
	}
	planETag(ctx, req, resp)
}

func planRouteImpact(ctx context.Context, c *client.Client, prior routeSettings, impact gen.ProfileImpact, cfg types.Object,
	req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	for _, route := range impact.Routes {
		if route.Id != prior.ID.ValueString() || route.After == nil {
			continue
		}
		// An owner-only effect preserves presentation. The impact reports
		// stored legacy labels, while a Route read projects the Labels block.
		after, owned, final := prior.MessageProfile, prior.OwnMessageLabels, prior.MessageLabels
		if route.Effect != gen.ImpactedRouteEffectOwner {
			a := route.After
			view := gen.Route{MessageProfile: &gen.RouteMessageProfile{ProfileId: a.ProfileId, RouteOverride: a.RouteOverride,
				RouteChannels: a.RouteChannels}}
			owned, final = types.BoolValue(a.MessageLabels != nil), types.ListNull(types.StringType)
			if a.MessageLabels != nil {
				view.OwnMessageLabels, view.MessageLabels = true, *a.MessageLabels
				final = listOf(ctx, nil, *a.MessageLabels, &resp.Diagnostics)
			}
			after = routeAssignmentState(ctx, c, &view, cfg, &resp.Diagnostics)
		}
		if resp.Diagnostics.HasError() {
			return
		}
		for name, v := range cfg.Attributes() {
			if !v.IsNull() && !v.Equal(after.Attributes()[name]) {
				resp.Diagnostics.AddAttributeError(path.Root("message_profile").AtName(name), "Plan one Message profile operation at a time",
					"Apply local differences separately after the new assignment.")
			}
		}
		var own types.Bool
		var labels types.List
		if route.Effect == gen.ImpactedRouteEffectOwner {
			resp.Diagnostics.Append(resp.Plan.GetAttribute(ctx, path.Root("own_message_labels"), &own)...)
		} else {
			resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("own_message_labels"), &own)...)
		}
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("message_labels"), &labels)...)
		if !own.IsNull() && !own.Equal(owned) || !labels.IsNull() && !labels.Equal(final) {
			resp.Diagnostics.AddError("Plan one Message profile operation at a time", "Apply the Route's label settings separately after the new assignment.")
			return
		}
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("message_profile"), after)...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("own_message_labels"), owned)...)
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("message_labels"), final)...)
		return
	}
	resp.Diagnostics.AddError("Missing Route in Message profile analysis", "Run a new plan before changing this Route.")
}

func confirmRoute(ctx context.Context, c *client.Client, o Object, prior, plan routeSettings, req resource.UpdateRequest,
	resp *resource.UpdateResponse) (*gen.Route, string, bool) {
	cfg := configuredAssignment(ctx, req.Config, &resp.Diagnostics)
	op := routeOperation(ctx, c, prior, plan.OwningTeamID, assignmentInput(cfg, &resp.Diagnostics), &resp.Diagnostics)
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

func (r *defaultRouteResource) planAdoption(ctx context.Context, cfg tfsdk.Config, resp *resource.ModifyPlanResponse) {
	diags := &resp.Diagnostics
	var config routeSettings
	diags.Append(cfg.Get(ctx, &config)...)
	if diags.HasError() || config.MessageProfile.IsNull() && config.OwningTeamID.IsNull() {
		return
	}
	if !config.MessageProfile.IsNull() && !profilesReady(ctx, r.client, diags) {
		return
	}
	s := r.singleton()
	read, tag, err := s.Get(ctx)
	if err != nil {
		diags.Append(s.Object.ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	prior := routeSettingsOf(ctx, read, tag, routeSettings{}, diags)
	diags.Append(resp.Plan.SetAttribute(ctx, path.Root("id"), prior.ID)...)
	owner := config.OwningTeamID
	if owner.IsNull() {
		owner = prior.OwningTeamID
	}
	op := routeOperation(ctx, r.client, prior, owner, assignmentInput(config.MessageProfile, diags), diags)
	if op.Action != "" {
		importBeforeChange(s.Object, "muster_default_route", diags)
		return
	}
	planAdoption(ctx, tag, resp)
}
