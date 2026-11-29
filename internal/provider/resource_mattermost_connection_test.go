// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// connectionCase is a Connection resource with the smallest configuration that creates it.
type connectionCase struct {
	resource, typ string
	config        map[string]any
	// defaults are the fields of the create body that the configuration leaves out.
	defaults map[string]any
	// secrets are the Secrets of the type beside bot_token.
	secrets []string
}

var connectionCases = []connectionCase{
	{resource: "muster_mattermost_connection", typ: "mattermost",
		config:   map[string]any{"name": "mm", "server_url": "http://mm.example.org", "bot_token": "token"},
		defaults: map[string]any{"limiter": map[string]any{"limit": 5.0, "per_seconds": 1.0}}},
	{resource: "muster_telegram_connection", typ: "telegram",
		config: map[string]any{"name": "tg", "bot_token": "1:token"},
		defaults: map[string]any{"limiter": map[string]any{"limit": 15.0, "per_seconds": 1.0},
			"bot_api_base_url": "https://api.telegram.org", "update_mode": "long_polling"}},
	{resource: "muster_bridge_connection", typ: "bridge",
		config: map[string]any{"name": "br", "base_url": "http://bridge.example.org", "bot_token": "token"},
		defaults: map[string]any{"limiter": map[string]any{"limit": 10.0, "per_seconds": 1.0},
			"event_delivery": "poll"},
		secrets: []string{"push_secret"}},
	{resource: "muster_slack_connection", typ: "slack",
		config: map[string]any{"name": "sl", "bot_token": "xoxb-token", "app_token": "xapp-token"},
		defaults: map[string]any{"limiter": map[string]any{"limit": 50.0, "per_seconds": 60.0},
			"event_mode": "socket"},
		secrets: []string{"app_token", "slack_signing_secret"}},
}

