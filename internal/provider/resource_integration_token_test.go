// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// tokenHarness is the harness of muster_integration_token with an Integration in f, whose id it returns.
func tokenHarness(t *testing.T, f *fakeMuster, heartbeat bool) (*harness, string) {
	t.Helper()
	ih := fakeHarness(t, "muster_integration", f)
	state, diags := ih.create(map[string]any{"name": "am", "heartbeat": map[string]any{"enabled": heartbeat}})
	mustOK(t, diags)
	return fakeHarness(t, "muster_integration_token", f), stringAt(t, state, path.Root("id")).ValueString()
}

func TestIntegrationTokenResource_schema(t *testing.T) {
	h := fakeHarness(t, "muster_integration_token", newFakeMuster(t))
	for _, name := range []string{"value", "alertmanager_snippet", "heartbeat_snippet"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsSensitive() || !a.IsComputed() || a.IsOptional() {
			t.Errorf("%s is not computed and sensitive", name)
		}
	}
	if _, ok := h.sch.Attributes["etag"]; ok {
		t.Error("a token has an etag")
	}
}

func TestIntegrationTokenResource_lifecycle(t *testing.T) {
	f := newFakeMuster(t)
	h, integration := tokenHarness(t, f, false)

	state, diags := h.create(map[string]any{"integration_id": integration, "name": "prod"})
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPost); w.path != "/api/v1/integrations/"+integration+"/tokens" ||
		w.body["name"] != "prod" {
		t.Fatalf("create %+v", w)
	}
	value := stringAt(t, state, path.Root("value")).ValueString()
	if !strings.HasPrefix(value, "mstr_int_NK") ||
		!strings.Contains(stringAt(t, state, path.Root("alertmanager_snippet")).ValueString(), value) ||
		!stringAt(t, state, path.Root("heartbeat_snippet")).IsNull() ||
		stringAt(t, state, path.Root("created_at")).ValueString() != "2026-11-29T10:00:00.5Z" {
		t.Fatalf("state %v", state.Raw)
	}

	// A refresh finds the token and keeps what only the create showed.
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v, created %v", refreshed.Raw, state.Raw)
	}
	updated, diags := h.update(state, map[string]any{"integration_id": integration, "name": "prod"})
	mustOK(t, diags)
	if stringAt(t, updated, path.Root("value")).ValueString() != value {
		t.Fatal("an update lost the value")
	}

	writes := f.writeCount()
	mustOK(t, h.delete(state))
	if w := f.lastWrite(http.MethodDelete); f.writeCount() != writes+1 ||
		w.path != "/api/v1/integrations/"+integration+"/tokens/"+stringAt(t, state, path.Root("id")).ValueString() {
		t.Fatalf("revoke %+v", w)
	}
	// Revoked: a refresh removes it, and a second revoke has nothing to do.
	gone, diags := h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatalf("a revoked token stayed: %v", gone.Raw)
	}
	mustOK(t, h.delete(state))

	// Without its Integration the token is gone too.
	state, diags = h.create(map[string]any{"integration_id": integration})
	mustOK(t, diags)
	if !stringAt(t, state, path.Root("name")).IsNull() {
		t.Errorf("name %s", stringAt(t, state, path.Root("name")))
	}
	f.remove(integration)
	gone, diags = h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatalf("a token of a deleted Integration stayed: %v", gone.Raw)
	}
}

func TestIntegrationTokenResource_heartbeatAndEmptyName(t *testing.T) {
	f := newFakeMuster(t)
	h, integration := tokenHarness(t, f, true)
	state, diags := h.create(map[string]any{"integration_id": integration, "name": ""})
	mustOK(t, diags)
	if !strings.HasPrefix(stringAt(t, state, path.Root("heartbeat_snippet")).ValueString(), "heartbeat: ") {
		t.Errorf("heartbeat_snippet %s", stringAt(t, state, path.Root("heartbeat_snippet")))
	}
	if got := stringAt(t, state, path.Root("name")); got.IsNull() || got.ValueString() != "" {
		t.Errorf("an empty name became %s", got)
	}
}

