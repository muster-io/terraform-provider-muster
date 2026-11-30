// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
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

func oidcSettingsObject() map[string]any {
	return map[string]any{
		"enabled": true, "display_name": "Example SSO", "issuer_url": "http://127.0.0.1:18090",
		"client_id": "muster-dev", "client_secret_status": secretStatus(true), "client_secret_expires_on": nil,
		"scopes": []any{"profile", "email"}, "groups_claim": "groups",
		"group_mappings": []any{map[string]any{"group": "muster-admins", "role": "admin"},
			map[string]any{"claim": "roles", "group": "oncall", "role": "responder"}},
		"unmatched_role": "none", "sync_role": true, "skip_totp_with_idp_mfa": false,
		"proxy":            map[string]any{"enabled": false, "type": "http", "username": nil, "password_status": secretStatus(false)},
		"warnings":         []any{map[string]any{"kind": "groups_claim_missing", "claim": "groups"}},
		"claims_supported": []any{"groups"}, "updated_at": nil, "managed_by": nil,
	}
}

func oidcSettingsHarness(t *testing.T) *harness {
	return newHarness(t, "muster_oidc_settings", "/oidc-settings", oidcSettingsObject())
}

func TestOidcSettingsResource_schema(t *testing.T) {
	h := oidcSettingsHarness(t)
	for _, name := range []string{"enabled", "display_name", "issuer_url", "client_id", "client_secret_expires_on",
		"scopes", "groups_claim", "group_mappings", "unmatched_role", "sync_role", "skip_totp_with_idp_mfa"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsOptional() || !a.IsComputed() {
			t.Errorf("%s is not optional and computed", name)
		}
	}
	for _, name := range []string{"warnings", "claims_supported", "client_secret_status", "id", "managed_by",
		"updated_at"} {
		if _, ok := h.sch.Attributes[name]; ok {
			t.Errorf("%s is an attribute", name)
		}
	}
	if !h.sch.Attributes["client_secret"].IsSensitive() || !h.sch.Attributes["client_secret_wo"].IsWriteOnly() ||
		h.sch.Attributes["client_secret_wo_version"] == nil {
		t.Error("client_secret is not a Secret pair")
	}
	proxy := h.sch.Attributes["proxy"].(schema.SingleNestedAttribute)
	if proxy.IsComputed() || !proxy.Attributes["password"].IsSensitive() || !proxy.Attributes["password_wo"].IsWriteOnly() {
		t.Error("proxy.password is not a Secret pair")
	}

	// Setting both ways of a Secret fails validation.
	config := h.config(map[string]any{"client_secret": "a", "client_secret_wo": "b"})
	sensitive := h.sch.Attributes["client_secret"].(schema.StringAttribute)
	resp := &validator.StringResponse{}
	for _, v := range sensitive.Validators {
		v.ValidateString(h.ctx, validator.StringRequest{Path: path.Root("client_secret"), Config: config,
			ConfigValue: types.StringValue("a")}, resp)
	}
	errorAt(t, resp.Diagnostics, path.Root("client_secret"), "Conflicting Secret attributes")
}

