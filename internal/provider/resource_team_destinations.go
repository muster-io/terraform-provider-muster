// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"github.com/hashicorp/terraform-plugin-framework/resource"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// teamDestinations is the list of muster_team_destinations: the Destination entries of a Team.
var teamDestinations = teamList{
	TypeName:    "team_destinations",
	Field:       "destination_entries",
	IDAttribute: "destination_id",
	Noun:        "Destination",
	Description: "The Destinations of a Team with their Severity conditions (`getTeam`, `updateTeam`): where the " +
		"Alert Groups of the Team arrive from the Routes that deliver to the Teams from the label. A resource of " +
		"its own, so that a Destination owned by the Team (`owning_team_id`) and the Team's list of it make no " +
		"cycle. When a Destination becomes one of the Team's and has no Mention entry of the kind `team` for the " +
		"Team, Muster adds one for every Loud event, except to a Telegram Destination; write that entry in the " +
		"Destination's `mention_entries`, `{ target = { kind = \"team\", team_id = <the Team's id> } }`, or the " +
		"next plan of the Destination removes it.",
	Of: func(t *gen.Team) []teamListEntry {
		out := make([]teamListEntry, 0, len(t.DestinationEntries))
		for _, e := range t.DestinationEntries {
			out = append(out, teamListEntry{ID: e.DestinationId, Condition: conditionOf(e.SeverityCondition)})
		}
		return out
	},
	Put: func(in *gen.TeamInput, entries []teamListEntry) {
		list := make([]gen.DestinationEntry, 0, len(entries))
		for _, e := range entries {
			list = append(list, gen.DestinationEntry{DestinationId: e.ID,
				SeverityCondition: new(gen.SeverityCondition(e.Condition))})
		}
		in.DestinationEntries = &list
	},
}

func newTeamDestinationsResource() resource.Resource {
	return newTeamListResource(teamDestinations)
}
