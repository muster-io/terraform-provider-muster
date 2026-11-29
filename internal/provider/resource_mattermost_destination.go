// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"maps"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type mattermostDestinationModel struct {
	destinationCommon
	messengerCommon
	TeamID types.String `tfsdk:"team_id"`
}

var mattermostDestinationKind = destinationKind{Type: gen.DestinationTypeMattermost, Title: "Mattermost",
	Limiter: gen.Limiter{Limit: 5, PerSeconds: 1}, LimiterNote: "the default limiter of a Mattermost Connection",
	Mentions: "Mattermost mentions everyone in the chat with `channel`, `here` or `all`, people, groups, Teams and " +
		"the On-call."}

var mattermostDestinationSchema = destinationSchema(mattermostDestinationKind, "A Mattermost Destination: a "+
	"channel of a Mattermost team that a Mattermost Connection's bot posts the Alert Groups of its Routes to (the "+
	"Destination operations).",
	func() map[string]schema.Attribute {
		attributes := messengerAttributes("Mattermost", "The id of the Mattermost channel, of which the bot is a "+
			"member.")
		maps.Copy(attributes, map[string]schema.Attribute{
			"team_id": schema.StringAttribute{Required: true, MarkdownDescription: "The id of the channel's " +
				"Mattermost team: a team of the Mattermost server, not a Muster Team, which `owning_team_id` names."},
		})
		return attributes
	}())

func newMattermostDestinationResource() resource.Resource {
	return &destinationResource[mattermostDestinationModel, *mattermostDestinationModel]{
		kind: mattermostDestinationKind, schema: &mattermostDestinationSchema}
}

func (m *mattermostDestinationModel) common() *destinationCommon {
	return &m.destinationCommon
}

func (m *mattermostDestinationModel) input(ctx context.Context, s destinationShared, _ change,
	diags *diag.Diagnostics) gen.DestinationInput {
	in := gen.MattermostDestinationInput{Type: gen.MattermostDestinationInputTypeMattermost, Name: s.Name,
		ConnectionId: m.ConnectionID.ValueString(), TeamId: m.TeamID.ValueString(),
		ChannelId: m.ChannelID.ValueString(), MentionEntries: &s.MentionEntries, OwningTeamId: s.OwningTeamID,
		Buttons: buttonsInput(ctx, m.Buttons, diags), Limiter: s.Limiter}
	return destinationInputOf(&in, (*gen.DestinationInput).FromMattermostDestinationInput, diags)
}

func (m *mattermostDestinationModel) fill(ctx context.Context, read gen.Destination, _ bool,
	diags *diag.Diagnostics) destinationRead {
	d, err := read.AsMattermostDestination()
	if err != nil {
		diags.AddError("Cannot read the Mattermost Destination", err.Error())
		return destinationRead{}
	}
	m.TeamID = types.StringValue(d.TeamId)
	m.fillMessenger(ctx, d.ConnectionId, d.ChannelId, d.Buttons, diags)
	return destinationRead{ID: d.Id, Name: d.Name, ETag: d.Etag, MentionEntries: d.MentionEntries,
		OwningTeamID: d.OwningTeamId, Limiter: d.Limiter}
}
