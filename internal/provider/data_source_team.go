// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ datasource.DataSourceWithConfigure      = (*teamDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*teamDataSource)(nil)
)

// teamDataSource is data.muster_team: one Team that Terraform does not manage, found by its slug or its id.
type teamDataSource struct {
	dataSourceClient
}

func newTeamDataSource() datasource.DataSource {
	return &teamDataSource{}
}

type teamDataModel struct {
	ID          types.String `tfsdk:"id"`
	Slug        types.String `tfsdk:"slug"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
}

// teamPageSize is the page of listTeams that a search by slug reads, the API's largest.
const teamPageSize = 500

func (d *teamDataSource) Metadata(_ context.Context, req datasource.MetadataRequest,
	resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_team"
}

func (d *teamDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Team that is not deleted, found by its `slug` or its `id`, exactly one of them " +
			"(`listTeams`, `getTeam`), such as the Team of a Schedule or an Escalation chain that another " +
			"configuration manages.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The Team's " +
				"`public_id`: set it to find the Team by it, or read it."},
			"slug": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The Team's slug: " +
				"set it to find the Team by it, or read it."},
			"name":        schema.StringAttribute{Computed: true, MarkdownDescription: "The Team's name."},
			"description": schema.StringAttribute{Computed: true, MarkdownDescription: "The Team's description."},
		},
	}
}

func (d *teamDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest,
	resp *datasource.ValidateConfigResponse) {
	var cfg teamDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || cfg.ID.IsUnknown() || cfg.Slug.IsUnknown() {
		return
	}
	if cfg.ID.IsNull() == cfg.Slug.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("slug"), "Set slug or id",
			"data.muster_team finds one Team by its slug or by its id: set exactly one of them.")
	}
}

func (d *teamDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg teamDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || !d.ready(&resp.Diagnostics) {
		return
	}
	var team *gen.Team
	if known(cfg.ID) {
		team = d.byID(ctx, cfg.ID.ValueString(), &resp.Diagnostics)
	} else {
		team = d.bySlug(ctx, cfg.Slug.ValueString(), &resp.Diagnostics)
	}
	if team == nil {
		return
	}
	m := teamDataModel{ID: types.StringValue(team.Id), Slug: types.StringValue(team.Slug),
		Name: types.StringValue(team.Name), Description: types.StringValue(team.Description)}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (d *teamDataSource) byID(ctx context.Context, id string, diags *diag.Diagnostics) *gen.Team {
	team, _, err := getTeam(ctx, d.client, id)
	if NotFound(err) {
		diags.AddAttributeError(path.Root("id"), "No such Team", fmt.Sprintf("No Team has the id %q.", id))
		return nil
	}
	if err != nil {
		diags.Append(Object{Kind: "Team", Name: id}.ErrorDiagnostics(ctx, "read", err)...)
		return nil
	}
	return team
}

// bySlug finds the Team whose slug is slug among the Teams that listTeams matches with q, the name and the slug in
// part; slugs are unique among the Teams that are not deleted.
func (d *teamDataSource) bySlug(ctx context.Context, slug string, diags *diag.Diagnostics) *gen.Team {
	var cursor *string
	for {
		limit := teamPageSize
		answer, err := d.client.ListTeamsWithResponse(ctx, &gen.ListTeamsParams{Q: &slug, Limit: &limit,
			Cursor: cursor})
		var page *gen.TeamList
		if err == nil {
			page, _, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200,
				func(*gen.TeamList) *string { return nil })
		}
		if err != nil {
			diags.Append(Object{Kind: "Team", Name: slug}.ErrorDiagnostics(ctx, "list", err)...)
			return nil
		}
		for i := range page.Items {
			if page.Items[i].Slug == slug {
				return &page.Items[i]
			}
		}
		next := page.NextCursor
		if !next.IsSpecified() || next.IsNull() || next.MustGet() == "" {
			break
		}
		cursor = new(next.MustGet())
	}
	diags.AddAttributeError(path.Root("slug"), "No such Team", fmt.Sprintf("No Team has the slug %q.", slug))
	return nil
}
