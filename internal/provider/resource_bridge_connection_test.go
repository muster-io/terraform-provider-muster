// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
)

func TestBridgeConnectionResource(t *testing.T) {
	f := newFakeMuster(t)
	h := fakeHarness(t, "muster_bridge_connection", f)
	cfg := map[string]any{"name": "br", "base_url": "http://bridge.example.org", "bot_token": "t",
		"event_delivery": "push", "push_secret": "whsec_x"}
	state, diags := h.create(cfg)
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPost); w.body["event_delivery"] != "push" || w.body["push_secret"] != "whsec_x" {
		t.Fatalf("create %v", w.body)
	}
	if got := stringAt(t, state, path.Root("push_secret")); got.ValueString() != "whsec_x" {
		t.Fatalf("push_secret %s", got)
	}

	// A save in poll, made in Muster, clears the push secret, which a refresh clears in the state.
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) {
		o["event_delivery"] = "poll"
		o["push_secret_status"] = secretStatus(false)
	})
	state, diags = h.read(state)
	mustOK(t, diags)
	if !stringAt(t, state, path.Root("push_secret")).IsNull() ||
		stringAt(t, state, path.Root("event_delivery")).ValueString() != "poll" {
		t.Fatalf("state %v", state.Raw)
	}
	_, diags = h.update(state, cfg)
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); w.body["push_secret"] != "whsec_x" {
		t.Fatalf("update %v", w.body)
	}
}

// TestBridgeConnectionResource_pushSecret: a push secret, either way, needs event_delivery push, which Muster
// requires for it; left out, event_delivery is poll.
func TestBridgeConnectionResource_pushSecret(t *testing.T) {
	h := fakeHarness(t, "muster_bridge_connection", newFakeMuster(t))
	base := map[string]any{"name": "br", "base_url": "http://bridge.example.org", "bot_token": "t"}
	unknown := tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	for _, refused := range []struct {
		cfg  map[string]any
		path string
		want string
	}{
		{map[string]any{"push_secret": "whsec_x"}, "push_secret", `event_delivery is "poll"`},
		{map[string]any{"event_delivery": "poll", "push_secret": "whsec_x"}, "push_secret", "needs event_delivery push"},
		{map[string]any{"event_delivery": "poll", "push_secret_wo": "whsec_x", "push_secret_wo_version": 1},
			"push_secret_wo", "remove push_secret_wo"},
	} {
		errorAt(t, h.validate(withConfig(base, refused.cfg), true), path.Root(refused.path), refused.want)
	}
	for _, accepted := range []map[string]any{
		{"event_delivery": "push", "push_secret": "whsec_x"},
		{"event_delivery": "push", "push_secret_wo": "whsec_x", "push_secret_wo_version": 1},
		{"event_delivery": unknown, "push_secret": "whsec_x"},
		{"event_delivery": "poll", "push_secret": unknown},
		{"event_delivery": "poll"},
		{},
	} {
		mustOK(t, h.validate(withConfig(base, accepted), true))
	}
}

// The acceptance tests, against muster dev, on the fake bridge with the published second bot.

const (
	bridgeResource = "muster_bridge_connection.this"
	fakeBridge     = "http://127.0.0.1:18094"
	bridgeTokenB   = "muster-dev-bridge-token-b"
)

// pushSecret is a push secret in the Standard Webhooks form, with a random key of 32 bytes.
func pushSecret(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return "whsec_" + base64.StdEncoding.EncodeToString(key)
}

func bridgeConfig(name, body string) string {
	return bridgeConfigAt(name, fakeBridge, body)
}

// bridgeConfigAt is bridgeConfig with another base URL.
func bridgeConfigAt(name, url, body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_bridge_connection" "this" {
  name     = %q
  base_url = %q
%s
}
`, name, url, body)
}

// fakeBridgeByName is the fake bridge by another address than fakeBridge.
const fakeBridgeByName = "http://localhost:18094"

// TestAccBridgeConnection_basic: a Bridge Connection is created in poll with the sensitive bot_token, updated to push
// with the sensitive push_secret and proxy.password, moved to another base URL, which sends the bot token again, and
// returned to poll and the defaults, each write marked managed_by terraform (C-33.FR-5, FR-7, FR-10, FR-13).
func TestAccBridgeConnection_basic(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	token := fmt.Sprintf("  bot_token = %q\n", bridgeTokenB)
	push := token + fmt.Sprintf(`
  event_delivery = "push"
  push_secret    = %q
  limiter        = { limit = 20, per_seconds = 2 }
  proxy          = { password = "tf-acc-%s" }
