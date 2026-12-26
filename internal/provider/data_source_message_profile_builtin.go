// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type messageProfileBuiltin struct{ dataSourceClient }

func newMessageProfileBuiltinDataSource() datasource.DataSource {
	return &messageProfileBuiltin{}
}

type builtinProfileModel struct {
	SystemKey types.String `tfsdk:"system_key"`
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	ETag      types.String `tfsdk:"etag"`
}

func (d *messageProfileBuiltin) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_message_profile_builtin"
}

func (d *messageProfileBuiltin) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Look up an immutable Message profile on the current installation by its stable system key. Requires active Message profiles and message-profiles:read.",
		Attributes: map[string]schema.Attribute{
			"system_key": schema.StringAttribute{Required: true, MarkdownDescription: "The built-in key, compact or detailed."},
			"id":         schema.StringAttribute{Computed: true, MarkdownDescription: "The profile public ID for this Organization."},
			"name":       schema.StringAttribute{Computed: true, MarkdownDescription: "The display name."},
			"etag":       schema.StringAttribute{Computed: true, MarkdownDescription: "The ETag of this Message profile."},
		},
	}
}

func (d *messageProfileBuiltin) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg builtinProfileModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || !d.ready(&resp.Diagnostics) || !profilesReady(ctx, d.client, &resp.Diagnostics) {
		return
	}
	var params gen.ListMessageProfilesParams
	key := cfg.SystemKey.ValueString()
	for {
		reply, err := d.client.ListMessageProfilesWithResponse(ctx, &params)
		var page *gen.MessageProfileList
		if err == nil {
			page, _, err = answerOf(reply.HTTPResponse, reply.Body, reply.JSON200, func(*gen.MessageProfileList) *string { return nil })
		}
		if err != nil {
			resp.Diagnostics.Append(Object{Kind: "Message profile", Name: key}.ErrorDiagnostics(ctx, "list", err)...)
			return
		}
		for _, p := range page.Items {
			if !nullableStringOf(p.SystemKey).Equal(cfg.SystemKey) {
				continue
			}
			cfg.ID, cfg.Name, cfg.ETag = types.StringValue(p.Id), types.StringValue(p.Name), stringOf(p.Etag)
			resp.Diagnostics.Append(resp.State.Set(ctx, cfg)...)
			return
		}
		next := nullableStringOf(page.NextCursor)
		if next.ValueString() == "" {
			break
		}
		params.Cursor = new(next.ValueString())
	}
	resp.Diagnostics.AddAttributeError(path.Root("system_key"), "No such built-in Message profile",
		fmt.Sprintf("Muster has no built-in Message profile with system_key %q.", key))
}