func TestIntegrationTokenResource_import(t *testing.T) {
	f := newFakeMuster(t)
	h, integration := tokenHarness(t, f, true)
	created, diags := h.create(map[string]any{"integration_id": integration, "name": "prod"})
	mustOK(t, diags)
	id := stringAt(t, created, path.Root("id")).ValueString()

	imported, diags := h.importAndRead(integration + "/" + id)
	mustOK(t, diags)
	for _, name := range []string{"value", "alertmanager_snippet", "heartbeat_snippet"} {
		if !stringAt(t, imported, path.Root(name)).IsNull() {
			t.Errorf("%s imported", name)
		}
	}
	for _, name := range []string{"id", "integration_id", "name", "created_at"} {
		if !stringAt(t, imported, path.Root(name)).Equal(stringAt(t, created, path.Root(name))) {
			t.Errorf("%s imported as %s", name, stringAt(t, imported, path.Root(name)))
		}
	}

	for _, bad := range []string{id, integration + "/", "/" + id, "a/b/c"} {
		_, diags = h.importAndRead(bad)
		hasError(t, diags, "is not <integration id>/<token id>")
	}
}

func TestIntegrationTokenResource_errors(t *testing.T) {
	f := newFakeMuster(t)
	h, integration := tokenHarness(t, f, false)
	_, diags := h.create(map[string]any{"integration_id": "NT0000000NONE", "name": "prod"})
	hasError(t, diags, `Cannot create Integration token "prod"`)

	state, diags := h.create(map[string]any{"integration_id": integration})
	mustOK(t, diags)
	f.failNext(http.MethodGet, "/integrations/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, "Muster answered 403")
	f.failNext(http.MethodDelete, "/integrations/", http.StatusForbidden, "forbidden", "")
	hasError(t, h.delete(state), "Cannot revoke Integration token")
	if got := attribute[types.String](t, state, path.Root("id")); got.IsNull() {
		t.Fatal("no id")
	}
}

// The acceptance tests, against muster dev.

const tokenResource = "muster_integration_token.this"

// ingest sends an empty Alertmanager webhook to url with token and returns the status of the answer.
func ingest(t *testing.T, url, token string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(cleanupContext(), http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// expectIngest checks that an ingestion with the token in *token answers want.
func expectIngest(t *testing.T, url, token *string, want int) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := ingest(t, *url, *token); got != want {
			return fmt.Errorf("ingestion with the token answered %d, want %d", got, want)
		}
		return nil
	}
}

// captureToken keeps the token's value and the Integration's ingest URL.
func captureToken(value, url *string) helperresource.TestCheckFunc {
	return func(s *terraform.State) error {
		token, ok := s.RootModule().Resources[tokenResource]
		if !ok {
			return fmt.Errorf("no %s", tokenResource)
		}
		*value = token.Primary.Attributes["value"]
		*url = s.RootModule().Resources[integrationResource].Primary.Attributes["ingest_url"]
		if !strings.HasPrefix(*value, "mstr_int_") || *url == "" {
			return fmt.Errorf("value or ingest_url missing")
		}
		return nil
	}
}

func tokenConfig(integration, token, rest string) string {
	return integrationConfig(integration, `  heartbeat = { enabled = true }`) + fmt.Sprintf(`
resource "muster_integration_token" "this" {
  integration_id = muster_integration.this.id
  name           = %q
}
%s`, token, rest)
}

func tokenIDs(s *terraform.State) (string, error) {
	r, ok := s.RootModule().Resources[tokenResource]
	if !ok {
		return "", fmt.Errorf("no %s", tokenResource)
	}
	return r.Primary.Attributes["integration_id"] + "/" + r.Primary.Attributes["id"], nil
}

func listTokens(t *testing.T, c *client.Client, integration string) []gen.IntegrationToken {
	t.Helper()
	resp, err := c.ListIntegrationTokensWithResponse(cleanupContext(), integration)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	return resp.JSON200.Items
}

// TestAccIntegrationToken_basic: the token's value and snippets, sensitive, reach another resource in the apply that
// creates them; a new name replaces the token, and the old value then fails ingestion with 401; destroying the token
// revokes it (C-33.FR-10, AC-9).
func TestAccIntegrationToken_basic(t *testing.T) {
	c := accTest(t)
	integration := "tf-acc-" + randomString(8)
	var id, url, first, second string
	consumer := `
resource "terraform_data" "alertmanager" {
  input = {
    token   = muster_integration_token.this.value
    snippet = muster_integration_token.this.alertmanager_snippet
  }
}
`
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             integrationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{
				Config: tokenConfig(integration, "prod", consumer),
				Check: helperresource.ComposeTestCheckFunc(
					captureID(integrationResource, &id),
					captureToken(&first, &url),
					helperresource.TestCheckResourceAttrSet(tokenResource, "heartbeat_snippet"),
					helperresource.TestCheckResourceAttrSet(tokenResource, "created_at"),
					func(s *terraform.State) error {
						snippet := s.RootModule().Resources[tokenResource].Primary.Attributes["alertmanager_snippet"]
						if !strings.Contains(snippet, first) {
							return fmt.Errorf("the Alertmanager snippet has no token")
						}
						return nil
					},
					expectIngest(t, &url, &first, http.StatusAccepted),
				),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectSensitiveValue(tokenResource, tfjsonpath.New("value")),
					statecheck.ExpectSensitiveValue(tokenResource, tfjsonpath.New("alertmanager_snippet")),
					statecheck.ExpectSensitiveValue(tokenResource, tfjsonpath.New("heartbeat_snippet")),
					statecheck.CompareValuePairs(tokenResource, tfjsonpath.New("value"),
						"terraform_data.alertmanager", tfjsonpath.New("output").AtMapKey("token"), sameValue{}),
					statecheck.CompareValuePairs(tokenResource, tfjsonpath.New("alertmanager_snippet"),
						"terraform_data.alertmanager", tfjsonpath.New("output").AtMapKey("snippet"), sameValue{}),
				},
			},
			{
				Config: tokenConfig(integration, "prod-2", consumer),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(tokenResource, plancheck.ResourceActionReplace),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					captureToken(&second, &url),
					expectIngest(t, &url, &first, http.StatusUnauthorized),
					expectIngest(t, &url, &second, http.StatusAccepted),
				),
			},
			{
				Config: integrationConfig(integration, `  heartbeat = { enabled = true }`),
				Check: helperresource.ComposeTestCheckFunc(
					expectIngest(t, &url, &second, http.StatusUnauthorized),
					func(*terraform.State) error {
						if tokens := listTokens(t, c, id); len(tokens) != 0 {
							return fmt.Errorf("tokens %+v after the destroy", tokens)
						}
						return nil
					},
				),
			},
		},
	})
}