func withConfig(base map[string]any, extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func TestConnectionResources_schema(t *testing.T) {
	for _, tc := range connectionCases {
		h := fakeHarness(t, tc.resource, newFakeMuster(t))
		for _, name := range append([]string{"bot_token"}, tc.secrets...) {
			if a := h.sch.Attributes[name]; a == nil || !a.IsSensitive() || a.IsWriteOnly() ||
				!h.sch.Attributes[name+"_wo"].IsWriteOnly() || h.sch.Attributes[name+"_wo_version"] == nil {
				t.Errorf("%s: %s is not a Secret pair", tc.resource, name)
			}
		}
		proxy := h.sch.Attributes["proxy"].(schema.SingleNestedAttribute)
		if proxy.IsComputed() || !proxy.Attributes["password"].IsSensitive() ||
			!proxy.Attributes["password_wo"].IsWriteOnly() {
			t.Errorf("%s: proxy %+v", tc.resource, proxy)
		}
		if l := h.sch.Attributes["limiter"]; !l.IsOptional() || !l.IsComputed() {
			t.Errorf("%s: limiter has no default", tc.resource)
		}
		for _, name := range []string{"type", "health", "info", "roles", "gateway", "callback_url", "warnings",
			"destination_count", "bot_username", "bot_name", "broken", "managed_by", "created_at"} {
			if _, ok := h.sch.Attributes[name]; ok {
				t.Errorf("%s: %s is an attribute", tc.resource, name)
			}
		}
	}
}

func TestConnectionResources_lifecycle(t *testing.T) {
	for _, tc := range connectionCases {
		t.Run(tc.typ, func(t *testing.T) {
			f := newFakeMuster(t)
			h := fakeHarness(t, tc.resource, f)
			state, diags := h.create(tc.config)
			mustOK(t, diags)
			w := f.lastWrite(http.MethodPost)
			if w.body["type"] != tc.typ || w.body["managed_by"] != "terraform" || w.body["bot_token"] == nil {
				t.Fatalf("create body %v", w.body)
			}
			for k, want := range tc.defaults {
				if fmt.Sprint(w.body[k]) != fmt.Sprint(want) {
					t.Errorf("create body %s: %v, want %v", k, w.body[k], want)
				}
			}
			if got := fmt.Sprint(w.body["proxy"]); got != "map[enabled:false password:<nil> username:<nil>]" {
				t.Errorf("the default proxy is %s", got)
			}
			id := stringAt(t, state, path.Root("id")).ValueString()
			if !strings.HasPrefix(id, "CN") || stringAt(t, state, path.Root("etag")).ValueString() != `"1"` ||
				!attribute[types.Object](t, state, path.Root("proxy")).IsNull() ||
				stringAt(t, state, path.Root("bot_token")).ValueString() != tc.config["bot_token"] {
				t.Fatalf("state %v", state.Raw)
			}

			refreshed, diags := h.read(state)
			mustOK(t, diags)
			if !refreshed.Raw.Equal(state.Raw) {
				t.Fatalf("refreshed %v, created %v", refreshed.Raw, state.Raw)
			}

			state, diags = h.update(state, withConfig(tc.config, map[string]any{"name": "renamed",
				"limiter": map[string]any{"limit": 2, "per_seconds": 3}}))
			mustOK(t, diags)
			w = f.lastWrite(http.MethodPut)
			if w.ifMatch != `"1"` || w.body["name"] != "renamed" || w.body["managed_by"] != "terraform" ||
				fmt.Sprint(w.body["limiter"]) != "map[limit:2 per_seconds:3]" {
				t.Fatalf("update %+v", w)
			}
			if _, sent := w.body["bot_token"]; sent {
				t.Error("an update sent the unchanged bot token")
			}

			// A Connection used by a Destination refuses the delete with Muster's code.
			f.failNext(http.MethodDelete, "/connections/", http.StatusConflict, "in_use", "")
			hasError(t, h.delete(state), "(in_use)")
			mustOK(t, h.delete(state))
			if w := f.lastWrite(http.MethodDelete); w.ifMatch != `"2"` {
				t.Errorf("delete sent If-Match %s", w.ifMatch)
			}
			gone, diags := h.read(state)
			mustOK(t, diags)
			if !gone.Raw.IsNull() {
				t.Fatal("a deleted Connection stayed in the state")
			}
			mustOK(t, h.delete(state))
		})
	}
}

func TestConnectionResources_otherType(t *testing.T) {
	f := newFakeMuster(t)
	bridge, diags := fakeHarness(t, "muster_bridge_connection", f).create(connectionCases[2].config)
	mustOK(t, diags)
	id := stringAt(t, bridge, path.Root("id")).ValueString()
	h := fakeHarness(t, "muster_mattermost_connection", f)
	_, diags = h.importAndRead(id)
	hasError(t, diags, fmt.Sprintf(`Connection %s is not a Mattermost Connection`, id))
	hasError(t, diags, `the type "bridge"`)
	hasError(t, diags, "muster_bridge_connection")
}

func TestConnectionResources_writeOnly(t *testing.T) {
	for _, tc := range connectionCases {
		t.Run(tc.typ, func(t *testing.T) {
			f := newFakeMuster(t)
			h := fakeHarness(t, tc.resource, f)
			cfg := withConfig(tc.config, map[string]any{"bot_token": nil})
			if tc.typ == "bridge" {
				cfg["event_delivery"] = "push"
			}
			version := func(v int) map[string]any {
				out := withConfig(cfg, map[string]any{"bot_token_wo": fmt.Sprintf("token-%d", v),
					"bot_token_wo_version": v})
				for _, s := range tc.secrets {
					out[s] = nil
					out[s+"_wo"], out[s+"_wo_version"] = fmt.Sprintf("%s-%d", s, v), v
				}
				out["proxy"] = map[string]any{"enabled": false, "password_wo": fmt.Sprintf("password-%d", v),
					"password_wo_version": v}
				return out
			}
			state, diags := h.create(version(1))
			mustOK(t, diags)
			w := f.lastWrite(http.MethodPost)
			sent := func(w fakeMusterWrite, want bool) {
				t.Helper()
				for _, s := range append([]string{"bot_token"}, tc.secrets...) {
					if _, ok := w.body[s]; ok != want {
						t.Errorf("%s sent: %v, want %v", s, ok, want)
					}
				}
				if _, ok := lookup(w.body, "proxy", "password"); ok != want {
					t.Errorf("proxy.password sent: %v, want %v", ok, want)
				}
			}
			sent(w, true)
			for _, s := range append([]string{"bot_token"}, tc.secrets...) {
				if !stringAt(t, state, path.Root(s+"_wo")).IsNull() || !stringAt(t, state, path.Root(s)).IsNull() {
					t.Errorf("%s in the state", s)
				}
			}

			// The same version with another value sends nothing; a new version sends the value again.
			same := version(1)
			same["bot_token_wo"] = "token-other"
			state, diags = h.update(state, withConfig(same, map[string]any{"name": "renamed"}))
			mustOK(t, diags)
			sent(f.lastWrite(http.MethodPut), false)
			_, diags = h.update(state, version(2))
			mustOK(t, diags)
			w = f.lastWrite(http.MethodPut)
			sent(w, true)
			if w.body["bot_token"] != "token-2" {
				t.Errorf("bot_token %v", w.body["bot_token"])
			}
		})
	}
}

// TestConnectionResources_addressChange: Muster sends a stored bot token only to the address it was entered for, so
// an update that changes the address sends the configured token again, the write-only one whatever its version.
func TestConnectionResources_addressChange(t *testing.T) {
	addresses := map[string]string{"mattermost": "server_url", "telegram": "bot_api_base_url", "bridge": "base_url"}
	for _, tc := range connectionCases {
		attr, ok := addresses[tc.typ]
		if !ok {
			continue
		}
		t.Run(tc.typ, func(t *testing.T) {
			f := newFakeMuster(t)
			h := fakeHarness(t, tc.resource, f)
			base := withConfig(tc.config, map[string]any{attr: "http://one.example.org"})
			botToken := func() (any, bool) {
				v, ok := f.lastWrite(http.MethodPut).body["bot_token"]
				return v, ok
			}

			state, diags := h.create(base)
			mustOK(t, diags)
			state, diags = h.update(state, withConfig(base, map[string]any{"name": "renamed"}))
			mustOK(t, diags)
			if _, sent := botToken(); sent {
				t.Error("an update that keeps the address sent the bot token again")
			}
			// Muster compares a Mattermost server URL as sent, so a trailing slash is a new address too.
			for _, address := range []string{"http://one.example.org/", "http://two.example.org"} {
				state, diags = h.update(state, withConfig(base, map[string]any{attr: address}))
				mustOK(t, diags)
				if got, _ := botToken(); got != tc.config["bot_token"] {
					t.Errorf("the address %s sent the bot token %v", address, got)
				}
			}

			writeOnly := withConfig(base, map[string]any{"bot_token": nil, "bot_token_wo": "wo-token",
				"bot_token_wo_version": 1})
			state, diags = h.create(writeOnly)
			mustOK(t, diags)
			state, diags = h.update(state, withConfig(writeOnly, map[string]any{attr: "http://two.example.org"}))
			mustOK(t, diags)
			if got, _ := botToken(); got != "wo-token" {
				t.Errorf("a new address sent the write-only bot token %v", got)
			}
			// Without the token in the configuration nothing is sent, and Muster's refusal stands.
			_, diags = h.update(state, withConfig(writeOnly, map[string]any{attr: "http://three.example.org",
				"bot_token_wo": nil}))
			mustOK(t, diags)
			if _, sent := botToken(); sent {
				t.Error("a bot token that the configuration does not hold was sent")
			}
		})
	}
}

func TestConnectionResources_validate(t *testing.T) {
	for _, tc := range connectionCases {
		h := fakeHarness(t, tc.resource, newFakeMuster(t))
		cfg := withConfig(tc.config, map[string]any{"bot_token": nil, "bot_token_wo": "t", "bot_token_wo_version": 1,
			"proxy": map[string]any{"password_wo": "p"}})
		if tc.typ == "bridge" {
			cfg["event_delivery"] = "push"
		}
		paths := []path.Path{path.Root("bot_token_wo"), path.Root("proxy").AtName("password_wo")}
		for _, s := range tc.secrets {
			cfg[s] = nil
			cfg[s+"_wo"] = "s"
			paths = append(paths, path.Root(s+"_wo"))
		}
		mustOK(t, h.validate(cfg, true))
		diags := h.validate(cfg, false)
		for _, p := range paths {
			errorAt(t, diags, p, "needs Terraform 1.11 or OpenTofu 1.11")
		}
	}
}

func TestConnectionResource_proxy(t *testing.T) {
	f := newFakeMuster(t)
	h := fakeHarness(t, "muster_mattermost_connection", f)
	base := connectionCases[0].config
	state, diags := h.create(withConfig(base, map[string]any{"proxy": map[string]any{"enabled": true,
		"type": "http", "address": "proxy.example.org:3128", "username": "u", "password": "p"}}))
	mustOK(t, diags)
	if got := fmt.Sprint(f.lastWrite(http.MethodPost).body["proxy"]); got !=
		"map[address:proxy.example.org:3128 enabled:true password:p type:http username:u]" {
		t.Fatalf("proxy %s", got)
	}
	if got := stringAt(t, state, path.Root("proxy").AtName("password")); got.ValueString() != "p" {
		t.Fatalf("proxy password %s", got)
	}
	id := stringAt(t, state, path.Root("id")).ValueString()

	// A password cleared in Muster is cleared in the state by a refresh, so that the next apply sets it again.
	f.change(id, func(o map[string]any) {
		o["proxy"].(map[string]any)["password_status"] = secretStatus(false)
	})
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("proxy").AtName("password")); !got.IsNull() {
		t.Fatalf("proxy password %s after it was cleared", got)
	}

	// An empty username is stored as none and stays empty in the state.
	state, diags = h.update(state, withConfig(base, map[string]any{"proxy": map[string]any{"enabled": false,
		"username": "", "password": "p"}}))
	mustOK(t, diags)
	f.change(id, func(o map[string]any) { o["proxy"].(map[string]any)["username"] = nil })
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("proxy").AtName("username")); got.IsNull() || got.ValueString() != "" {
		t.Fatalf("username %s", got)
	}

	// Left out, the proxy is the default: disabled, without a username and a password.
	state, diags = h.update(state, base)
	mustOK(t, diags)
	if got := fmt.Sprint(f.lastWrite(http.MethodPut).body["proxy"]); got !=
		"map[enabled:false password:<nil> username:<nil>]" {
		t.Fatalf("proxy %s", got)
	}
	if !attribute[types.Object](t, state, path.Root("proxy")).IsNull() {
		t.Fatal("a default proxy is in the state")
	}

	// A proxy enabled in Muster shows in the state of a configuration without one.
	f.change(id, func(o map[string]any) { o["proxy"].(map[string]any)["enabled"] = true })
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := attribute[types.Bool](t, state, path.Root("proxy").AtName("enabled")); !got.ValueBool() {
		t.Fatalf("proxy %s", attribute[types.Object](t, state, path.Root("proxy")))
	}
}

