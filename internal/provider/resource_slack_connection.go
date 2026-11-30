// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type slackConnectionModel struct {
	connectionCommon
	EventMode                   types.String `tfsdk:"event_mode"`
	AppToken                    types.String `tfsdk:"app_token"`
	AppTokenWO                  types.String `tfsdk:"app_token_wo"`
	AppTokenWOVersion           types.Int64  `tfsdk:"app_token_wo_version"`
	SlackSigningSecret          types.String `tfsdk:"slack_signing_secret"`
	SlackSigningSecretWO        types.String `tfsdk:"slack_signing_secret_wo"`
	SlackSigningSecretWOVersion types.Int64  `tfsdk:"slack_signing_secret_wo_version"`
}

var slackConnectionKind = connectionKind{Type: "slack", Title: "Slack",
	Limiter: gen.Limiter{Limit: 50, PerSeconds: 60},
	Secrets: map[string]string{
		"app_token": "The app-level token (`xapp-…`) with the scope `connections:write`, a Secret; `socket` mode " +
			"needs it.",
		"slack_signing_secret": "The Slack signing secret of the app, a Secret; `http` mode needs it.",
	}}

var slackConnectionSchema = connectionSchema(slackConnectionKind, "A Slack Connection: the bot of a Slack app "+
	"in one workspace, which Slack Destinations post with (the Connection operations). The bot token is the "+
	"bot's (`xoxb-…`).",
	map[string]schema.Attribute{
		"event_mode": OneOf(schema.StringAttribute{Optional: true, Computed: true,
			Default: stringdefault.StaticString(string(gen.SlackEventModeSocket)),
			MarkdownDescription: "How the Connection receives button presses: `socket`, through a Socket Mode " +
				"connection with the app-level token, or `http`, posted by Slack to the Connection's callback " +
				"address and signed with the Slack signing secret. Defaults to `socket`."}, gen.SlackEventModeValues()),
	})

func newSlackConnectionResource() resource.Resource {
	return &connectionResource[slackConnectionModel, *slackConnectionModel]{
		kind: slackConnectionKind, schema: &slackConnectionSchema}
}

func (m *slackConnectionModel) common() *connectionCommon {
	return &m.connectionCommon
}

// address is null: Slack's address is fixed.
func (m *slackConnectionModel) address() types.String {
	return types.StringNull()
}

func (m *slackConnectionModel) input(ctx context.Context, s connectionShared, c change,
	diags *diag.Diagnostics) gen.ConnectionInput {
	in := gen.SlackConnectionInput{Type: "slack", Name: s.Name, Limiter: s.Limiter, Proxy: s.Proxy,
		BotToken: s.BotToken, EventMode: gen.SlackEventModeSocket}
	if v := pointerOf[gen.SlackEventMode](m.EventMode); v != nil {
		in.EventMode = *v
	}
	if token, send := c.secret(ctx, path.Empty(), "app_token", diags); send {
		in.AppToken = &token
	}
	if secret, send := c.secret(ctx, path.Empty(), "slack_signing_secret", diags); send {
		in.SlackSigningSecret = &secret
	}
	return connectionInputOf(&in, (*gen.ConnectionInput).FromSlackConnectionInput, diags)
}

func (m *slackConnectionModel) fill(read gen.Connection, refresh bool, diags *diag.Diagnostics) connectionRead {
	c, err := read.AsSlackConnection()
	if err != nil {
		diags.AddError("Cannot read the Slack Connection", err.Error())
		return connectionRead{}
	}
	m.EventMode = types.StringValue(string(c.EventMode))
	m.AppToken = keptSecret(m.AppToken, c.AppTokenStatus.Set, refresh)
	m.AppTokenWO = types.StringNull()
	m.SlackSigningSecret = keptSecret(m.SlackSigningSecret, c.SlackSigningSecretStatus.Set, refresh)
	m.SlackSigningSecretWO = types.StringNull()
	return connectionRead{ID: c.Id, Name: c.Name, ETag: c.Etag, Limiter: c.Limiter, Proxy: c.Proxy,
		BotTokenSet: c.BotTokenStatus.Set}
}
