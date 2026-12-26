// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure      = (*routeResource)(nil)
	_ resource.ResourceWithImportState    = (*routeResource)(nil)
	_ resource.ResourceWithValidateConfig = (*routeResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*routeResource)(nil)
)

// routeResource is muster_route: a Route with its Matchers, Destinations, chains, message templates and policy. Its
// create and delete change the Route list, whose order muster_route_order writes, so they hold the lock of the list.
type routeResource struct {
	configuredClient
}

func newRouteResource() resource.Resource {
	return &routeResource{}
}

type routeModel struct {
	routeSettings
	Name     types.String `tfsdk:"name"`
	Matchers types.List   `tfsdk:"matchers"`
	Profile  types.String `tfsdk:"profile"`
}

// routeHasOpenAlertGroups is the type of the problem that refuses to delete a Route with open Alert Groups.
const routeHasOpenAlertGroups = "route-has-open-alert-groups"

var routeSchema = func() schema.Schema {
	attributes := routeAttributes(false)
	attributes["name"] = schema.StringAttribute{Required: true, MarkdownDescription: "The Route's name, unique in " +
		"the Organization."}
	attributes["matchers"] = schema.ListNestedAttribute{
		Required: true,
		MarkdownDescription: "The Matchers on the labels of an Alert, in Alertmanager's syntax, all of which match " +
			"for the Route to take it. `[]` takes every Alert that no Route before it took.",
		NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"label": schema.StringAttribute{Required: true, MarkdownDescription: "The label's name."},
			"op": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`=`, `!=`, `=~` or `!~`."},
				gen.MatcherOpValues()),
			"value": schema.StringAttribute{Required: true, MarkdownDescription: "A value, or an RE2 expression " +
				"for `=~` and `!~`."},
		}},
	}
	attributes["profile"] = OneOf(schema.StringAttribute{Optional: true, Computed: true,
		Default: stringdefault.StaticString(profileInformational),
		MarkdownDescription: "The Route profile whose values the Group key and the policy fields that the " +
			"configuration leaves out take, as Muster's `listRouteProfiles` gives them on every plan: " +
			"`informational`, without an Ack timeout or Reminders and with long Snooze durations, or `paging`. It " +
			"exists only in the provider, since Muster stores the values, not the profile: a change of it changes " +
			"only the values that the configuration leaves out, and an import takes the profile whose values the " +
			"Route shares most, `informational` on a tie. Defaults to `informational`."}, gen.RouteProfileIdValues())
	return schema.Schema{
		MarkdownDescription: "A Route (the Route operations) with its Matchers, its Destinations and Escalation " +
			"chains with their Severity conditions, its message templates and its policy. A new Route goes last " +
			"before the Default route; `muster_route_order` orders the Routes, and since a create or a delete of a " +
			"Route changes the Route list, both hold the provider's lock of the list. An optional attribute other than `message_profile` that the " +
			"configuration leaves out takes the default it states, and the Group key and the policy fields the " +
			"values of the `profile`, so that a change made elsewhere is undone by the next apply. The position, " +
			"the Destinations and chains as read, the Storm, the counts and the template error are not attributes, " +
			"and neither are the deprecated `urgent` and `destination_ids`, which `minimum_severity` and " +
			"`destination_entries` replace. Muster refuses to delete a Route that has open Alert Groups " +
			"(`route-has-open-alert-groups`, with their count), and the provider never moves them: move them to the " +
			"Default route with Muster's `moveOpenAlertGroups` (`POST /api/v1/routes/{route_id}/move-open-alert-" +
			"groups`, or the web UI), or resolve them, then destroy again. Imported by its `public_id`.",
		Attributes: attributes,
	}
}()

func (r *routeResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_route"
}

func (r *routeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = routeSchema
}

func routeObject(name types.String) Object {
	return Object{Kind: "Route", Name: name.ValueString(), Schema: &routeSchema}
}

// ValidateConfig checks that message_labels is set exactly with own_message_labels.
func (r *routeResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse) {
	validateMessageLabels(ctx, req, resp, true)
}