// TestPriorInObject: an attribute of the proxy keeps its prior value only while the prior state has the proxy; one
// that the state did not have, left out or imported, plans its attributes known after apply.
func TestPriorInObject(t *testing.T) {
	h := oidcSettingsHarness(t)
	ctx := h.ctx
	proxy := h.sch.Attributes["proxy"].(schema.SingleNestedAttribute)
	typeModifier := proxy.Attributes["type"].(schema.StringAttribute).PlanModifiers[0]
	enabledModifier := proxy.Attributes["enabled"].(schema.BoolAttribute).PlanModifiers[0]
	if typeModifier.Description(ctx) == "" || typeModifier.MarkdownDescription(ctx) != typeModifier.Description(ctx) {
		t.Fatal("no description")
	}
	withProxy := tfsdk.State{Schema: h.sch, Raw: tfValue(t, h.typ, map[string]any{"etag": `"1"`,
		"proxy": map[string]any{"enabled": true, "type": "http"}})}
	withoutProxy := tfsdk.State{Schema: h.sch, Raw: tfValue(t, h.typ, map[string]any{"etag": `"1"`})}
	typePath, enabledPath := path.Root("proxy").AtName("type"), path.Root("proxy").AtName("enabled")
	planType := func(state tfsdk.State, config types.String) types.String {
		var prior types.String
		_ = state.GetAttribute(ctx, typePath, &prior)
		resp := &planmodifier.StringResponse{PlanValue: types.StringUnknown()}
		typeModifier.PlanModifyString(ctx, planmodifier.StringRequest{Path: typePath, State: state,
			StateValue: prior, PlanValue: types.StringUnknown(), ConfigValue: config}, resp)
		mustOK(t, resp.Diagnostics)
		return resp.PlanValue
	}
	if got := planType(withProxy, types.StringNull()); got.ValueString() != "http" {
		t.Fatalf("with a prior proxy: %s", got)
	}
	if got := planType(withoutProxy, types.StringNull()); !got.IsUnknown() {
		t.Fatalf("without a prior proxy: %s", got)
	}
	if got := planType(h.nullState(), types.StringNull()); !got.IsUnknown() {
		t.Fatalf("on create: %s", got)
	}
	if got := planType(withProxy, types.StringUnknown()); !got.IsUnknown() {
		t.Fatalf("with an unknown configuration: %s", got)
	}
	resp := &planmodifier.BoolResponse{PlanValue: types.BoolUnknown()}
	enabledModifier.PlanModifyBool(ctx, planmodifier.BoolRequest{Path: enabledPath, State: withProxy,
		StateValue: types.BoolValue(true), PlanValue: types.BoolUnknown(), ConfigValue: types.BoolNull()}, resp)
	if mustOK(t, resp.Diagnostics); !resp.PlanValue.ValueBool() {
		t.Fatalf("enabled with a prior proxy: %s", resp.PlanValue)
	}
}

func TestOidcSettingsResource_adopt(t *testing.T) {
	h := oidcSettingsHarness(t)
	state, diags := h.create(map[string]any{
		"enabled": false, "issuer_url": "http://127.0.0.1:18090", "client_id": "muster",
		"client_secret": "s1", "client_secret_expires_on": "2027-01-31",
		"group_mappings": []any{
			map[string]any{"claim": "groups", "group": "sre", "role": "admin"},
			map[string]any{"group": "oncall", "role": "responder"},
		},
	})
	mustOK(t, diags)
	w := h.fake.lastWrite()
	for k, want := range map[string]string{
		"enabled": "false", "client_id": "muster", "client_secret": "s1", "managed_by": "terraform",
		"display_name": "Example SSO", "scopes": "[profile email]", "groups_claim": "groups", "unmatched_role": "none",
		"sync_role": "true", "skip_totp_with_idp_mfa": "false", "client_secret_expires_on": "2027-01-31",
		"group_mappings": "[map[claim:groups group:sre role:admin] map[group:oncall role:responder]]",
		"proxy":          "map[enabled:false type:http]",
	} {
		if got := fmt.Sprint(w.body[k]); got != want {
			t.Errorf("body %s: %s, want %s", k, got, want)
		}
	}
	if w.ifMatch != `"1"` {
		t.Errorf("adopted with %s", w.ifMatch)
	}
	if got := stringAt(t, state, path.Root("client_secret")); got.ValueString() != "s1" {
		t.Errorf("client_secret %s not kept in the state", got)
	}
	if got := stringAt(t, state, path.Root("group_mappings").AtListIndex(1).AtName("claim")); !got.IsNull() {
		t.Errorf("claim %s", got)
	}
	if got := stringAt(t, state, path.Root("client_secret_expires_on")); got.ValueString() != "2027-01-31" {
		t.Errorf("client_secret_expires_on %s", got)
	}
	if got := attribute[types.Object](t, state, path.Root("proxy")); !got.IsNull() {
		t.Errorf("proxy %s read into the state", got)
	}

	// An unchanged secret is not sent again; one that Muster reports unset leaves the state on a refresh.
	state, diags = h.update(state, map[string]any{"client_secret": "s1"})
	mustOK(t, diags)
	if _, sent := h.fake.lastWrite().body["client_secret"]; sent {
		t.Fatal("an unchanged client_secret was sent")
	}
	h.fake.set("client_secret_status", secretStatus(false))
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("client_secret")); !got.IsNull() {
		t.Fatalf("an unset client_secret stayed in the state: %s", got)
	}
	_, diags = h.update(state, map[string]any{"client_secret": "s1"})
	mustOK(t, diags)
	if got := h.fake.lastWrite().body["client_secret"]; got != "s1" {
		t.Fatalf("client_secret not set again: %v", got)
	}
}