func TestConnectionResource_urlAndErrors(t *testing.T) {
	f := newFakeMuster(t)
	h := fakeHarness(t, "muster_mattermost_connection", f)
	cfg := withConfig(connectionCases[0].config, map[string]any{"server_url": "http://mm.example.org/"})
	state, diags := h.create(cfg)
	mustOK(t, diags)
	id := stringAt(t, state, path.Root("id")).ValueString()
	f.change(id, func(o map[string]any) { o["server_url"] = "http://mm.example.org" })
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("server_url")); got.ValueString() != "http://mm.example.org/" {
		t.Errorf("server_url %s", got)
	}
	f.change(id, func(o map[string]any) { o["server_url"] = "http://other.example.org" })
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("server_url")); got.ValueString() != "http://other.example.org" {
		t.Errorf("server_url %s", got)
	}

	// A write with the stale ETag of the state is the error of C-33.FR-8.
	f.change(id, func(o map[string]any) { o["name"] = "changed by hand" })
	_, diags = h.update(state, cfg)
	hasError(t, diags, `Mattermost Connection "mm" changed in Muster since Terraform last read it`)

	f.failNext(http.MethodPost, "/connections", http.StatusUnprocessableEntity, "validation_failed",
		"/proxy/address")
	_, diags = h.create(withConfig(cfg, map[string]any{"proxy": map[string]any{"enabled": true, "address": "x"}}))
	errorAt(t, diags, path.Root("proxy").AtName("address"), "invalid_format")
	f.failNext(http.MethodGet, "/connections/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Mattermost Connection "mm"`)
	f.failNext(http.MethodDelete, "/connections/", http.StatusForbidden, "forbidden", "")
	hasError(t, h.delete(state), `Cannot delete Mattermost Connection "mm"`)
}