// ModifyPlan plans the Group key and the policy fields that the configuration leaves out as the values of the
// profile, read from Muster, so that a change of them made elsewhere shows and is undone; a plan that changes nothing
// keeps the etag of the state.
func (r *routeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || r.client == nil {
		return
	}
	var config, plan routeModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
	var prior routeModel
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if !known(plan.Profile) {
		if !req.State.Raw.IsNull() {
			choice := assignmentInput(config.MessageProfile, &resp.Diagnostics)
			op := routeOperation(ctx, r.client, prior.routeSettings, plan.OwningTeamID, choice, &resp.Diagnostics)
			if op.Action != "" {
				resp.Diagnostics.AddAttributeError(path.Root("profile"), "Unknown Route profile",
					"Resolve the Route profile before reviewing the Message profile change. Then save a new plan.")
			}
		}
		return
	}
	r.withProfile(ctx, config, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, plan)...)
	planAssignment(ctx, r.client, routeObject(plan.Name), prior.routeSettings, plan.routeSettings, req, resp)
}

// withProfile sets the Group key and the policy of plan from config over the values of plan's profile.
func (r *routeResource) withProfile(ctx context.Context, config routeModel, plan *routeModel,
	diags *diag.Diagnostics) {
	profile, err := routeProfile(ctx, r.client, plan.Profile.ValueString())
	if err != nil {
		diags.Append(routeObject(plan.Name).ErrorDiagnostics(ctx, "read the profiles of", err)...)
		return
	}
	plan.routeSettings = plan.withProfile(ctx, config.routeSettings, profile, diags)
}

// planETag keeps the etag of the state in a plan that is the state, and plans it unknown in one that changes
// anything, such as a policy field that the profile puts back.
func planETag(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || resp.Diagnostics.HasError() {
		return
	}
	var etag types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("etag"), &etag)...)
	unchanged := resp.Plan
	resp.Diagnostics.Append(unchanged.SetAttribute(ctx, path.Root("etag"), etag)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if unchanged.Raw.Equal(req.State.Raw) {
		resp.Plan = unchanged
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("etag"), types.StringUnknown())...)
}

// planned is the plan of a create or an update, with the profile's values that a plan without the client could not
// know.
func (r *routeResource) planned(ctx context.Context, config tfsdk.Config, p tfsdk.Plan,
	diags *diag.Diagnostics) routeModel {
	var plan routeModel
	diags.Append(p.Get(ctx, &plan)...)
	if diags.HasError() || fullyKnown(ctx, plan.GroupKey) && fullyKnown(ctx, plan.Policy) {
		return plan
	}
	var cfg routeModel
	diags.Append(config.Get(ctx, &cfg)...)
	if !diags.HasError() {
		r.withProfile(ctx, cfg, &plan, diags)
	}
	return plan
}

// input is the request body of the planned Route.
func (m routeModel) input(ctx context.Context, diags *diag.Diagnostics) gen.RouteInput {
	in := gen.RouteInput{Name: m.Name.ValueString(), Matchers: matchersInput(ctx, m.Matchers, diags),
		GroupKey: []string{}, Policy: gen.RoutePolicy{SnoozeDurationsSeconds: []int{}}}
	m.applyTo(ctx, &in, diags)
	diags.Append(RequireManagedBy(&in)...)
	return in
}

