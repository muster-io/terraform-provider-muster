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

func TestSlackConnectionResource(t *testing.T) {
	f := newFakeMuster(t)
	h := fakeHarness(t, "muster_slack_connection", f)
	cfg := map[string]any{"name": "sl", "bot_token": "xoxb-t", "event_mode": "http", "slack_signing_secret": "s",
		"app_token": "xapp-t"}
	state, diags := h.create(cfg)
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPost); w.body["event_mode"] != "http" || w.body["slack_signing_secret"] != "s" ||
		w.body["app_token"] != "xapp-t" {
		t.Fatalf("create %v", w.body)
	}
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) {
		o["app_token_status"] = secretStatus(false)
		o["slack_signing_secret_status"] = secretStatus(false)
	})
	state, diags = h.read(state)
	mustOK(t, diags)
	if !stringAt(t, state, path.Root("app_token")).IsNull() ||
		!stringAt(t, state, path.Root("slack_signing_secret")).IsNull() ||
		stringAt(t, state, path.Root("event_mode")).ValueString() != "http" {
		t.Fatalf("state %v", state.Raw)
	}
}

// The acceptance tests, against muster dev, with the published second Slack app of the fake Slack server.

const (
	slackResource = "muster_slack_connection.this"
	slackBotB     = "xoxb-muster-dev-slack-token-b"
	slackAppB     = "xapp-muster-dev-slack-token-b"
	slackSigningB = "muster-dev-slack-signing-secret-b"
)

func slackConfig(name, body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_slack_connection" "this" {
  name = %q
%s
}
`, name, body)
}

// TestAccSlackConnection_basic: a Slack Connection is created in socket mode with the sensitive bot_token and
// app_token, updated to http with the sensitive slack_signing_secret and proxy.password, and returned to the defaults,
// each write marked managed_by terraform (C-33.FR-5, FR-7, FR-10, FR-13).
func TestAccSlackConnection_basic(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	tokens := fmt.Sprintf(`
  bot_token = %q
  app_token = %q
`, slackBotB, slackAppB)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: slackConfig(name, tokens),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectSensitiveValue(slackResource, tfjsonpath.New("bot_token")),
					plancheck.ExpectSensitiveValue(slackResource, tfjsonpath.New("app_token")),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					captureID(slackResource, &id),
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["type"] != "slack" || conn["event_mode"] != "socket" || limiterText(conn) != "50/60" ||
							conn["managed_by"] != "terraform" {
							return fmt.Errorf("Connection %v", conn)
						}
						return nil
					}),
					secretsSet(t, c, &id, true, "bot_token", "app_token"),
					noAttributes(slackResource, "bot_name", "team_id", "app_id", "socket", "callback_url",
						"usergroups_read"),
				),
			},
			{
				Config: slackConfig(name+"-b", tokens+fmt.Sprintf(`
  event_mode           = "http"
  slack_signing_secret = %q
  limiter              = { limit = 30, per_seconds = 60 }
  proxy                = { password = "tf-acc-%s" }
`, slackSigningB, randomString(10))),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectSensitiveValue(slackResource, tfjsonpath.New("slack_signing_secret")),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["name"] != name+"-b" || conn["event_mode"] != "http" || limiterText(conn) != "30/60" {
							return fmt.Errorf("Connection %v", conn)
						}
						return nil
					}),
					secretsSet(t, c, &id, true, "slack_signing_secret", "proxy.password"),
					expectChanges(t, c, &id, 1, "/bot_token", "/app_token", "/slack_signing_secret", "/proxy/password"),
				),
			},
			{
				Config: slackConfig(name, tokens),
				Check: checkConnection(t, c, &id, func(conn map[string]any) error {
					if conn["event_mode"] != "socket" || limiterText(conn) != "50/60" {
						return fmt.Errorf("Connection %v after the defaults", conn)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccSlackConnection_secretWriteOnly: bot_token_wo, app_token_wo, slack_signing_secret_wo and
// proxy.password_wo never reach the state; the same version sends nothing, a new one sends them again (C-33.FR-10).
func TestAccSlackConnection_secretWriteOnly(t *testing.T) {
	c := accTest(t)
	var id string
	name, password := "tf-acc-"+randomString(8), "tf-acc-"+randomString(16)
	config := func(version int) string {
		return slackConfig(name, fmt.Sprintf(`
  bot_token_wo                    = %[1]q
  bot_token_wo_version            = %[4]d
  app_token_wo                    = %[2]q
  app_token_wo_version            = %[4]d
  slack_signing_secret_wo         = %[3]q
  slack_signing_secret_wo_version = %[4]d
  proxy = {
    password_wo         = %[5]q
    password_wo_version = %[4]d
  }
`, slackBotB, slackAppB, slackSigningB, version, password))
	}
	pointers := []string{"/bot_token", "/app_token", "/slack_signing_secret", "/proxy/password"}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config(1),
				Check: helperresource.ComposeTestCheckFunc(captureID(slackResource, &id), stateLacks(slackBotB),
					stateLacks(slackAppB), stateLacks(slackSigningB), stateLacks(password),
					expectChanges(t, c, &id, 1, pointers...)),
			},
			{
				Config:           config(1),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
				Check:            expectChanges(t, c, &id, 1, pointers...),
			},
			{
				Config: config(2),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(slackBotB), stateLacks(slackAppB),
					stateLacks(slackSigningB), stateLacks(password), expectChanges(t, c, &id, 2, pointers...)),
			},
		},
	})
}

// TestAccSlackConnection_import: imported by its public_id, the Connection plans no change but the Secrets that the
// configuration holds (C-33.FR-9, AC-7).
func TestAccSlackConnection_import(t *testing.T) {
	c := accTest(t)
	var id string
	config := slackConfig("tf-acc-"+randomString(8), fmt.Sprintf(`
  bot_token            = %q
  app_token            = %q
  slack_signing_secret = %q
`, slackBotB, slackAppB, slackSigningB))
	secrets := []string{"bot_token", "app_token", "slack_signing_secret"}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(slackResource, &id)},
			{
				Config: config, ResourceName: slackResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID, ExpectNonEmptyPlan: true,
				ImportPlanChecks: helperresource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(slackResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: slackResource, attributes: secrets},
				}},
			},
			{
				Config: config, ResourceName: slackResource, ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: secrets,
			},
		},
	})
}
