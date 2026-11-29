// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"time"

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
	_ resource.ResourceWithConfigure   = (*integrationTokenResource)(nil)
	_ resource.ResourceWithImportState = (*integrationTokenResource)(nil)
)

// integrationTokenResource is muster_integration_token: a token of an Integration, which Alertmanager sends with
// its webhooks. Tokens are never updated: a change replaces the token.
type integrationTokenResource struct {
	configuredClient
}

func newIntegrationTokenResource() resource.Resource {
	return &integrationTokenResource{}
}

type integrationTokenModel struct {
	ID                  types.String `tfsdk:"id"`
	IntegrationID       types.String `tfsdk:"integration_id"`
	Name                types.String `tfsdk:"name"`
	CreatedAt           types.String `tfsdk:"created_at"`
	Value               types.String `tfsdk:"value"`
	AlertmanagerSnippet types.String `tfsdk:"alertmanager_snippet"`
	HeartbeatSnippet    types.String `tfsdk:"heartbeat_snippet"`
}

// shownOnce is a sensitive value that Muster shows only when it creates the token: the state keeps it, and an
// import leaves it null.
func shownOnce(description string) schema.StringAttribute {
	return schema.StringAttribute{Computed: true, Sensitive: true,
		MarkdownDescription: description + " Muster shows it once, when it creates the token: the state keeps it, " +
			"and it is null after an import.",
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
}

var integrationTokenSchema = schema.Schema{
	MarkdownDescription: "An Integration token (`createIntegrationToken`, `listIntegrationTokens`, " +
		"`revokeIntegrationToken`): it allows ingestion and the Heartbeat of its Integration and nothing else. Its " +
		"value and snippets are given once, so that the apply that creates it can write Alertmanager's " +
		"configuration. A change of `integration_id` or `name` replaces it, and destroying it revokes it. Imported " +
		"by `<integration id>/<token id>`, without its value.",
	Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The token's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"integration_id": schema.StringAttribute{Required: true, MarkdownDescription: "The `public_id` of the " +
			"token's Integration.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
		"name": schema.StringAttribute{Optional: true, MarkdownDescription: "A label that tells the tokens of the " +
			"Integration apart during a rotation.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
		"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "When Muster created the " +
			"token, RFC 3339.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"value": shownOnce("The token, starting with `mstr_int_`."),
		"alertmanager_snippet": shownOnce("Alertmanager's receiver and route for the Integration, in YAML, " +
			"with the token."),
		"heartbeat_snippet": shownOnce("The always-firing rule, route and receiver of the Heartbeat, in YAML, " +
			"with the token; null while the Heartbeat is off."),
	},
}

func (r *integrationTokenResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_integration_token"
}

func (r *integrationTokenResource) Schema(_ context.Context, _ resource.SchemaRequest,
	resp *resource.SchemaResponse) {
	resp.Schema = integrationTokenSchema
}

func tokenObject(m integrationTokenModel) Object {
	name := m.Name
	if !known(name) {
		name = m.ID
	}
	return Object{Kind: "Integration token", Name: name.ValueString(), Schema: &integrationTokenSchema}
}

func (r *integrationTokenResource) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var plan integrationTokenModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	answer, err := r.client.CreateIntegrationTokenWithResponse(ctx, plan.IntegrationID.ValueString(),
		gen.IntegrationTokenCreate{Name: pointerOf[string](plan.Name)})
	var created *gen.IntegrationTokenCreated
	if err == nil {
		created, _, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201,
			func(*gen.IntegrationTokenCreated) *string { return nil })
	}
	if err != nil {
		resp.Diagnostics.Append(tokenObject(plan).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	m := tokenStateOf(created.Token, plan)
	m.Value = types.StringValue(created.Value)
	m.AlertmanagerSnippet = types.StringValue(created.AlertmanagerSnippet)
	m.HeartbeatSnippet = nullableStringOf(created.HeartbeatSnippet)
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

// Read finds the token among the Integration's: a token that is revoked, or whose Integration is deleted, is
// removed from the state.
func (r *integrationTokenResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior integrationTokenModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	answer, err := r.client.ListIntegrationTokensWithResponse(ctx, prior.IntegrationID.ValueString())
	var list *gen.IntegrationTokenList
	if err == nil {
		list, _, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200,
			func(*gen.IntegrationTokenList) *string { return nil })
	}
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		resp.Diagnostics.Append(tokenObject(prior).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	for _, token := range list.Items {
		if token.Id == prior.ID.ValueString() {
			resp.Diagnostics.Append(resp.State.Set(ctx, tokenStateOf(token, prior))...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

// Update never changes the token, since every attribute that the configuration sets replaces it: it keeps the state.
func (r *integrationTokenResource) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var plan, state integrationTokenModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.IntegrationID, state.Name = plan.IntegrationID, plan.Name
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *integrationTokenResource) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var state integrationTokenModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	answer, err := r.client.RevokeIntegrationTokenWithResponse(ctx, state.IntegrationID.ValueString(),
		state.ID.ValueString())
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(tokenObject(state).ErrorDiagnostics(ctx, "revoke", err)...)
	}
}

// ImportState imports a token by <integration id>/<token id>; its value and snippets stay null.
func (r *integrationTokenResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	parts, err := ParseCompositeID(req.ID, "integration id", "token id")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import an Integration token by "+
			"<integration id>/<token id>: %s.", err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("integration_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}

// tokenStateOf is the state of a token as Muster lists it, with the values that only its create shows from prior.
func tokenStateOf(token gen.IntegrationToken, prior integrationTokenModel) integrationTokenModel {
	m := prior
	m.ID = types.StringValue(token.Id)
	// Muster stores microseconds, which its list answers, while its create answers the nanoseconds of its clock.
	m.CreatedAt = types.StringValue(token.CreatedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano))
	m.Name = stringOf(token.Name)
	// Muster lists a token named "" without a name.
	if token.Name == nil && known(prior.Name) && prior.Name.ValueString() == "" {
		m.Name = prior.Name
	}
	return m
}
