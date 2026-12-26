// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
)

func profileServer(t *testing.T, mux *http.ServeMux) *fakeMuster {
	t.Helper()
	f := &fakeMuster{t: t}
	mux.HandleFunc("GET /api/v1/system-status", func(w http.ResponseWriter, _ *http.Request) {
		fakeJSON(w, http.StatusOK, "", map[string]any{"version": "0.2.0"})
	})
	mux.HandleFunc("GET /api/v1/message-profile-upgrade", func(w http.ResponseWriter, _ *http.Request) {
		fakeJSON(w, http.StatusOK, "", map[string]any{"phase": "active"})
	})
	f.srv = httptest.NewServer(f.failing(mux))
	t.Cleanup(f.srv.Close)
	return f
}

func TestMessageProfileBuiltinByKey(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/message-profiles", func(w http.ResponseWriter, r *http.Request) {
		var item map[string]any
		var cursor any
		switch r.URL.Query().Get("cursor") {
		case "":
			item = map[string]any{"id": "MP0", "name": "Compact", "system_key": nil}
			cursor = "next"
		case "next":
			item = map[string]any{"id": "MP1", "name": "Short", "system_key": "compact"}
			cursor = "last"
		case "last":
			item = map[string]any{"id": "MP2", "name": "Long", "system_key": "detailed"}
		default:
			t.Error("unexpected cursor")
		}
		fakeJSON(w, http.StatusOK, "", map[string]any{"items": []any{item}, "next_cursor": cursor})
	})
	f := profileServer(t, mux)
	d := newDataHarness(t, "muster_message_profile_builtin", f.client())
	for key, id := range map[string]string{"compact": "MP1", "detailed": "MP2"} {
		s, diags := d.read(map[string]any{"system_key": key})
		mustOK(t, diags)
		if got := stringAt(t, s, path.Root("id")).ValueString(); got != id {
			t.Errorf("%s: %s", key, got)
		}
	}
	_, diags := d.read(map[string]any{"system_key": "Compact"})
	errorAt(t, diags, path.Root("system_key"), "no built-in Message profile")
	f.failNext(http.MethodGet, "/message-profiles", http.StatusForbidden, "forbidden", "")
	_, diags = d.read(map[string]any{"system_key": "compact"})
	hasError(t, diags, "403")
}

func TestAccMessageProfileBuiltin(t *testing.T) {
	accTest(t)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: acctest.ProviderConfig + `
data "muster_message_profile_builtin" "unknown" {
  system_key = "unknown"
}
`, ExpectError: spaced("No such built-in Message profile")},
			{Config: acctest.ProviderConfig + `
data "muster_message_profile_builtin" "short" {
  system_key = "compact"
}
data "muster_message_profile_builtin" "long" {
  system_key = "detailed"
}
`, Check: helperresource.ComposeTestCheckFunc(
				helperresource.TestCheckResourceAttrSet("data.muster_message_profile_builtin.short", "id"),
				helperresource.TestCheckResourceAttrSet("data.muster_message_profile_builtin.long", "id"))},
		},
	})
}