func TestConnectionResources_notConfigured(t *testing.T) {
	for _, name := range []string{"muster_integration", "muster_integration_token", "muster_mattermost_connection",
		"muster_telegram_connection", "muster_bridge_connection", "muster_slack_connection"} {
		r := resourceNamed(t, name)
		schemaResp := &resource.SchemaResponse{}
		r.Schema(t.Context(), resource.SchemaRequest{}, schemaResp)
		typ := schemaResp.Schema.Type().TerraformType(t.Context())
		state := tfsdk.State{Schema: schemaResp.Schema, Raw: tfValue(t, typ, map[string]any{})}
		plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: state.Raw}
		config := tfsdk.Config{Schema: schemaResp.Schema, Raw: state.Raw}
		readResp := &resource.ReadResponse{State: state}
		r.Read(t.Context(), resource.ReadRequest{State: state}, readResp)
		hasError(t, readResp.Diagnostics, "Provider not configured")
		createResp := &resource.CreateResponse{State: state}
		r.Create(t.Context(), resource.CreateRequest{Plan: plan, Config: config}, createResp)
		hasError(t, createResp.Diagnostics, "Provider not configured")
		deleteResp := &resource.DeleteResponse{State: state}
		r.Delete(t.Context(), resource.DeleteRequest{State: state}, deleteResp)
		hasError(t, deleteResp.Diagnostics, "Provider not configured")
		if name != "muster_integration_token" {
			updateResp := &resource.UpdateResponse{State: state}
			r.Update(t.Context(), resource.UpdateRequest{Plan: plan, Config: config, State: state}, updateResp)
			hasError(t, updateResp.Diagnostics, "Provider not configured")
		}
		if name == "muster_integration" {
			importResp := &resource.ImportStateResponse{State: state}
			r.(resource.ResourceWithImportState).ImportState(t.Context(), resource.ImportStateRequest{ID: "NT1"},
				importResp)
			hasError(t, importResp.Diagnostics, "Provider not configured")
		}
	}
}

// The acceptance tests, against muster dev, on the second fake Mattermost server with the published second bot.

const (
	mattermostResource = "muster_mattermost_connection.this"
	secondMattermost   = "http://127.0.0.1:18066"
	mattermostTokenB   = "muster-dev-mattermost-token-b"
	mattermostBotB     = "muster-dev-bot-b"
	fakeHTTPProxy      = "127.0.0.1:18091"
)

func readConnection(t *testing.T, c *client.Client, id string) (map[string]any, string) {
	t.Helper()
	resp, err := c.GetConnectionWithResponse(cleanupContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatal(err)
	}
	return out, client.ETag(resp.HTTPResponse)
}