func (r *routeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	plan := r.planned(ctx, req.Config, req.Plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	writeAssignment(ctx, r.client, req.Config, "", types.Object{}, &body, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	unlock := LockObject(RouteListLockKey)
	defer unlock()
	answer, err := r.client.CreateRouteWithResponse(ctx, body)
	var route *gen.Route
	var etag string
	if err == nil {
		route, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, routeETag)
	}
	if err != nil {
		resp.Diagnostics.Append(routeObject(plan.Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	storeRoute(ctx, r.client, route, etag, plan, true, nil, &resp.State, &resp.Diagnostics)
}

// Read reads the Route; the profile, which Muster does not store, stays as in the state, and an import takes the
// profile whose values the Route shares most.
func (r *routeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior routeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	name := prior.Name
	if !known(name) {
		name = prior.ID
	}
	route, etag, err := getRoute(ctx, r.client, prior.ID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		resp.Diagnostics.Append(routeObject(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	profile := prior.Profile
	if !known(profile) {
		profiles, err := routeProfiles(ctx, r.client)
		if err != nil {
			resp.Diagnostics.Append(routeObject(name).ErrorDiagnostics(ctx, "read the profiles of", err)...)
			return
		}
		profile = types.StringValue(inferProfile(route, profiles))
	}
	prior.Profile = profile
	storeRoute(ctx, r.client, route, etag, prior, false, nil, &resp.State, &resp.Diagnostics)
}

func (r *routeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state routeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	plan := r.planned(ctx, req.Config, req.Plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if route, etag, confirmed := confirmRoute(ctx, r.client, routeObject(state.Name), state.routeSettings, plan.routeSettings, req, resp); confirmed {
		if !resp.Diagnostics.HasError() {
			storeRoute(ctx, r.client, route, etag, plan, true, nil, &resp.State, &resp.Diagnostics)
		}
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	retained := writeAssignment(ctx, r.client, req.Config, state.ID.ValueString(), state.MessageProfile, &body, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	route, etag, err := putRoute(ctx, r.client, state.ID.ValueString(), state.ETag.ValueString(), body)
	if err != nil {
		resp.Diagnostics.Append(routeObject(state.Name).ErrorDiagnostics(ctx, "update", err)...)
		return
	}
	storeRoute(ctx, r.client, route, etag, plan, true, retained, &resp.State, &resp.Diagnostics)
}

// Delete deletes the Route under the lock of the Route list. A Route with open Alert Groups is refused by Muster, and
// the provider reports it with their count and never moves them (C-33.FR-17); the Route stays in the state.
func (r *routeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state routeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	unlock := LockObject(RouteListLockKey)
	defer unlock()
	id, etag := state.ID.ValueString(), state.ETag.ValueString()
	answer, err := r.client.DeleteRouteWithResponse(ctx, id, &gen.DeleteRouteParams{IfMatch: &etag})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err == nil || NotFound(err) {
		return
	}
	if d, ok := openAlertGroupsRefusal(state.Name.ValueString(), id, answer, err); ok {
		resp.Diagnostics.Append(d)
		return
	}
	resp.Diagnostics.Append(routeObject(state.Name).ErrorDiagnostics(ctx, "delete", err)...)
}

// openAlertGroupsRefusal is the error of Muster's 409 route-has-open-alert-groups, with the count of the problem.
func openAlertGroupsRefusal(name, id string, answer *gen.DeleteRouteResponse, err error) (diag.Diagnostic, bool) {
	var apiErr *client.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict ||
		!strings.HasSuffix(apiErr.Problem.Type, "/"+routeHasOpenAlertGroups) || answer == nil {
		return nil, false
	}
	var problem struct {
		OpenAlertGroupCount *int `json:"open_alert_group_count"`
	}
	_ = json.Unmarshal(answer.Body, &problem)
	count := "open Alert Groups"
	if n := problem.OpenAlertGroupCount; n != nil {
		count = fmt.Sprintf("%d open Alert Groups", *n)
		if *n == 1 {
			count = "1 open Alert Group"
		}
	}
	head := apiErr.Problem.Title
	if apiErr.Problem.Detail != "" {
		head += ": " + apiErr.Problem.Detail
	}
	return diag.NewErrorDiagnostic(fmt.Sprintf(`Cannot delete Route "%s"`, name),
		fmt.Sprintf("Muster answered 409. %s (%s)\n\nThe Route has %s, and Muster deletes no Route with open Alert "+
			"Groups; Terraform never moves them. Move them to the Default route with moveOpenAlertGroups (POST "+
			"/api/v1/routes/%s/move-open-alert-groups, or the web UI), or resolve them, then destroy the Route "+
			"again.", head, routeHasOpenAlertGroups, count, id)), true
}

func (r *routeResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}

func storeRoute(ctx context.Context, c *client.Client, route *gen.Route, etag string, prior routeModel, committed bool, retained retainedLabels, state *tfsdk.State,
	diags *diag.Diagnostics) {
	m := routeModel{routeSettings: routeSettingsOf(ctx, route, etag, prior.routeSettings, diags), Name: types.StringValue(route.Name),
		Matchers: matchersState(ctx, route.Matchers, diags), Profile: prior.Profile}
	storeRouteState(ctx, c, route, m, prior.MessageProfile, committed, retained, state, diags)
}