`, pushSecret(t), randomString(10))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: bridgeConfig(name, token),
				Check: helperresource.ComposeTestCheckFunc(
					captureID(bridgeResource, &id),
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["type"] != "bridge" || conn["base_url"] != fakeBridge || conn["event_delivery"] != "poll" ||
							limiterText(conn) != "10/1" || conn["managed_by"] != "terraform" {
							return fmt.Errorf("Connection %v", conn)
						}
						return nil
					}),
					secretsSet(t, c, &id, true, "bot_token"),
					noAttributes(bridgeResource, "info", "roles", "gateway", "callback_url", "warnings", "health"),
				),
			},
			{
				Config: bridgeConfig(name+"-b", push),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectSensitiveValue(bridgeResource, tfjsonpath.New("push_secret")),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["name"] != name+"-b" || conn["event_delivery"] != "push" || limiterText(conn) != "20/2" {
							return fmt.Errorf("Connection %v", conn)
						}
						return nil
					}),
					secretsSet(t, c, &id, true, "push_secret", "proxy.password"),
					expectChanges(t, c, &id, 1, "/bot_token", "/push_secret", "/proxy/password"),
				),
			},
			{
				Config: bridgeConfigAt(name+"-b", fakeBridgeByName, push),
				Check: helperresource.ComposeTestCheckFunc(
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["base_url"] != fakeBridgeByName || conn["event_delivery"] != "push" {
							return fmt.Errorf("Connection %v", conn)
						}
						return nil
					}),
					expectChanges(t, c, &id, 2, "/bot_token"),
					expectChanges(t, c, &id, 1, "/push_secret", "/proxy/password"),
				),
			},
			{
				Config: bridgeConfig(name, token),
				Check: helperresource.ComposeTestCheckFunc(
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["event_delivery"] != "poll" || limiterText(conn) != "10/1" {
							return fmt.Errorf("Connection %v after the defaults", conn)
						}
						return nil
					}),
					secretsSet(t, c, &id, false, "push_secret", "proxy.password"),
				),
			},
		},
	})
}

// TestAccBridgeConnection_pushSecretInPoll: a push secret, either way, without event_delivery push fails validation
// before any request, since Muster takes one only in push.
func TestAccBridgeConnection_pushSecretInPoll(t *testing.T) {
	accTest(t)
	name := "tf-acc-" + randomString(8)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config:      bridgeConfig(name, fmt.Sprintf("  bot_token = %q\n  push_secret = %q\n", bridgeTokenB, pushSecret(t))),
				PlanOnly:    true,
				ExpectError: spaced("A push secret needs event_delivery push"),
			},
			{
				Config: bridgeConfig(name, fmt.Sprintf(`
  bot_token              = %q
  event_delivery         = "poll"
  push_secret_wo         = %q
  push_secret_wo_version = 1
`, bridgeTokenB, pushSecret(t))),
				PlanOnly:    true,
				ExpectError: spaced("A push secret needs event_delivery push"),
			},
		},
	})
}

// TestAccBridgeConnection_secretWriteOnly: bot_token_wo, push_secret_wo and proxy.password_wo never reach the state;
// the same version sends nothing, a new one sends them again (C-33.FR-10).
func TestAccBridgeConnection_secretWriteOnly(t *testing.T) {
	c := accTest(t)
	var id string
	name, secret, password := "tf-acc-"+randomString(8), pushSecret(t), "tf-acc-"+randomString(16)
	config := func(version int) string {
		return bridgeConfig(name, fmt.Sprintf(`
  event_delivery         = "push"
  bot_token_wo           = %q
  bot_token_wo_version   = %d
  push_secret_wo         = %q
  push_secret_wo_version = %d
  proxy = {
    password_wo         = %q
    password_wo_version = %d
  }
`, bridgeTokenB, version, secret, version, password, version))
	}
	pointers := []string{"/bot_token", "/push_secret", "/proxy/password"}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config(1),
				Check: helperresource.ComposeTestCheckFunc(captureID(bridgeResource, &id), stateLacks(bridgeTokenB),
					stateLacks(secret), stateLacks(password), expectChanges(t, c, &id, 1, pointers...)),
			},
			{
				Config:           config(1),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
				Check:            expectChanges(t, c, &id, 1, pointers...),
			},
			{
				Config: config(2),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(bridgeTokenB), stateLacks(secret),
					stateLacks(password), expectChanges(t, c, &id, 2, pointers...)),
			},
		},
	})
}

// TestAccBridgeConnection_secretCleared: with the sensitive push_secret, a push secret cleared through the API, by a
// save in poll, is set again by the next apply with push (C-33.FR-7, FR-10).
func TestAccBridgeConnection_secretCleared(t *testing.T) {
	c := accTest(t)
	var id string
	config := bridgeConfig("tf-acc-"+randomString(8), fmt.Sprintf(`
  bot_token      = %q
  event_delivery = "push"
  push_secret    = %q
`, bridgeTokenB, pushSecret(t)))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: helperresource.ComposeTestCheckFunc(captureID(bridgeResource, &id),
				secretsSet(t, c, &id, true, "push_secret"))},
			{
				PreConfig: func() {
					changeConnection(t, c, id, func(in map[string]any) { in["event_delivery"] = "poll" })
					conn, _ := readConnection(t, c, id)
					if conn["push_secret_status"].(map[string]any)["set"] != false {
						t.Fatal("a save in poll kept the push secret")
					}
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(bridgeResource, plancheck.ResourceActionUpdate),
				}},
				Check: helperresource.ComposeTestCheckFunc(secretsSet(t, c, &id, true, "push_secret"),
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["event_delivery"] != "push" {
							return fmt.Errorf("event_delivery %v", conn["event_delivery"])
						}
						return nil
					})),
			},
		},
	})
}

// TestAccBridgeConnection_import: imported by its public_id, the Connection plans no change but the Secrets that the
// configuration holds (C-33.FR-9, AC-7).
func TestAccBridgeConnection_import(t *testing.T) {
	c := accTest(t)
	var id string
	config := bridgeConfig("tf-acc-"+randomString(8), fmt.Sprintf(`
  bot_token      = %q
  event_delivery = "push"
  push_secret    = %q
`, bridgeTokenB, pushSecret(t)))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(bridgeResource, &id)},
			{
				Config: config, ResourceName: bridgeResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID, ExpectNonEmptyPlan: true,
				ImportPlanChecks: helperresource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(bridgeResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: bridgeResource, attributes: []string{"bot_token", "push_secret"}},
				}},
			},
			{
				Config: config, ResourceName: bridgeResource, ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"bot_token", "push_secret"},
			},
		},
	})
}