// changeConnection changes a Connection behind Terraform's back: change edits the request body that writes the read
// back, which keeps its Secrets and its mark.
func changeConnection(t *testing.T, c *client.Client, id string, change func(in map[string]any)) {
	t.Helper()
	read, etag := readConnection(t, c, id)
	in := map[string]any{}
	for _, k := range []string{"type", "name", "limiter", "server_url", "bot_api_base_url", "update_mode", "base_url",
		"event_delivery", "event_mode"} {
		if v, ok := read[k]; ok {
			in[k] = v
		}
	}
	proxy := map[string]any{}
	for k, v := range read["proxy"].(map[string]any) {
		if k != "password_status" && v != nil {
			proxy[k] = v
		}
	}
	in["proxy"] = proxy
	change(in)
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var body gen.ConnectionInput
	if err := body.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	resp, err := c.UpdateConnectionWithResponse(cleanupContext(), id, &gen.UpdateConnectionParams{IfMatch: etag}, body)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

func checkConnection(t *testing.T, c *client.Client, id *string, check func(conn map[string]any) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		conn, _ := readConnection(t, c, *id)
		return check(conn)
	}
}

// connectionGone is the CheckDestroy of the tests that keep the Connection's id in id.
func connectionGone(_ *testing.T, c *client.Client, id *string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if *id == "" {
			return nil
		}
		resp, err := c.GetConnectionWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Connection %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return nil
	}
}

