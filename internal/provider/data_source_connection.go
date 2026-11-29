// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ datasource.DataSourceWithConfigure      = (*connectionDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*connectionDataSource)(nil)
)

// connectionDataSource is data.muster_connection: one Connection of any type, found by its name or its id.
type connectionDataSource struct {
	client *client.Client
}

func newConnectionDataSource() datasource.DataSource {
	return &connectionDataSource{}
}

type connectionDataModel struct {
	ID    types.String `tfsdk:"id"`
	Name  types.String `tfsdk:"name"`
	Type  types.String `tfsdk:"type"`
	Roles types.List   `tfsdk:"roles"`
}

// connectionSummary is what the data source reads of a Connection of any type.
type connectionSummary struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Type  string   `json:"type"`
	Roles []string `json:"roles"`
}

// connectionPageSize is the page of listConnections that a search by name reads, the API's largest.
const connectionPageSize = 500

func (d *connectionDataSource) Metadata(_ context.Context, req datasource.MetadataRequest,
	resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_connection"
}

func (d *connectionDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Connection of any type that Terraform does not manage, such as a Notification " +
			"gateway, found by its `name` or its `id`, exactly one of them (`listConnections`, `getConnection`).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The Connection's " +
				"`public_id`: set it to find the Connection by it, or read it."},
			"name": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The " +
				"Connection's name: set it to find the Connection by it, or read it."},
			"type": schema.StringAttribute{Computed: true, MarkdownDescription: "The Connection's type: " +
				"`mattermost`, `telegram`, `bridge` or `slack`."},
			"roles": schema.ListAttribute{Computed: true, ElementType: types.StringType, MarkdownDescription: "The " +
				"roles of a Bridge Connection, from the `info` its last check read: `messenger`, `gateway` or both, " +
				"`messenger` while the bridge declares none. Empty for the other types."},
		},
	}
}

func (d *connectionDataSource) Configure(_ context.Context, req datasource.ConfigureRequest,
	resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("The data source got %T instead of the "+
			"provider's client. Report this to the provider's maintainers.", req.ProviderData))
		return
	}
	d.client = c
}

func (d *connectionDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest,
	resp *datasource.ValidateConfigResponse) {
	var cfg connectionDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || cfg.ID.IsUnknown() || cfg.Name.IsUnknown() {
		return
	}
	if cfg.ID.IsNull() == cfg.Name.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Set name or id",
			"data.muster_connection finds one Connection by its name or by its id: set exactly one of them.")
	}
}

func (d *connectionDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg connectionDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if d.client == nil {
		resp.Diagnostics.AddError("Provider not configured", "The data source has no client of Muster: the "+
			"provider was not configured.")
		return
	}
	var found connectionSummary
	var ok bool
	if known(cfg.ID) {
		found, ok = d.byID(ctx, cfg.ID.ValueString(), &resp.Diagnostics)
	} else {
		found, ok = d.byName(ctx, cfg.Name.ValueString(), &resp.Diagnostics)
	}
	if !ok {
		return
	}
	roles := []string{}
	if found.Type == string(gen.ConnectionTypeBridge) {
		roles = nonNil(found.Roles)
	}
	m := connectionDataModel{ID: types.StringValue(found.ID), Name: types.StringValue(found.Name),
		Type: types.StringValue(found.Type), Roles: listOf(ctx, nil, roles, &resp.Diagnostics)}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (d *connectionDataSource) byID(ctx context.Context, id string, diags *diag.Diagnostics) (connectionSummary,
	bool) {
	answer, err := d.client.GetConnectionWithResponse(ctx, id)
	var conn *gen.Connection
	if err == nil {
		conn, _, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, connectionETag)
	}
	if NotFound(err) {
		diags.AddAttributeError(path.Root("id"), "No such Connection", fmt.Sprintf("No Connection has the id %q.",
			id))
		return connectionSummary{}, false
	}
	if err != nil {
		diags.Append(Object{Kind: "Connection", Name: id}.ErrorDiagnostics(ctx, "read", err)...)
		return connectionSummary{}, false
	}
	return summaryOf(*conn, diags)
}

func (d *connectionDataSource) byName(ctx context.Context, name string, diags *diag.Diagnostics) (connectionSummary,
	bool) {
	var matches []connectionSummary
	var cursor *string
	for {
		limit := connectionPageSize
		answer, err := d.client.ListConnectionsWithResponse(ctx, &gen.ListConnectionsParams{Limit: &limit,
			Cursor: cursor})
		var page *gen.ConnectionList
		if err == nil {
			page, _, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200,
				func(*gen.ConnectionList) *string { return nil })
		}
		if err != nil {
			diags.Append(Object{Kind: "Connection", Name: name}.ErrorDiagnostics(ctx, "list", err)...)
			return connectionSummary{}, false
		}
		for _, conn := range page.Items {
			s, ok := summaryOf(conn, diags)
			if !ok {
				return connectionSummary{}, false
			}
			if s.Name == name {
				matches = append(matches, s)
			}
		}
		next := page.NextCursor
		if !next.IsSpecified() || next.IsNull() || next.MustGet() == "" {
			break
		}
		cursor = new(next.MustGet())
	}
	switch len(matches) {
	case 1:
		return matches[0], true
	case 0:
		diags.AddAttributeError(path.Root("name"), "No such Connection", fmt.Sprintf("No Connection is named %q.",
			name))
	default:
		diags.AddAttributeError(path.Root("name"), "More than one Connection", fmt.Sprintf("%d Connections are "+
			"named %q: find the one by its id.", len(matches), name))
	}
	return connectionSummary{}, false
}

func summaryOf(conn gen.Connection, diags *diag.Diagnostics) (connectionSummary, bool) {
	var s connectionSummary
	raw, err := conn.MarshalJSON()
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	if err != nil {
		diags.AddError("Cannot read the Connection", err.Error())
		return s, false
	}
	return s, true
}
