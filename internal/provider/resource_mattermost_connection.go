// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type mattermostConnectionModel struct {
	connectionCommon
	ServerURL types.String `tfsdk:"server_url"`
}

var mattermostConnectionKind = connectionKind{Type: "mattermost", Title: "Mattermost",
	Limiter: gen.Limiter{Limit: 5, PerSeconds: 1}}

var mattermostConnectionSchema = connectionSchema(mattermostConnectionKind, "A Mattermost Connection: the bot "+
	"of a Mattermost server, which Mattermost Destinations post with (the Connection operations).",
	map[string]schema.Attribute{
		"server_url": schema.StringAttribute{Required: true, MarkdownDescription: "The Mattermost server's URL, " +
			"such as `https://mattermost.example.org`." + newAddressNote},
	})

// newAddressNote is the note of the address that Muster sends the bot token to.
const newAddressNote = " Muster sends the bot token only to the address it was entered for, so a change of it " +
	"sends the configured bot token again, `bot_token_wo` whatever its version."

func newMattermostConnectionResource() resource.Resource {
	return &connectionResource[mattermostConnectionModel, *mattermostConnectionModel]{
		kind: mattermostConnectionKind, schema: &mattermostConnectionSchema}
}

func (m *mattermostConnectionModel) common() *connectionCommon {
	return &m.connectionCommon
}

func (m *mattermostConnectionModel) address() types.String {
	return m.ServerURL
}

func (m *mattermostConnectionModel) input(_ context.Context, s connectionShared, _ change,
	diags *diag.Diagnostics) gen.ConnectionInput {
	in := gen.MattermostConnectionInput{Type: "mattermost", Name: s.Name, Limiter: s.Limiter, Proxy: s.Proxy,
		BotToken: s.BotToken, ServerUrl: m.ServerURL.ValueString()}
	return connectionInputOf(&in, (*gen.ConnectionInput).FromMattermostConnectionInput, diags)
}

func (m *mattermostConnectionModel) fill(read gen.Connection, _ bool, diags *diag.Diagnostics) connectionRead {
	c, err := read.AsMattermostConnection()
	if err != nil {
		diags.AddError("Cannot read the Mattermost Connection", err.Error())
		return connectionRead{}
	}
	m.ServerURL = urlOf(c.ServerUrl, m.ServerURL)
	return connectionRead{ID: c.Id, Name: c.Name, ETag: c.Etag, Limiter: c.Limiter, Proxy: c.Proxy,
		BotTokenSet: c.BotTokenStatus.Set}
}