func TestOidcSettingsResource_writeOnly(t *testing.T) {
	h := oidcSettingsHarness(t)
	cfg := func(version int) map[string]any {
		return map[string]any{"client_secret_wo": fmt.Sprintf("wo-%d", version), "client_secret_wo_version": version,
			"proxy": map[string]any{"enabled": true, "address": "127.0.0.1:18091", "password_wo": "pw",
				"password_wo_version": 1}}
	}
	state, diags := h.create(cfg(1))
	mustOK(t, diags)
	w := h.fake.lastWrite()
	if w.body["client_secret"] != "wo-1" || fmt.Sprint(w.body["proxy"]) !=
		"map[address:127.0.0.1:18091 enabled:true password:pw type:http]" {
		t.Fatalf("create wrote %v", w.body)
	}
	if got := stringAt(t, state, path.Root("client_secret_wo")); !got.IsNull() {
		t.Fatalf("client_secret_wo %s in the state", got)
	}
	state, diags = h.update(state, cfg(1))
	mustOK(t, diags)
	if _, sent := h.fake.lastWrite().body["client_secret"]; sent {
		t.Fatal("the same version sent client_secret_wo again")
	}
	if _, sent := lookup(h.fake.lastWrite().body, "proxy", "password"); sent {
		t.Fatal("the same version sent proxy.password_wo again")
	}
	_, diags = h.update(state, cfg(2))
	mustOK(t, diags)
	if got := h.fake.lastWrite().body["client_secret"]; got != "wo-2" {
		t.Fatalf("version 2 sent %v", got)
	}
}

func TestOidcSettingsResource_readAndDisplayName(t *testing.T) {
	h := oidcSettingsHarness(t)
	state, diags := h.create(map[string]any{"display_name": ""})
	mustOK(t, diags)
	delete(h.fake.object, "display_name")
	h.fake.set("client_secret_expires_on", "2027-02-01")
	h.fake.set("scopes", nil)
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("display_name")); got.IsNull() || got.ValueString() != "" {
		t.Fatalf("an empty display_name became %s", got)
	}
	if got := stringAt(t, state, path.Root("client_secret_expires_on")); got.ValueString() != "2027-02-01" {
		t.Fatalf("client_secret_expires_on %s", got)
	}
	if got := attribute[types.List](t, state, path.Root("scopes")); got.IsNull() || len(got.Elements()) != 0 {
		t.Fatalf("scopes %s", got)
	}

	imported, diags := h.importAndRead("anything")
	mustOK(t, diags)
	if got := stringAt(t, imported, path.Root("display_name")); !got.IsNull() {
		t.Fatalf("display_name %s", got)
	}
	if got := stringAt(t, imported, path.Root("client_secret")); !got.IsNull() {
		t.Fatalf("an import read the secret: %s", got)
	}

	diags = h.delete(state)
	mustOK(t, diags)
	if got := warningSummaries(diags); len(got) != 1 ||
		got[0] != "OIDC settings stays in Muster; Terraform no longer manages it." {
		t.Fatalf("warnings %q", got)
	}
	if mark, ok := h.fake.lastWrite().body["managed_by"]; !ok || mark != nil {
		t.Fatalf("release wrote managed_by %v", mark)
	}
}

