// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"net/http"
	"testing"
)

// bridgeDestination is a Destination on the demo Connection "Example Bridge" and the channel ch-alerts of the fake
// bridge, which declares no everyone_mentions: the entries name Users.
var bridgeDestination = messengerCase{typ: "bridge", title: "Bridge", demo: "Example Bridge", channel: "ch-alerts",
	limiter: "30/60"}

func TestBridgeDestinationResource_create(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_bridge_destination", f)
	_, diags := h.create(destinationCases[2].config)
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPost); w.body["channel_id"] != "ch-alerts" || w.body["connection_id"] != "CN000000000003" {
		t.Fatalf("create %v", w.body)
	}
}

// TestAccBridgeDestination_basic: see testMessengerDestination; everyone in the chat, which the fake bridge does not
// declare, is refused at the entry's target.
func TestAccBridgeDestination_basic(t *testing.T) {
	testMessengerDestination(t, bridgeDestination)
}

// TestAccBridgeDestination_import: see testMessengerDestinationImport.
func TestAccBridgeDestination_import(t *testing.T) {
	testMessengerDestinationImport(t, bridgeDestination)
}
