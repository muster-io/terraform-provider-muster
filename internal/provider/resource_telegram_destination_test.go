// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"net/http"
	"testing"
)

// telegramDestination is a Destination on the demo Connection "Example Telegram" and the channel @muster_alerts of
// the fake Telegram server, which has comments; Telegram mentions people only.
var telegramDestination = messengerCase{typ: "telegram", title: "Telegram", demo: "Example Telegram",
	channel: "@muster_alerts", limiter: "10/60"}

func TestTelegramDestinationResource_create(t *testing.T) {
	f := newFakeConfig(t)
	h := fakeHarness(t, "muster_telegram_destination", f)
	_, diags := h.create(destinationCases[1].config)
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPost); w.body["channel_id"] != "@muster_alerts" || w.body["team_id"] != nil {
		t.Fatalf("create %v", w.body)
	}
}

// TestAccTelegramDestination_basic: see testMessengerDestination; everyone in the chat is refused at the entry's
// target.
func TestAccTelegramDestination_basic(t *testing.T) {
	testMessengerDestination(t, telegramDestination)
}

// TestAccTelegramDestination_import: see testMessengerDestinationImport.
func TestAccTelegramDestination_import(t *testing.T) {
	testMessengerDestinationImport(t, telegramDestination)
}