func TestOidcSettingsResource_errors(t *testing.T) {
	h := oidcSettingsHarness(t)
	h.fake.failNext(http.MethodPut, http.StatusBadRequest, "/group_mappings/1/role")
	_, diags := h.create(map[string]any{"group_mappings": []any{
		map[string]any{"group": "sre", "role": "admin"},
		map[string]any{"group": "ops", "role": "owner"},
	}})
	errorAt(t, diags, path.Root("group_mappings").AtListIndex(1).AtName("role"), "invalid_format")

	h.fake.failNext(http.MethodPut, http.StatusUnprocessableEntity, "/proxy/password")
	_, diags = h.create(map[string]any{"proxy": map[string]any{"password": ""}})
	errorAt(t, diags, path.Root("proxy").AtName("password"), "invalid_format")

	diags = h.validate(map[string]any{"client_secret_wo": "s", "client_secret_wo_version": 1,
		"proxy": map[string]any{"password_wo": "p"}}, false)
	errorAt(t, diags, path.Root("client_secret_wo"), "Terraform 1.11 or OpenTofu 1.11")
	errorAt(t, diags, path.Root("proxy").AtName("password_wo"), "Terraform 1.11 or OpenTofu 1.11")
	errorAt(t, h.validate(map[string]any{"client_secret_expires_on": "31.01.2027"}, true),
		path.Root("client_secret_expires_on"), "is not a date")
	mustOK(t, h.validate(map[string]any{"client_secret": "s", "client_secret_expires_on": "2027-01-31"}, false))

	// A date the validation did not see, from a value known only at apply, is refused at the write.
	_, diags = h.create(map[string]any{"client_secret_expires_on": "tomorrow"})
	errorAt(t, diags, path.Root("client_secret_expires_on"), "is not a date")
}

const oidcResource = "muster_oidc_settings.this"

func readOidcSettings(t *testing.T, c *client.Client) (*gen.OidcSettings, string) {
	t.Helper()
	resp, err := c.GetOidcSettingsWithResponse(cleanupContext())
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	return resp.JSON200, client.ETag(resp.HTTPResponse)
}