// connectionSecretChanges counts the Audit log entries of the Connection id whose diff shows that the Secret at
// pointer changed.
func connectionSecretChanges(t *testing.T, c *client.Client, id, pointer string) int {
	t.Helper()
	count := 0
	resourceType := "connection"
	var cursor *string
	for {
		limit := 500
		resp, err := c.ListAuditLogWithResponse(cleanupContext(), &gen.ListAuditLogParams{ResourceType: &resourceType,
			ResourceId: &id, Limit: &limit, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		checkResponse(t, resp.HTTPResponse, resp.Body)
		for _, entry := range resp.JSON200.Items {
			if entry.Diff == nil {
				continue
			}
			for _, d := range *entry.Diff {
				if d.Pointer == pointer && d.SecretChanged != nil && *d.SecretChanged {
					count++
				}
			}
		}
		next := resp.JSON200.NextCursor
		if !next.IsSpecified() || next.IsNull() || next.MustGet() == "" {
			return count
		}
		cursor = new(next.MustGet())
	}
}

// expectChanges checks that the Audit log of the Connection *id has want changes of each Secret at pointers.
func expectChanges(t *testing.T, c *client.Client, id *string, want int, pointers ...string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		for _, p := range pointers {
			if got := connectionSecretChanges(t, c, *id, p); got != want {
				return fmt.Errorf("the Audit log of the Connection has %d changes of %s, want %d", got, p, want)
			}
		}
		return nil
	}
}

// secretsSet checks the *_status of the Secrets of the Connection *id: set at names, or at proxy.password_status.
func secretsSet(t *testing.T, c *client.Client, id *string, set bool, names ...string) helperresource.TestCheckFunc {
	return checkConnection(t, c, id, func(conn map[string]any) error {
		for _, name := range names {
			var status any
			if name == "proxy.password" {
				status = conn["proxy"].(map[string]any)["password_status"]
			} else {
				status = conn[name+"_status"]
			}
			if got := status.(map[string]any)["set"]; got != set {
				return fmt.Errorf("%s set %v, want %v", name, got, set)
			}
		}
		return nil
	})
}

// checkBotB runs the Connection check of *id and checks that it passes as the second bot of the fake Mattermost
// server, with its token, or as the first, with another token.
func checkBotB(t *testing.T, c *client.Client, id *string, same bool) helperresource.TestCheckFunc {
	const bot = mattermostBotB
	return func(*terraform.State) error {
		resp, err := c.CheckConnectionWithResponse(cleanupContext(), *id, gen.ConnectionCheckRequest{})
		if err != nil {
			return err
		}
		checkResponse(t, resp.HTTPResponse, resp.Body)
		name := ""
		if n := resp.JSON200.BotName; n.IsSpecified() && !n.IsNull() {
			name = n.MustGet()
		}
		if !resp.JSON200.Ok || (name == bot) != same {
			return fmt.Errorf("the Connection check passed %v as the bot %q", resp.JSON200.Ok, name)
		}
		return nil
	}
}

func limiterText(conn map[string]any) string {
	l, _ := conn["limiter"].(map[string]any)
	return fmt.Sprintf("%v/%v", l["limit"], l["per_seconds"])
}

func proxyText(conn map[string]any) string {
	p, _ := conn["proxy"].(map[string]any)
	return fmt.Sprintf("enabled=%v type=%v address=%v username=%v", p["enabled"], p["type"], p["address"],
		p["username"])
}

func mattermostConfig(name, body string) string {
	return mattermostConfigAt(name, secondMattermost, body)
}

// mattermostConfigAt is mattermostConfig with another server URL, such as the second fake Mattermost server by the
// name localhost.
func mattermostConfigAt(name, url, body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_mattermost_connection" "this" {
  name       = %q
  server_url = %q
%s
}
`, name, url, body)
}

// secondMattermostByName is the second fake Mattermost server by another address than secondMattermost.
const secondMattermostByName = "http://localhost:18066"

// connectionByName is the id of the Connection named name in muster dev, such as the demo "Example Gateway".
func connectionByName(t *testing.T, c *client.Client, name string) string {
	t.Helper()
	limit := 500
	resp, err := c.ListConnectionsWithResponse(t.Context(), &gen.ListConnectionsParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var page struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &page); err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.Name == name {
			return item.ID
		}
	}
	t.Fatalf("no Connection %q", name)
	return ""
}

// TestAccMattermostConnection_basic: a Mattermost Connection is created, updated with its limiter and proxy, moved to
// another server URL, which sends the sensitive bot token again, and returns to the defaults, each write marked
// managed_by terraform; the Connection check passes with its bot token (C-33.FR-5, FR-7, FR-13).
func TestAccMattermostConnection_basic(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	token := fmt.Sprintf("  bot_token = %q\n", mattermostTokenB)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: mattermostConfig(name, token),
				Check: helperresource.ComposeTestCheckFunc(
					captureID(mattermostResource, &id),
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["type"] != "mattermost" || conn["name"] != name || conn["server_url"] != secondMattermost ||
							limiterText(conn) != "5/1" || conn["managed_by"] != "terraform" ||
							conn["proxy"].(map[string]any)["enabled"] != false {
							return fmt.Errorf("Connection %v", conn)
						}
						return nil
					}),
					secretsSet(t, c, &id, true, "bot_token"),
					checkBotB(t, c, &id, true),
					noAttributes(mattermostResource, "type", "health", "callback_url", "bot_username",
						"destination_count", "groups_read", "managed_by"),
				),
			},
			{
				Config: mattermostConfig(name+"-b", token+fmt.Sprintf(`
  limiter = { limit = 3, per_seconds = 2 }
  proxy   = { enabled = true, type = "http", address = %q, username = "tf-acc" }
`, fakeHTTPProxy)),
				Check: checkConnection(t, c, &id, func(conn map[string]any) error {
					if conn["name"] != name+"-b" || limiterText(conn) != "3/2" || proxyText(conn) !=
						"enabled=true type=http address="+fakeHTTPProxy+" username=tf-acc" ||
						conn["managed_by"] != "terraform" {
						return fmt.Errorf("Connection %v", conn)
					}
					return nil
				}),
			},
			{
				Config: mattermostConfigAt(name, secondMattermostByName, token),
				Check: helperresource.ComposeTestCheckFunc(
					checkConnection(t, c, &id, func(conn map[string]any) error {
						if conn["server_url"] != secondMattermostByName {
							return fmt.Errorf("server_url %v", conn["server_url"])
						}
						return nil
					}),
					expectChanges(t, c, &id, 2, "/bot_token"),
					checkBotB(t, c, &id, true),
				),
			},
			{
				Config: mattermostConfig(name, token),
				Check: checkConnection(t, c, &id, func(conn map[string]any) error {
					p := conn["proxy"].(map[string]any)
					if limiterText(conn) != "5/1" || p["enabled"] != false || p["username"] != nil {
						return fmt.Errorf("Connection %v after the defaults", conn)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccMattermostConnection_secretSensitive: bot_token and proxy.password stay in the state, hidden in the plan,
// and are sent once (C-33.FR-10, AC-8).
func TestAccMattermostConnection_secretSensitive(t *testing.T) {
	c := accTest(t)
	var id string
	config := mattermostConfig("tf-acc-"+randomString(8), fmt.Sprintf(`
  bot_token = %q
  proxy     = { password = "tf-acc-%s" }
`, mattermostTokenB, randomString(10)))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectSensitiveValue(mattermostResource, tfjsonpath.New("bot_token")),
					plancheck.ExpectSensitiveValue(mattermostResource, tfjsonpath.New("proxy").AtMapKey("password")),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					captureID(mattermostResource, &id),
					helperresource.TestCheckResourceAttr(mattermostResource, "bot_token", mattermostTokenB),
					expectChanges(t, c, &id, 1, "/bot_token", "/proxy/password"),
				),
			},
			{Config: config, Check: expectChanges(t, c, &id, 1, "/bot_token", "/proxy/password")},
		},
	})
}

// TestAccMattermostConnection_secretWriteOnly: bot_token_wo never reaches the state; raising its version records the
// change in the Audit log and the Connection check passes as the new token's bot; an apply without raising it sends
// nothing, even with another value (C-33.FR-10, AC-8).
func TestAccMattermostConnection_secretWriteOnly(t *testing.T) {
	c := accTest(t)
	var id string
	name, first := "tf-acc-"+randomString(8), "tf-acc-"+randomString(16)
	body := func(token string, version int) string {
		return fmt.Sprintf(`
  bot_token_wo         = %q
  bot_token_wo_version = %d
  proxy = {
    password_wo         = "%s-proxy"
    password_wo_version = 1
  }
`, token, version, first)
	}
	config := func(token string, version int) string {
		return mattermostConfig(name, body(token, version))
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config(first, 1),
				Check: helperresource.ComposeTestCheckFunc(captureID(mattermostResource, &id), stateLacks(first),
					expectChanges(t, c, &id, 1, "/bot_token", "/proxy/password"),
					checkBotB(t, c, &id, false)),
			},
			{
				Config: config(mattermostTokenB, 1),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				Check: helperresource.ComposeTestCheckFunc(expectChanges(t, c, &id, 1, "/bot_token", "/proxy/password"),
					checkBotB(t, c, &id, false)),
			},
			{
				Config: config(mattermostTokenB, 2),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(mattermostTokenB), stateLacks(first),
					expectChanges(t, c, &id, 2, "/bot_token"), expectChanges(t, c, &id, 1, "/proxy/password"),
					checkBotB(t, c, &id, true)),
			},
			{
				// A new server URL sends the write-only token of the configuration again, without a new version.
				Config: mattermostConfigAt(name, secondMattermostByName, body(mattermostTokenB, 2)),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(mattermostTokenB),
					expectChanges(t, c, &id, 3, "/bot_token"), expectChanges(t, c, &id, 1, "/proxy/password"),
					checkBotB(t, c, &id, true)),
			},
		},
	})
}

// TestAccMattermostConnection_secretBoth: setting a Secret both ways fails validation (C-33.FR-10, AC-8).
func TestAccMattermostConnection_secretBoth(t *testing.T) {
	accTest(t)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{{
			Config: mattermostConfig("tf-acc-both", `
  bot_token            = "a"
  bot_token_wo         = "b"
  bot_token_wo_version = 1
`),
			PlanOnly:    true,
			ExpectError: spaced("Conflicting Secret attributes"),
		}},
	})
}

// TestAccMattermostConnection_secretCleared: with the sensitive proxy.password, a password cleared through the API is
// set again by the next apply (C-33.FR-10, AC-8). The API cannot clear a bot token, which it only replaces.
func TestAccMattermostConnection_secretCleared(t *testing.T) {
	c := accTest(t)
	var id string
	config := mattermostConfig("tf-acc-"+randomString(8), fmt.Sprintf(`
  bot_token = %q
  proxy     = { password = "tf-acc-%s" }
`, mattermostTokenB, randomString(10)))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: helperresource.ComposeTestCheckFunc(captureID(mattermostResource, &id),
				secretsSet(t, c, &id, true, "proxy.password"))},
			{
				PreConfig: func() {
					changeConnection(t, c, id, func(in map[string]any) {
						in["proxy"].(map[string]any)["password"] = nil
					})
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(mattermostResource, plancheck.ResourceActionUpdate),
				}},
				Check: secretsSet(t, c, &id, true, "proxy.password"),
			},
		},
	})
}

// TestAccMattermostConnection_drift: a proxy enabled, a limiter and a name changed through the API show in the next
// plan of a configuration that leaves the proxy and the limiter out, and the apply undoes them (C-33.FR-7, AC-5).
func TestAccMattermostConnection_drift(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	config := mattermostConfig(name, fmt.Sprintf("  bot_token = %q\n", mattermostTokenB))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(mattermostResource, &id)},
			{
				PreConfig: func() {
					changeConnection(t, c, id, func(in map[string]any) {
						in["name"] = name + "-by-hand"
						in["limiter"] = map[string]any{"limit": 7, "per_seconds": 1}
						in["proxy"] = map[string]any{"enabled": true, "type": "http", "address": fakeHTTPProxy}
					})
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(mattermostResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue(mattermostResource, tfjsonpath.New("proxy"), knownvalue.Null()),
					plancheck.ExpectKnownValue(mattermostResource, tfjsonpath.New("name"), knownvalue.StringExact(name)),
					plancheck.ExpectKnownValue(mattermostResource, tfjsonpath.New("limiter"),
						knownvalue.ObjectExact(map[string]knownvalue.Check{"limit": knownvalue.Int64Exact(5),
							"per_seconds": knownvalue.Int64Exact(1)})),
				}},
				Check: checkConnection(t, c, &id, func(conn map[string]any) error {
					if conn["name"] != name || limiterText(conn) != "5/1" ||
						conn["proxy"].(map[string]any)["enabled"] != false {
						return fmt.Errorf("Connection %v after the apply", conn)
					}
					return nil
				}),
			},
		},
	})
}

// proxyOnlyPassword is the plan check of an import whose proxy differs from the state only in its password.
type proxyOnlyPassword struct {
	address string
}

func (c proxyOnlyPassword) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	for _, rc := range req.Plan.ResourceChanges {
		if rc.Address != c.address {
			continue
		}
		before, _ := rc.Change.Before.(map[string]any)
		after, _ := rc.Change.After.(map[string]any)
		b, _ := before["proxy"].(map[string]any)
		a, _ := after["proxy"].(map[string]any)
		for k := range a {
			if k != "password" && fmt.Sprint(a[k]) != fmt.Sprint(b[k]) {
				resp.Error = fmt.Errorf("%s: proxy.%s changes from %v to %v", c.address, k, b[k], a[k])
				return
			}
		}
		return
	}
	resp.Error = fmt.Errorf("no planned change of %s", c.address)
}

// TestAccMattermostConnection_import: imported by its public_id, the Connection plans no change but the Secrets that
// the configuration holds; the id of a Connection of another type fails the import, naming its type (C-33.FR-9,
// AC-7).
func TestAccMattermostConnection_import(t *testing.T) {
	c := accTest(t)
	gateway := connectionByName(t, c, "Example Gateway")
	var id string
	config := mattermostConfig("tf-acc-"+randomString(8), fmt.Sprintf(`
  bot_token = %q
  limiter   = { limit = 4, per_seconds = 1 }
  proxy     = { username = "tf-acc", password = "tf-acc-%s" }
`, mattermostTokenB, randomString(10)))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(mattermostResource, &id)},
			{
				Config: config, ResourceName: mattermostResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID, ExpectNonEmptyPlan: true,
				ImportPlanChecks: helperresource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(mattermostResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: mattermostResource, attributes: []string{"bot_token", "proxy"}},
					proxyOnlyPassword{address: mattermostResource},
				}},
			},
			{
				Config: config, ResourceName: mattermostResource, ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"bot_token", "proxy.password"},
			},
			{
				Config: config, ResourceName: mattermostResource, ImportState: true, ImportStateId: gateway,
				ExpectError: regexp.MustCompile(`(?s)is not a Mattermost Connection.*"bridge".*muster_bridge_connection`),
			},
		},
	})
}

// createMattermostDestination creates a Destination through the API that uses the Connection id, and deletes it when
// the test ends.
func createMattermostDestination(t *testing.T, c *client.Client, connection string) string {
	t.Helper()
	in := gen.MattermostDestinationInput{Type: "mattermost", Name: "tf-acc-" + randomString(8),
		ConnectionId: connection, TeamId: "team-dev", ChannelId: "ch-alerts",
		Limiter: gen.Limiter{Limit: 5, PerSeconds: 1}}
	var body gen.DestinationInput
	if err := body.FromMattermostDestinationInput(in); err != nil {
		t.Fatal(err)
	}
	resp, err := c.CreateDestinationWithResponse(cleanupContext(), body)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var created struct {
		Destination struct {
			ID string `json:"id"`
		} `json:"destination"`
	}
	if err := json.Unmarshal(resp.Body, &created); err != nil {
		t.Fatal(err)
	}
	id := created.Destination.ID
	if id == "" {
		t.Fatal("the created Destination has no id")
	}
	t.Cleanup(func() { deleteDestination(t, c, id) })
	return id
}

// deleteDestination deletes the Destination id through the API and returns Muster's status: 204, or 404 when it is
// deleted already.
func deleteDestination(t *testing.T, c *client.Client, id string) int {
	t.Helper()
	resp, err := c.DeleteDestinationWithResponse(cleanupContext(), id, &gen.DeleteDestinationParams{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode() != http.StatusNotFound {
		checkResponse(t, resp.HTTPResponse, resp.Body)
	}
	return resp.StatusCode()
}

// TestAccMattermostConnection_inUse: a Connection used by a Destination made through the API refuses terraform
// destroy with a diagnostic carrying Muster's code in_use; once the Destination is gone, the destroy succeeds
// (C-33.FR-17, AC-13).
func TestAccMattermostConnection_inUse(t *testing.T) {
	c := accTest(t)
	var id, destination string
	config := mattermostConfig("tf-acc-"+randomString(8), fmt.Sprintf("  bot_token = %q\n", mattermostTokenB))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: config,
				Check: helperresource.ComposeTestCheckFunc(captureID(mattermostResource, &id),
					func(*terraform.State) error {
						destination = createMattermostDestination(t, c, id)
						return nil
					}),
			},
			{
				Config:      config,
				Destroy:     true,
				ExpectError: regexp.MustCompile(`(?s)Cannot delete Mattermost Connection.*Muster answered 409.*\(in_use\)`),
			},
			{
				PreConfig: func() {
					if status := deleteDestination(t, c, destination); status != http.StatusNoContent {
						t.Fatalf("deleting the Destination answered %d", status)
					}
				},
				Config: config,
				Check: checkConnection(t, c, &id, func(conn map[string]any) error {
					if conn["destination_count"] != 0.0 {
						return fmt.Errorf("destination_count %v", conn["destination_count"])
					}
					return nil
				}),
			},
		},
	})
}

// TestAccMattermostConnection_oldCLI runs only in the job old-cli, on Terraform 1.10 and OpenTofu 1.10: bot_token_wo
// fails validation naming Terraform 1.11 and OpenTofu 1.11, and the same configuration with bot_token applies
// (C-33.FR-10, AC-8).
func TestAccMattermostConnection_oldCLI(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: mattermostConfig(name, fmt.Sprintf(`
  bot_token_wo         = %q
  bot_token_wo_version = 1
`, mattermostTokenB)),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)needs Terraform 1.11 or OpenTofu 1.11`),
			},
			{
				Config: mattermostConfig(name, fmt.Sprintf("  bot_token = %q\n", mattermostTokenB)),
				Check: helperresource.ComposeTestCheckFunc(captureID(mattermostResource, &id),
					secretsSet(t, c, &id, true, "bot_token")),
			},
		},
	})
}
