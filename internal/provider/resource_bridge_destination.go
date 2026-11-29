// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type bridgeDestinationModel struct {
	destinationCommon
	messengerCommon
}

var bridgeDestinationKind = destinationKind{Type: gen.DestinationTypeBridge, Title: "Bridge",
	Limiter: gen.Limiter{Limit: 30, PerSeconds: 60}, LimiterNote: "Muster's proposal for a Bridge Destination",
	Mentions: "A Bridge mentions any person, the words of everyone that its bridge declares in " +
		"`everyone_mentions`, and groups and Teams only when it declares `group_mentions`."}

var bridgeDestinationSchema = destinationSchema(bridgeDestinationKind, "A Bridge Destination: a channel of the "+
	"messenger of a bridge, where a Bridge Connection's bot posts the Alert Groups of its Routes (the Destination "+
	"operations). The Connection must not be a Notification gateway alone.",
	messengerAttributes("Bridge", "The channel as its messenger names it, an opaque string; the bridge's "+
		"`checkChannel` checks it."))

func newBridgeDestinationResource() resource.Resource {
	return &destinationResource[bridgeDestinationModel, *bridgeDestinationModel]{
		kind: bridgeDestinationKind, schema: &bridgeDestinationSchema}
}

func (m *bridgeDestinationModel) common() *destinationCommon {
	return &m.destinationCommon
}

func (m *bridgeDestinationModel) input(ctx context.Context, s destinationShared, _ change,
	diags *diag.Diagnostics) gen.DestinationInput {
	in := gen.BridgeDestinationInput{Type: gen.BridgeDestinationInputTypeBridge, Name: s.Name,
		ConnectionId: m.ConnectionID.ValueString(), ChannelId: m.ChannelID.ValueString(),
		MentionEntries: &s.MentionEntries, OwningTeamId: s.OwningTeamID, Buttons: buttonsInput(ctx, m.Buttons, diags),
		Limiter: s.Limiter}
	return destinationInputOf(&in, (*gen.DestinationInput).FromBridgeDestinationInput, diags)
}

func (m *bridgeDestinationModel) fill(ctx context.Context, read gen.Destination, _ bool,
	diags *diag.Diagnostics) destinationRead {
	d, err := read.AsBridgeDestination()
	if err != nil {
		diags.AddError("Cannot read the Bridge Destination", err.Error())
		return destinationRead{}
	}
	m.fillMessenger(ctx, d.ConnectionId, d.ChannelId, d.Buttons, diags)
	return destinationRead{ID: d.Id, Name: d.Name, ETag: d.Etag, MentionEntries: d.MentionEntries,
		OwningTeamID: d.OwningTeamId, Limiter: d.Limiter}
}
