// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"github.com/hashicorp/terraform-plugin-framework/resource"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// teamEscalationChains is the list of muster_team_escalation_chains: the Escalation chains of a Team.
var teamEscalationChains = teamList{
	TypeName:    "team_escalation_chains",
	Field:       "chain_entries",
	IDAttribute: "chain_id",
	Noun:        "Escalation chain",
	Description: "The Escalation chains of a Team with their Severity conditions (`getTeam`, `updateTeam`): the " +
		"chains that run on the Alert Groups of the Team wherever their Route runs the Teams' chains " +
		"(`run_team_chains`). A resource of its own, so that a chain owned by the Team (`owning_team_id`) and the " +
		"Team's list of it make no cycle.",
	Of: func(t *gen.Team) []teamListEntry {
		out := make([]teamListEntry, 0, len(t.ChainEntries))
		for _, e := range t.ChainEntries {
			out = append(out, teamListEntry{ID: e.ChainId, Condition: conditionOf(e.SeverityCondition)})
		}
		return out
	},
	Put: func(in *gen.TeamInput, entries []teamListEntry) {
		list := make([]gen.ChainEntry, 0, len(entries))
		for _, e := range entries {
			list = append(list, gen.ChainEntry{ChainId: e.ID, SeverityCondition: new(gen.SeverityCondition(e.Condition))})
		}
		in.ChainEntries = &list
	},
}

func newTeamEscalationChainsResource() resource.Resource {
	return newTeamListResource(teamEscalationChains)
}