// sameValue compares two values of the state for statecheck.CompareValuePairs.
type sameValue struct{}

func (sameValue) CompareValues(values ...any) error {
	if len(values) != 2 || fmt.Sprint(values[0]) != fmt.Sprint(values[1]) || values[0] == nil {
		return fmt.Errorf("the values differ")
	}
	return nil
}

// TestAccIntegrationToken_import: a token imported by <integration id>/<token id> plans no change, with its value and
// snippets null (C-33.FR-9, FR-10, AC-7, AC-9).
func TestAccIntegrationToken_import(t *testing.T) {
	c := accTest(t)
	var id string
	config := tokenConfig("tf-acc-"+randomString(8), "prod", "")
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             integrationGone(t, c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(integrationResource, &id)},
			{
				Config: config, ResourceName: tokenResource, ImportState: true, ImportStateIdFunc: tokenIDs,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"value", "alertmanager_snippet", "heartbeat_snippet"},
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					for _, name := range []string{"value", "alertmanager_snippet", "heartbeat_snippet"} {
						if v, ok := states[0].Attributes[name]; ok && v != "" {
							return fmt.Errorf("%s imported", name)
						}
					}
					return nil
				},
			},
			{
				Config: config, ResourceName: tokenResource, ImportState: true, ImportStateIdFunc: tokenIDs,
				ImportStateKind: helperresource.ImportBlockWithID,
				ImportPlanChecks: helperresource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectKnownValue(tokenResource, tfjsonpath.New("value"), knownvalue.Null()),
					plancheck.ExpectKnownValue(tokenResource, tfjsonpath.New("alertmanager_snippet"), knownvalue.Null()),
				}},
			},
			{
				Config: config, ResourceName: tokenResource, ImportState: true, ImportStateId: "NT0000000000",
				ExpectError: regexp.MustCompile(`is not\s+<integration id>/<token id>`),
			},
		},
	})
}
