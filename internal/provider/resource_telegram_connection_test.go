// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
)

func TestTelegramConnectionResource(t *testing.T) {
	f := newFakeMuster(t)
	h := fakeHarness(t, "muster_telegram_connection", f)
	state, diags := h.create(map[string]any{"name": "tg", "bot_token": "1:t", "bot_api_base_url": "http://bot.example.org/",
		"update_mode": "webhook"})
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPost); w.body["bot_api_base_url"] != "http://bot.example.org/" ||
		w.body["update_mode"] != "webhook" {
		t.Fatalf("create %v", w.body)
	}
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) {
		o["bot_api_base_url"] = "http://bot.example.org"
		o["update_mode"] = "long_polling"
	})
	state, diags = h.read(state)
	mustOK(t, diags)
	if stringAt(t, state, path.Root("bot_api_base_url")).ValueString() != "http://bot.example.org/" ||
		stringAt(t, state, path.Root("update_mode")).ValueString() != "long_polling" {
		t.Fatalf("state %v", state.Raw)
	}
}

// The acceptance tests, against muster dev, on the fake Telegram server with the published second bot.

const (
	telegramResource = "muster_telegram_connection.this"
	fakeTelegram     = "http://127.0.0.1:18081"
	telegramTokenB   = "234567:dev-telegram-token-b"
)

func telegramConfig(name, body string) string {
	return telegramConfigAt(name, fakeTelegram, body)
}

// telegramConfigAt is telegramConfig with another Bot API base URL.
func telegramConfigAt(name, url, body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_telegram_connection" "this" {
  name             = %q
  bot_api_base_url = %q
%s
}
`, name, url, body)
}

// fakeTelegramByName is the fake Telegram server by another address than fakeTelegram.
const fakeTelegramByName = "http://localhost:18081"

// TestAccTelegramConnection_basic: a Telegram Connection is created with the sensitive bot_token and proxy.password,
// updated, moved to another Bot API base URL, which sends the bot token again, and returned to the defaults, each
// write marked managed_by terraform (C-33.FR-5, FR-7, FR-10, FR-13).
func TestAccTelegramConnection_basic(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	secrets := fmt.Sprintf(`
  bot_token = %q
  proxy     = { password = "tf-acc-%s" }
`, telegramTokenB, randomString(10))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: telegramConfig(name, secrets),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectSensitiveValue(telegramResource, tfjsonpath.New("bot_token")),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					captureID(telegramResource, &id),
					helperresource.TestCheckResourceAttr(telegramResource, "bot_token", telegramTokenB),
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["type"] != "telegram" || conn["bot_api_base_url"] != fakeTelegram ||
							conn["update_mode"] != "long_polling" || limiterText(conn) != "15/1" ||
							conn["managed_by"] != "terraform" {
							return fmt.Errorf("Connection %v", conn)
						}
						return nil
					}),
					secretsSet(t, c, &id, true, "bot_token", "proxy.password"),
					expectChanges(t, c, &id, 1, "/bot_token", "/proxy/password"),
					noAttributes(telegramResource, "warnings", "bot_username", "destination_count", "health"),
				),
			},
			{
				Config: telegramConfig(name+"-b", secrets+`
  limiter = { limit = 10, per_seconds = 1 }
`),
				Check: helperresource.ComposeTestCheckFunc(
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["name"] != name+"-b" || limiterText(conn) != "10/1" || conn["managed_by"] != "terraform" {
							return fmt.Errorf("Connection %v", conn)
						}
						return nil
					}),
					expectChanges(t, c, &id, 1, "/bot_token", "/proxy/password"),
				),
			},
			{
				// A new Bot API base URL sends the sensitive bot token again.
				Config: telegramConfigAt(name+"-b", fakeTelegramByName, secrets+`
  limiter = { limit = 10, per_seconds = 1 }
`),
				Check: helperresource.ComposeTestCheckFunc(
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["bot_api_base_url"] != fakeTelegramByName {
							return fmt.Errorf("bot_api_base_url %v", conn["bot_api_base_url"])
						}
						return nil
					}),
					expectChanges(t, c, &id, 2, "/bot_token"),
				),
			},
			{
				Config: telegramConfig(name, fmt.Sprintf("  bot_token = %q\n", telegramTokenB)),
				Check: helperresource.ComposeTestCheckFunc(
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if limiterText(conn) != "15/1" || conn["proxy"].(map[string]any)["enabled"] != false {
							return fmt.Errorf("Connection %v after the defaults", conn)
						}
						return nil
					}),
					secretsSet(t, c, &id, false, "proxy.password"),
				),
			},
		},
	})
}

// TestAccTelegramConnection_secretWriteOnly: bot_token_wo and proxy.password_wo never reach the state; the same
// version sends nothing, a new one sends them again (C-33.FR-10).
func TestAccTelegramConnection_secretWriteOnly(t *testing.T) {
	c := accTest(t)
	var id string
	name := "tf-acc-" + randomString(8)
	password := "tf-acc-" + randomString(16)
	config := func(version int) string {
		return telegramConfig(name, fmt.Sprintf(`
  bot_token_wo         = %q
  bot_token_wo_version = %d
  proxy = {
    password_wo         = %q
    password_wo_version = %d
  }
`, telegramTokenB, version, password, version))
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config(1),
				Check: helperresource.ComposeTestCheckFunc(captureID(telegramResource, &id),
					stateLacks(telegramTokenB), stateLacks(password),
					expectChanges(t, c, &id, 1, "/bot_token", "/proxy/password")),
			},
			{
				Config:           config(1),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
				Check:            expectChanges(t, c, &id, 1, "/bot_token", "/proxy/password"),
			},
			{
				Config: config(2),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(telegramTokenB), stateLacks(password),
					expectChanges(t, c, &id, 2, "/bot_token", "/proxy/password")),
			},
		},
	})
}

// TestAccTelegramConnection_import: imported by its public_id, the Connection plans no change but the Secrets that
// the configuration holds (C-33.FR-9, AC-7).
func TestAccTelegramConnection_import(t *testing.T) {
	c := accTest(t)
	var id string
	config := telegramConfig("tf-acc-"+randomString(8), fmt.Sprintf(`
  bot_token   = %q
  update_mode = "long_polling"
`, telegramTokenB))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(telegramResource, &id)},
			{
				Config: config, ResourceName: telegramResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID, ExpectNonEmptyPlan: true,
				ImportPlanChecks: helperresource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(telegramResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: telegramResource, attributes: []string{"bot_token"}},
				}},
			},
			{
				Config: config, ResourceName: telegramResource, ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"bot_token"},
			},
		},
	})
}
