// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type telegramConnectionModel struct {
	connectionCommon
	BotAPIBaseURL types.String `tfsdk:"bot_api_base_url"`
	UpdateMode    types.String `tfsdk:"update_mode"`
}

var telegramConnectionKind = connectionKind{Type: "telegram", Title: "Telegram",
	Limiter: gen.Limiter{Limit: 15, PerSeconds: 1}}

const telegramBotAPI = "https://api.telegram.org"

var telegramConnectionSchema = connectionSchema(telegramConnectionKind, "A Telegram Connection: a Telegram bot, "+
	"which Telegram Destinations post with (the Connection operations).",
	map[string]schema.Attribute{
		"bot_api_base_url": schema.StringAttribute{Optional: true, Computed: true,
			Default: stringdefault.StaticString(telegramBotAPI),
			MarkdownDescription: "The URL of the Bot API server, with a path prefix if it has one. Defaults to `" +
				telegramBotAPI + "`; a self-hosted Bot API server keeps the bot on that server only." + newAddressNote},
		"update_mode": OneOf(schema.StringAttribute{Optional: true, Computed: true,
			Default: stringdefault.StaticString(string(gen.TelegramUpdateModeLongPolling)),
			MarkdownDescription: "How Muster receives the bot's updates: `long_polling` or `webhook`. Defaults to " +
				"`long_polling`."}, gen.TelegramUpdateModeValues()),
	})

func newTelegramConnectionResource() resource.Resource {
	return &connectionResource[telegramConnectionModel, *telegramConnectionModel]{
		kind: telegramConnectionKind, schema: &telegramConnectionSchema}
}

func (m *telegramConnectionModel) common() *connectionCommon {
	return &m.connectionCommon
}

func (m *telegramConnectionModel) address() types.String {
	return m.BotAPIBaseURL
}

func (m *telegramConnectionModel) input(_ context.Context, s connectionShared, _ change,
	diags *diag.Diagnostics) gen.ConnectionInput {
	in := gen.TelegramConnectionInput{Type: "telegram", Name: s.Name, Limiter: s.Limiter, Proxy: s.Proxy,
		BotToken: s.BotToken, BotApiBaseUrl: telegramBotAPI, UpdateMode: gen.TelegramUpdateModeLongPolling}
	assignString(m.BotAPIBaseURL, &in.BotApiBaseUrl)
	if v := pointerOf[gen.TelegramUpdateMode](m.UpdateMode); v != nil {
		in.UpdateMode = *v
	}
	return connectionInputOf(&in, (*gen.ConnectionInput).FromTelegramConnectionInput, diags)
}

func (m *telegramConnectionModel) fill(read gen.Connection, _ bool, diags *diag.Diagnostics) connectionRead {
	c, err := read.AsTelegramConnection()
	if err != nil {
		diags.AddError("Cannot read the Telegram Connection", err.Error())
		return connectionRead{}
	}
	m.BotAPIBaseURL = urlOf(c.BotApiBaseUrl, m.BotAPIBaseURL)
	m.UpdateMode = types.StringValue(string(c.UpdateMode))
	return connectionRead{ID: c.Id, Name: c.Name, ETag: c.Etag, Limiter: c.Limiter, Proxy: c.Proxy,
		BotTokenSet: c.BotTokenStatus.Set}
}
