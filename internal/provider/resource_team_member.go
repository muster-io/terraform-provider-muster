// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure   = (*teamMemberResource)(nil)
	_ resource.ResourceWithImportState = (*teamMemberResource)(nil)
)

// teamMemberResource is muster_team_member: one person added to a Team by hand (C-33.FR-15). Membership is never
// authoritative: the resource stands for the source by_hand of one User only.
type teamMemberResource struct {
	configuredClient
}

func newTeamMemberResource() resource.Resource {
	return &teamMemberResource{}
}

type teamMemberModel struct {
	TeamID types.String `tfsdk:"team_id"`
	UserID types.String `tfsdk:"user_id"`
}

var teamMemberSchema = schema.Schema{
	MarkdownDescription: "One person added to a Team by hand (`addTeamUser`, `listTeamUsers`, `removeTeamUser`). " +
		"Membership is not authoritative: the people that the Team's identity provider entries bring in and those " +
		"added by hand in the web UI are never touched. Creating it adds the User by hand, and takes over a User " +
		"already added by hand as it is; it exists while the User is in the Team by hand, so that an addition " +
		"removed in Muster is made again by the next apply. Destroying it takes away only the addition by hand: a " +
		"person who is also in the Team through the identity provider stays in it. Imported by " +
		"`<team id>/<user id>`.",
	Attributes: map[string]schema.Attribute{
		"team_id": schema.StringAttribute{Required: true, MarkdownDescription: "The `public_id` of the Team. A " +
			"change replaces the resource.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
		"user_id": schema.StringAttribute{Required: true, MarkdownDescription: "The `public_id` of the User, such " +
			"as `data.muster_user.alice.id`. A change replaces the resource.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
	},
}

func (r *teamMemberResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_team_member"
}

func (r *teamMemberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = teamMemberSchema
}

func teamMemberObject(m teamMemberModel) Object {
	return Object{Kind: "Team member", Name: m.UserID.ValueString() + " of " + m.TeamID.ValueString(),
		Schema: &teamMemberSchema}
}

// Create adds the User by hand; Muster answers 200 for a User already added by hand and changes nothing.
func (r *teamMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan teamMemberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	answer, err := r.client.AddTeamUserWithResponse(ctx, plan.TeamID.ValueString(),
		gen.TeamUserAdd{UserId: plan.UserID.ValueString()})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil {
		resp.Diagnostics.Append(teamMemberObject(plan).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Read keeps the resource while the User is in the Team by hand.
func (r *teamMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state teamMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	byHand, err := r.byHand(ctx, state.TeamID.ValueString(), state.UserID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		resp.Diagnostics.Append(teamMemberObject(state).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	if !byHand {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update has nothing to write: a change of either attribute replaces the resource.
func (r *teamMemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan teamMemberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Delete takes away the source by_hand; Muster answers 404 when the User has none, which is the end wanted.
func (r *teamMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state teamMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	answer, err := r.client.RemoveTeamUserWithResponse(ctx, state.TeamID.ValueString(), state.UserID.ValueString())
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(teamMemberObject(state).ErrorDiagnostics(ctx, "delete", err)...)
	}
}

// ImportState imports the resource by <team id>/<user id>; the Read that follows finds whether the User is in the
// Team by hand.
func (r *teamMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	parts, err := ParseCompositeID(req.ID, "team id", "user id")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import id", err.Error())
		return
	}
	resp.Diagnostics.Append(setAll(ctx, resp, map[string]string{"team_id": parts[0], "user_id": parts[1]})...)
}

func setAll(ctx context.Context, resp *resource.ImportStateResponse, values map[string]string) diag.Diagnostics {
	var diags diag.Diagnostics
	for name, value := range values {
		diags.Append(resp.State.SetAttribute(ctx, path.Root(name), types.StringValue(value))...)
	}
	return diags
}

// byHand reports whether the User userID is in the Team teamID by hand.
func (r *teamMemberResource) byHand(ctx context.Context, teamID, userID string) (bool, error) {
	answer, err := r.client.ListTeamUsersWithResponse(ctx, teamID)
	var list *gen.TeamUserList
	if err == nil {
		list, _, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200,
			func(*gen.TeamUserList) *string { return nil })
	}
	if err != nil {
		return false, err
	}
	for _, u := range list.Items {
		if u.User.Id == userID {
			return slices.Contains(u.Sources, gen.ByHand), nil
		}
	}
	return false, nil
}
