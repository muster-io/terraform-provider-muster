// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type slackDestinationModel struct {
	destinationCommon
	messengerCommon
}

var slackDestinationKind = destinationKind{Type: gen.DestinationTypeSlack, Title: "Slack",
	Limiter: gen.Limiter{Limit: 30, PerSeconds: 60}, LimiterNote: "half of Slack's limit of a message per second " +
		"per channel",
	Mentions: "Slack mentions everyone in the chat with `channel` or `here`, people, and groups — with their " +
		"`group_id` — and Teams only while the last check of its Connection found the scope `usergroups:read`."}

var slackDestinationSchema = destinationSchema(slackDestinationKind, "A Slack Destination: a public or private "+
	"channel of the workspace of a Slack Connection, where its bot posts the Alert Groups of its Routes (the "+
	"Destination operations).",
	messengerAttributes("Slack", "The channel's id as Slack shows it in the channel's details, `C…`, or `G…` "+
		"for a private channel of an older workspace; the bot must be a member."))

func newSlackDestinationResource() resource.Resource {
	return &destinationResource[slackDestinationModel, *slackDestinationModel]{
		kind: slackDestinationKind, schema: &slackDestinationSchema}
}

func (m *slackDestinationModel) common() *destinationCommon {
	return &m.destinationCommon
}

func (m *slackDestinationModel) input(ctx context.Context, s destinationShared, _ change,
	diags *diag.Diagnostics) gen.DestinationInput {
	in := gen.SlackDestinationInput{Type: gen.SlackDestinationInputTypeSlack, Name: s.Name,
		ConnectionId: m.ConnectionID.ValueString(), ChannelId: m.ChannelID.ValueString(),
		MentionEntries: &s.MentionEntries, OwningTeamId: s.OwningTeamID, Buttons: buttonsInput(ctx, m.Buttons, diags),
		Limiter: s.Limiter}
	return destinationInputOf(&in, (*gen.DestinationInput).FromSlackDestinationInput, diags)
}

func (m *slackDestinationModel) fill(ctx context.Context, read gen.Destination, _ bool,
	diags *diag.Diagnostics) destinationRead {
	d, err := read.AsSlackDestination()
	if err != nil {
		diags.AddError("Cannot read the Slack Destination", err.Error())
		return destinationRead{}
	}
	m.fillMessenger(ctx, d.ConnectionId, d.ChannelId, d.Buttons, diags)
	return destinationRead{ID: d.Id, Name: d.Name, ETag: d.Etag, MentionEntries: d.MentionEntries,
		OwningTeamID: d.OwningTeamId, Limiter: d.Limiter}
}