// changeOidcSettings changes the OIDC settings behind Terraform's back, keeping their mark and Secrets.
func changeOidcSettings(t *testing.T, c *client.Client, change func(in *gen.OidcSettingsInput)) {
	t.Helper()
	s, etag := readOidcSettings(t, c)
	in := roundTrip[gen.OidcSettingsInput](t, s)
	in.ManagedBy = nil
	change(&in)
	resp, err := c.UpdateOidcSettingsWithResponse(cleanupContext(), &gen.UpdateOidcSettingsParams{IfMatch: etag}, in)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

// keepOidcSettings puts the OIDC settings of muster dev back when the test ends: as they are now, with the client
// secret of the demo configuration, a proxy password only when one is set now, and no mark.
func keepOidcSettings(t *testing.T, c *client.Client) *gen.OidcSettings {
	t.Helper()
	before, _ := readOidcSettings(t, c)
	t.Cleanup(func() {
		changeOidcSettings(t, c, func(in *gen.OidcSettingsInput) {
			*in = roundTrip[gen.OidcSettingsInput](t, before)
			in.ManagedBy.SetNull()
			in.ClientSecret = new("muster-dev-oidc-secret")
			if s := before.Proxy.PasswordStatus; s == nil || !s.Set {
				in.Proxy.Password.SetNull()
			}
		})
	})
	return before
}

func oidcConfig(body string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_oidc_settings" "this" {
  enabled    = false
  issuer_url = "http://127.0.0.1:18090"
  client_id  = "muster"
%s
}
`, body)
}

func checkOidcSettings(t *testing.T, c *client.Client, check func(s *gen.OidcSettings) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		s, _ := readOidcSettings(t, c)
		return check(s)
	}
}

func mappingsText(mappings []gen.OidcGroupMapping) string {
	out := ""
	for _, m := range mappings {
		claim := ""
		if m.Claim != nil {
			claim = *m.Claim
		}
		out += fmt.Sprintf("%s:%s=%s ", claim, m.Group, m.Role)
	}
	return out
}

// TestAccOidcSettings_basic: the settings are adopted with the Role mapping, the settings that the configuration
// leaves out keep their values, and the destroy changes nothing but clears managed_by (C-33.FR-5, FR-13, FR-14, AC-2).
func TestAccOidcSettings_basic(t *testing.T) {
	c := accTest(t)
	before := keepOidcSettings(t, c)
	var applied *gen.OidcSettings
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{{
			Config: oidcConfig(`  group_mappings = [{ claim = "groups", group = "sre", role = "admin" }]`),
			Check: checkOidcSettings(t, c, func(s *gen.OidcSettings) error {
				if s.Enabled || s.ClientId != "muster" || markedBy(s.ManagedBy) != "terraform" ||
					mappingsText(s.GroupMappings) != "groups:sre=admin " {
					return fmt.Errorf("settings %+v", s)
				}
				applied = s
				return sameJSON(t, "the settings left out", before, s, "enabled", "client_id", "group_mappings",
					"managed_by", "etag", "updated_at", "warnings", "claims_supported")
			}),
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(oidcResource, tfjsonpath.New("groups_claim"),
					knownvalue.StringExact(before.GroupsClaim)),
				statecheck.ExpectKnownValue(oidcResource, tfjsonpath.New("unmatched_role"),
					knownvalue.StringExact(string(before.UnmatchedRole))),
			},
		}},
		CheckDestroy: func(*terraform.State) error {
			s, _ := readOidcSettings(t, c)
			if markedBy(s.ManagedBy) != "null" {
				return fmt.Errorf("managed_by %s after the destroy", markedBy(s.ManagedBy))
			}
			return sameJSON(t, "the OIDC settings", applied, s, "managed_by", "etag", "updated_at", "warnings",
				"claims_supported")
		},
	})
}

// TestAccOidcSettings_drift: an entry of the Role mapping changed through the API shows in the next plan and the
// apply undoes it; warnings, claims_supported and client_secret_status are not attributes (C-33.FR-7, AC-5).
func TestAccOidcSettings_drift(t *testing.T) {
	c := accTest(t)
	keepOidcSettings(t, c)
	config := oidcConfig(`
  group_mappings = [
    { claim = "groups", group = "sre", role = "admin" },
    { claim = "groups", group = "oncall", role = "responder" },
  ]
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: config,
				Check:  noAttributes(oidcResource, "warnings", "claims_supported", "client_secret_status", "id"),
			},
			{
				PreConfig: func() {
					changeOidcSettings(t, c, func(in *gen.OidcSettingsInput) {
						in.GroupMappings[1].Group = "everyone"
					})
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(oidcResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectKnownValue(oidcResource,
						tfjsonpath.New("group_mappings").AtSliceIndex(1).AtMapKey("group"),
						knownvalue.StringExact("oncall")),
				}},
				Check: checkOidcSettings(t, c, func(s *gen.OidcSettings) error {
					if got := mappingsText(s.GroupMappings); got != "groups:sre=admin groups:oncall=responder " {
						return fmt.Errorf("mapping %s after the apply", got)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccOidcSettings_secretSensitive: client_secret stays in the state, hidden in the plan, and is sent once
// (C-33.FR-10).
func TestAccOidcSettings_secretSensitive(t *testing.T) {
	c := accTest(t)
	keepOidcSettings(t, c)
	const action, pointer = "oidc_settings.updated", "/client_secret"
	before := secretChanges(t, c, action, pointer)
	secret := "tf-acc-sensitive-" + randomString(10)
	config := oidcConfig(fmt.Sprintf("  client_secret = %q\n", secret))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectSensitiveValue(oidcResource, tfjsonpath.New("client_secret")),
				}},
				Check: helperresource.ComposeTestCheckFunc(
					helperresource.TestCheckResourceAttr(oidcResource, "client_secret", secret),
					expectSecretChanges(t, c, action, pointer, &before, 1),
				),
			},
			{Config: config, Check: expectSecretChanges(t, c, action, pointer, &before, 1)},
		},
	})
}

// TestAccOidcSettings_secretWriteOnly: client_secret_wo never reaches the state, and the Audit log shows one change
// for version 1, none for the same version and one more for version 2; proxy.password_wo likewise (C-33.FR-10).
func TestAccOidcSettings_secretWriteOnly(t *testing.T) {
	c := accTest(t)
	keepOidcSettings(t, c)
	const action, secretPointer, passwordPointer = "oidc_settings.updated", "/client_secret", "/proxy/password"
	secrets, passwords := secretChanges(t, c, action, secretPointer), secretChanges(t, c, action, passwordPointer)
	secret := "tf-acc-wo-" + randomString(10)
	config := func(version int) string {
		return oidcConfig(fmt.Sprintf(`
  client_secret_wo         = "%s-%d"
  client_secret_wo_version = %d
  proxy = {
    enabled             = false
    password_wo         = "%s-proxy"
    password_wo_version = 1
  }
`, secret, version, version, secret))
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: config(1),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(secret),
					expectSecretChanges(t, c, action, secretPointer, &secrets, 1),
					expectSecretChanges(t, c, action, passwordPointer, &passwords, 1)),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(oidcResource, tfjsonpath.New("client_secret_wo"), knownvalue.Null()),
					statecheck.ExpectKnownValue(oidcResource, tfjsonpath.New("client_secret"), knownvalue.Null()),
				},
			},
			{
				Config: config(1),
				Check: helperresource.ComposeTestCheckFunc(
					expectSecretChanges(t, c, action, secretPointer, &secrets, 1),
					expectSecretChanges(t, c, action, passwordPointer, &passwords, 1)),
			},
			{
				Config: config(2),
				Check: helperresource.ComposeTestCheckFunc(stateLacks(secret),
					expectSecretChanges(t, c, action, secretPointer, &secrets, 2),
					expectSecretChanges(t, c, action, passwordPointer, &passwords, 1)),
			},
		},
	})
}

