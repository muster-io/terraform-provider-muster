// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ datasource.DataSourceWithConfigure      = (*userDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*userDataSource)(nil)
)

// userDataSource is data.muster_user: one User, found by its login, its email or its id. Users are never resources:
// people sign in, and Admins invite them (C-33.FR-5).
type userDataSource struct {
	dataSourceClient
}

func newUserDataSource() datasource.DataSource {
	return &userDataSource{}
}

type userDataModel struct {
	ID     types.String `tfsdk:"id"`
	Login  types.String `tfsdk:"login"`
	Email  types.String `tfsdk:"email"`
	Name   types.String `tfsdk:"name"`
	Role   types.String `tfsdk:"role"`
	Status types.String `tfsdk:"status"`
}

// userPageSize is the page of listUsers that a search reads, the API's largest.
const userPageSize = 500

func (d *userDataSource) Metadata(_ context.Context, req datasource.MetadataRequest,
	resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user"
}

func (d *userDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A User, found by its `login`, its `email` or its `id`, exactly one of them (`listUsers` " +
			"with `q`, then an exact match ignoring case; `getUser`), such as a person of a Rotation layer or a Team " +
			"member. Users and Service accounts are never resources of the provider. A deleted User is found only " +
			"by its `id`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The User's " +
				"`public_id`: set it to find the User by it, or read it."},
			"login": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The User's login: " +
				"set it to find the User by it, or read it."},
			"email": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The User's email: " +
				"set it to find the User by it, or read it; null for a User without one."},
			"name": schema.StringAttribute{Computed: true, MarkdownDescription: "The User's display name."},
			"role": schema.StringAttribute{Computed: true, MarkdownDescription: "The User's Role: `admin`, " +
				"`responder` or `viewer`."},
			"status": schema.StringAttribute{Computed: true, MarkdownDescription: "`active`, `disabled` or " +
				"`deleted`."},
		},
	}
}

func (d *userDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest,
	resp *datasource.ValidateConfigResponse) {
	var cfg userDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || cfg.ID.IsUnknown() || cfg.Login.IsUnknown() || cfg.Email.IsUnknown() {
		return
	}
	set := 0
	for _, v := range []types.String{cfg.ID, cfg.Login, cfg.Email} {
		if !v.IsNull() {
			set++
		}
	}
	if set != 1 {
		resp.Diagnostics.AddAttributeError(path.Root("login"), "Set login, email or id",
			"data.muster_user finds one User by its login, by its email or by its id: set exactly one of them.")
	}
}

func (d *userDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg userDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || !d.ready(&resp.Diagnostics) {
		return
	}
	var user *gen.User
	switch {
	case known(cfg.ID):
		user = d.byID(ctx, cfg.ID.ValueString(), &resp.Diagnostics)
	case known(cfg.Login):
		user = d.search(ctx, "login", cfg.Login.ValueString(), func(u gen.User) string { return u.Login },
			&resp.Diagnostics)
	default:
		user = d.search(ctx, "email", cfg.Email.ValueString(), func(u gen.User) string {
			if u.Email.IsSpecified() && !u.Email.IsNull() {
				return u.Email.MustGet()
			}
			return ""
		}, &resp.Diagnostics)
	}
	if user == nil {
		return
	}
	m := userDataModel{ID: types.StringValue(user.Id), Login: types.StringValue(user.Login),
		Email: nullableStringOf(user.Email), Name: types.StringValue(user.Name), Role: types.StringValue(string(user.Role)),
		Status: types.StringValue(string(user.Status))}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (d *userDataSource) byID(ctx context.Context, id string, diags *diag.Diagnostics) *gen.User {
	answer, err := d.client.GetUserWithResponse(ctx, id)
	var user *gen.User
	if err == nil {
		user, _, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, func(u *gen.User) *string {
			return u.Etag
		})
	}
	if NotFound(err) {
		diags.AddAttributeError(path.Root("id"), "No such User", fmt.Sprintf("No User has the id %q.", id))
		return nil
	}
	if err != nil {
		diags.Append(Object{Kind: "User", Name: id}.ErrorDiagnostics(ctx, "read", err)...)
		return nil
	}
	return user
}

// search finds the one User that is not deleted whose attribute, as of reads it, is value, ignoring case: listUsers
// with q matches name, login and email in part.
func (d *userDataSource) search(ctx context.Context, attribute, value string, of func(gen.User) string,
	diags *diag.Diagnostics) *gen.User {
	var matches []gen.User
	var cursor *string
	for {
		limit := userPageSize
		answer, err := d.client.ListUsersWithResponse(ctx, &gen.ListUsersParams{Q: &value, Limit: &limit,
			Cursor: cursor})
		var page *gen.UserList
		if err == nil {
			page, _, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200,
				func(*gen.UserList) *string { return nil })
		}
		if err != nil {
			diags.Append(Object{Kind: "User", Name: value}.ErrorDiagnostics(ctx, "list", err)...)
			return nil
		}
		for _, u := range page.Items {
			if u.Status != gen.UserStatusDeleted && strings.EqualFold(of(u), value) {
				matches = append(matches, u)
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
		return &matches[0]
	case 0:
		diags.AddAttributeError(path.Root(attribute), "No such User", fmt.Sprintf("No User has the %s %q.",
			attribute, value))
	default:
		diags.AddAttributeError(path.Root(attribute), "More than one User", fmt.Sprintf("%d Users have the %s "+
			"%q: find the one by its id.", len(matches), attribute, value))
	}
	return nil
}

// dataSourceClient holds the client that the provider's Configure made, for the data sources that embed it.
type dataSourceClient struct {
	client *client.Client
}

func (c *dataSourceClient) Configure(_ context.Context, req datasource.ConfigureRequest,
	resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	cl, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("The data source got %T instead of the "+
			"provider's client. Report this to the provider's maintainers.", req.ProviderData))
		return
	}
	c.client = cl
}

func (c *dataSourceClient) ready(diags *diag.Diagnostics) bool {
	if c.client == nil {
		diags.AddError("Provider not configured", "The data source has no client of Muster: the provider was not "+
			"configured.")
		return false
	}
	return true
}
