// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type telegramDestinationModel struct {
	destinationCommon
	messengerCommon
}

var telegramDestinationKind = destinationKind{Type: gen.DestinationTypeTelegram, Title: "Telegram",
	Limiter: gen.Limiter{Limit: 10, PerSeconds: 60}, LimiterNote: "half of Telegram's limit per chat",
	Mentions: "Telegram mentions people and the On-call only."}

var telegramDestinationSchema = destinationSchema(telegramDestinationKind, "A Telegram Destination: a Telegram "+
	"channel with comments, where a Telegram Connection's bot posts the Alert Groups of its Routes and replies in "+
	"the channel's discussion group, which Muster finds itself (the Destination operations).",
	messengerAttributes("Telegram", "The channel's chat id or `@username`; comments must be enabled on it."))

func newTelegramDestinationResource() resource.Resource {
	return &destinationResource[telegramDestinationModel, *telegramDestinationModel]{
		kind: telegramDestinationKind, schema: &telegramDestinationSchema}
}

func (m *telegramDestinationModel) common() *destinationCommon {
	return &m.destinationCommon
}

func (m *telegramDestinationModel) input(ctx context.Context, s destinationShared, _ change,
	diags *diag.Diagnostics) gen.DestinationInput {
	in := gen.TelegramDestinationInput{Type: gen.TelegramDestinationInputTypeTelegram, Name: s.Name,
		ConnectionId: m.ConnectionID.ValueString(), ChannelId: m.ChannelID.ValueString(),
		MentionEntries: &s.MentionEntries, OwningTeamId: s.OwningTeamID, Buttons: buttonsInput(ctx, m.Buttons, diags),
		Limiter: s.Limiter}
	return destinationInputOf(&in, (*gen.DestinationInput).FromTelegramDestinationInput, diags)
}

func (m *telegramDestinationModel) fill(ctx context.Context, read gen.Destination, _ bool,
	diags *diag.Diagnostics) destinationRead {
	d, err := read.AsTelegramDestination()
	if err != nil {
		diags.AddError("Cannot read the Telegram Destination", err.Error())
		return destinationRead{}
	}
	m.fillMessenger(ctx, d.ConnectionId, d.ChannelId, d.Buttons, diags)
	return destinationRead{ID: d.Id, Name: d.Name, ETag: d.Etag, MentionEntries: d.MentionEntries,
		OwningTeamID: d.OwningTeamId, Limiter: d.Limiter}
}