// TestAccOidcSettings_secretBoth: setting a Secret both ways fails validation (C-33.FR-10).
func TestAccOidcSettings_secretBoth(t *testing.T) {
	accTest(t)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{{
			Config: oidcConfig(`
  client_secret            = "a"
  client_secret_wo         = "b"
  client_secret_wo_version = 1
`),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`Conflicting Secret attributes`),
		}},
	})
}

// TestAccOidcSettings_secretCleared: with the sensitive proxy.password, a password cleared through the API is set
// again by the next apply (C-33.FR-10). The API cannot clear the client secret, which it only replaces.
func TestAccOidcSettings_secretCleared(t *testing.T) {
	c := accTest(t)
	keepOidcSettings(t, c)
	config := oidcConfig(fmt.Sprintf(`
  proxy = {
    enabled  = false
    password = "tf-acc-%s"
  }
`, randomString(10)))
	passwordSet := func(set bool) helperresource.TestCheckFunc {
		return checkOidcSettings(t, c, func(s *gen.OidcSettings) error {
			if got := s.Proxy.PasswordStatus != nil && s.Proxy.PasswordStatus.Set; got != set {
				return fmt.Errorf("proxy password_status.set %v", got)
			}
			return nil
		})
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: config, Check: passwordSet(true)},
			{
				PreConfig: func() {
					changeOidcSettings(t, c, func(in *gen.OidcSettingsInput) { in.Proxy.Password.SetNull() })
				},
				Config: config,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(oidcResource, plancheck.ResourceActionUpdate),
				}},
				Check: passwordSet(true),
			},
		},
	})
}

