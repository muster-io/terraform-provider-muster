// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"net/http"
	"testing"
)

// slackDestination is a Destination on the demo Connection "Example Slack" and the channel C0FAKEALERTS of the fake
// Slack server's first app, with the bot.
var slackDestination = messengerCase{typ: "slack", title: "Slack", demo: "Example Slack", channel: "C0FAKEALERTS",
	limiter: "30/60", everyone: true}

func TestSlackDestinationResource_create(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_slack_destination", f)
	_, diags := h.create(withConfig(destinationCases[3].config, map[string]any{"mention_entries": []any{
		map[string]any{"target": map[string]any{"kind": "group", "group": "payments-team", "group_id": "S0FAKEPAYTEAM"}}}}))
	mustOK(t, diags)
	if got := jsonText(t, f.lastWrite(http.MethodPost).body["mention_entries"]); got !=
		`[{"target":{"group":"payments-team","group_id":"S0FAKEPAYTEAM","kind":"group"}}]` {
		t.Fatalf("mention_entries %s", got)
	}
}

// TestAccSlackDestination_basic: see testMessengerDestination, with everyone in the chat for ack_timeout.
func TestAccSlackDestination_basic(t *testing.T) {
	testMessengerDestination(t, slackDestination)
}

// TestAccSlackDestination_import: see testMessengerDestinationImport.
func TestAccSlackDestination_import(t *testing.T) {
	testMessengerDestinationImport(t, slackDestination)
}