// TestAccOidcSettings_mapping: the Role mapping is group_mappings, each entry with claim, group and role, in order;
// the plan refuses an unknown Role with a diagnostic at that entry's role, before any request, so the mapping in
// Muster stays (C-33.FR-5, FR-7).
func TestAccOidcSettings_mapping(t *testing.T) {
	c := accTest(t)
	keepOidcSettings(t, c)
	mapping := oidcConfig(`
  group_mappings = [
    { claim = "groups", group = "platform/*", role = "admin" },
    { group = "oncall", role = "responder" },
    { claim = "roles", group = "readers", role = "viewer" },
  ]
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: mapping,
				Check: checkOidcSettings(t, c, func(s *gen.OidcSettings) error {
					if got := mappingsText(s.GroupMappings); got !=
						"groups:platform/*=admin :oncall=responder roles:readers=viewer " {
						return fmt.Errorf("mapping %s", got)
					}
					return nil
				}),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(oidcResource, tfjsonpath.New("group_mappings").AtSliceIndex(1),
						knownvalue.ObjectExact(map[string]knownvalue.Check{"claim": knownvalue.Null(),
							"group": knownvalue.StringExact("oncall"), "role": knownvalue.StringExact("responder")})),
				},
			},
			{
				Config: oidcConfig(`
  group_mappings = [
    { claim = "groups", group = "platform/*", role = "admin" },
    { claim = "groups", group = "owners", role = "owner" },
  ]
`),
				PlanOnly: true,
				ExpectError: spaced(`Attribute group_mappings[1].role value must be one of: ["admin" "responder" ` +
					`"viewer"], got: "owner"`),
			},
			{
				Config: mapping,
				Check: checkOidcSettings(t, c, func(s *gen.OidcSettings) error {
					if got := mappingsText(s.GroupMappings); got !=
						"groups:platform/*=admin :oncall=responder roles:readers=viewer " {
						return fmt.Errorf("mapping %s after the refused plan", got)
					}
					return nil
				}),
			},
		},
	})
}

// TestAccOidcSettings_import: imported with any id, the settings plan no change but the client secret that the
// configuration holds (C-33.FR-9, AC-7).
func TestAccOidcSettings_import(t *testing.T) {
	c := accTest(t)
	keepOidcSettings(t, c)
	body := fmt.Sprintf(`
  client_secret  = "tf-acc-%s"
  group_mappings = [{ claim = "groups", group = "sre", role = "admin" }]
`, randomString(10))
	config := oidcConfig(body)
	withProxy := oidcConfig(body + "  proxy = { enabled = false }\n")
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: config},
			{
				Config:             config,
				ResourceName:       oidcResource,
				ImportState:        true,
				ImportStateKind:    helperresource.ImportBlockWithID,
				ImportStateId:      "oidc",
				ExpectNonEmptyPlan: true,
				ImportPlanChecks: helperresource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(oidcResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: oidcResource, attributes: []string{"client_secret"}},
				}},
			},
			{
				Config:                               config,
				ResourceName:                         oidcResource,
				ImportState:                          true,
				ImportStateId:                        "anything",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "etag",
				ImportStateVerifyIgnore:              []string{"client_secret"},
			},
			{
				// proxy is not computed, so an import leaves it out of the state, and a configuration that sets it
				// plans it as a change: the attributes it sets, and the ones it leaves out known after apply.
				Config:             withProxy,
				ResourceName:       oidcResource,
				ImportState:        true,
				ImportStateKind:    helperresource.ImportBlockWithID,
				ImportStateId:      "oidc",
				ExpectNonEmptyPlan: true,
				ImportPlanChecks: helperresource.ImportPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(oidcResource, plancheck.ResourceActionUpdate),
					onlyChanges{address: oidcResource, attributes: []string{"client_secret", "proxy"}},
					importedProxy{t: t},
				}},
			},
		},
	})
}

// importedProxy is the plan check of a proxy that an import left out of the state and the configuration sets: it is
// added with enabled from the configuration, and type, address and username known after apply.
type importedProxy struct {
	t *testing.T
}

func (c importedProxy) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	for _, rc := range req.Plan.ResourceChanges {
		if rc.Address != oidcResource {
			continue
		}
		before, _ := rc.Change.Before.(map[string]any)
		after, _ := rc.Change.After.(map[string]any)
		unknown, _ := rc.Change.AfterUnknown.(map[string]any)
		c.t.Logf("import plan of proxy: before %v, after %v, after_unknown %v", before["proxy"], after["proxy"],
			unknown["proxy"])
		proxy, _ := after["proxy"].(map[string]any)
		proxyUnknown, _ := unknown["proxy"].(map[string]any)
		switch {
		case before["proxy"] != nil:
			resp.Error = fmt.Errorf("the import read proxy %v into the state", before["proxy"])
		case proxy == nil || proxy["enabled"] != false:
			resp.Error = fmt.Errorf("the planned proxy is %v", after["proxy"])
		case proxyUnknown["type"] != true || proxyUnknown["address"] != true || proxyUnknown["username"] != true:
			resp.Error = fmt.Errorf("the proxy's computed attributes are planned %v", unknown["proxy"])
		}
		return
	}
	resp.Error = fmt.Errorf("no planned change of %s", oidcResource)
}

// TestAccOidcSettings_oldCLI runs only in the job old-cli, on Terraform 1.10 and OpenTofu 1.10: client_secret_wo
// fails validation naming Terraform 1.11 and OpenTofu 1.11, and the same configuration with client_secret applies
// (C-33.FR-10).
func TestAccOidcSettings_oldCLI(t *testing.T) {
	c := accTest(t)
	keepOidcSettings(t, c)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: oidcConfig(`
  client_secret_wo         = "tf-acc-old-cli"
  client_secret_wo_version = 1
`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)needs Terraform 1.11 or OpenTofu 1.11`),
			},
			{
				Config: oidcConfig(`  client_secret = "tf-acc-old-cli"`),
				Check: checkOidcSettings(t, c, func(s *gen.OidcSettings) error {
					if !s.ClientSecretStatus.Set || markedBy(s.ManagedBy) != "terraform" {
						return fmt.Errorf("settings %+v", s)
					}
					return nil
				}),
			},
		},
	})
}
