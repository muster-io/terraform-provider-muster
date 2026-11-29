// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/oapi-codegen/nullable"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// dataHarness runs a data source of the provider against a client, as the framework calls it.
type dataHarness struct {
	t   *testing.T
	d   datasource.DataSource
	sch tfsdk.Config
	typ tftypes.Object
}

func newDataHarness(t *testing.T, typeName string, providerData any) *dataHarness {
	t.Helper()
	d := dataSourceNamed(t, typeName)
	schemaResp := &datasource.SchemaResponse{}
	d.Schema(t.Context(), datasource.SchemaRequest{}, schemaResp)
	if diags := schemaResp.Schema.ValidateImplementation(t.Context()); diags.HasError() {
		t.Fatal(diags)
	}
	configureResp := &datasource.ConfigureResponse{}
	d.(datasource.DataSourceWithConfigure).Configure(t.Context(), datasource.ConfigureRequest{ProviderData: providerData},
		configureResp)
	mustOK(t, configureResp.Diagnostics)
	return &dataHarness{t: t, d: d, sch: tfsdk.Config{Schema: schemaResp.Schema},
		typ: schemaResp.Schema.Type().TerraformType(t.Context()).(tftypes.Object)}
}

func (h *dataHarness) config(cfg map[string]any) tfsdk.Config {
	return tfsdk.Config{Schema: h.sch.Schema, Raw: tfValue(h.t, h.typ, cfg)}
}

func (h *dataHarness) read(cfg map[string]any) (tfsdk.State, diag.Diagnostics) {
	h.t.Helper()
	resp := &datasource.ReadResponse{State: tfsdk.State{Schema: h.sch.Schema, Raw: tftypes.NewValue(h.typ, nil)}}
	h.d.Read(h.t.Context(), datasource.ReadRequest{Config: h.config(cfg)}, resp)
	return resp.State, resp.Diagnostics
}

func (h *dataHarness) validate(cfg map[string]any) diag.Diagnostics {
	h.t.Helper()
	resp := &datasource.ValidateConfigResponse{}
	h.d.(datasource.DataSourceWithValidateConfig).ValidateConfig(h.t.Context(),
		datasource.ValidateConfigRequest{Config: h.config(cfg)}, resp)
	return resp.Diagnostics
}

func TestUserDataSource(t *testing.T) {
	f := newFakeTeams(t)
	f.pageSize = 1
	alice := f.addUser("alice", "alice@example.org", "active")
	f.addUser("alicia", "Alice@Example.org", "deleted")
	f.addUser("malice", "", "disabled")
	d := newDataHarness(t, "muster_user", f.client())

	// By login, ignoring case, across pages: alicia and malice match the query, not the login.
	for _, cfg := range []map[string]any{{"login": "ALICE"}, {"email": "alice@example.org"}, {"id": alice}} {
		state, diags := d.read(cfg)
		mustOK(t, diags)
		if stringAt(t, state, path.Root("id")).ValueString() != alice ||
			stringAt(t, state, path.Root("login")).ValueString() != "alice" ||
			stringAt(t, state, path.Root("email")).ValueString() != "alice@example.org" ||
			stringAt(t, state, path.Root("name")).ValueString() != "Alice" ||
			stringAt(t, state, path.Root("role")).ValueString() != "responder" ||
			stringAt(t, state, path.Root("status")).ValueString() != "active" {
			t.Fatalf("%v: state %v", cfg, state.Raw)
		}
	}
	state, diags := d.read(map[string]any{"login": "malice"})
	mustOK(t, diags)
	if !stringAt(t, state, path.Root("email")).IsNull() {
		t.Errorf("email %s", stringAt(t, state, path.Root("email")))
	}

	_, diags = d.read(map[string]any{"login": "nobody"})
	errorAt(t, diags, path.Root("login"), `No User has the login "nobody"`)
	_, diags = d.read(map[string]any{"email": "nobody@example.org"})
	errorAt(t, diags, path.Root("email"), `No User has the email "nobody@example.org"`)
	_, diags = d.read(map[string]any{"id": "SR00000000NONE"})
	errorAt(t, diags, path.Root("id"), `No User has the id "SR00000000NONE"`)
	f.addUser("al", "alice@example.org", "active")
	_, diags = d.read(map[string]any{"email": "alice@example.org"})
	errorAt(t, diags, path.Root("email"), `2 Users have the email "alice@example.org"`)

	f.failNext(http.MethodGet, "/users", http.StatusForbidden, "forbidden", "")
	_, diags = d.read(map[string]any{"login": "alice"})
	hasError(t, diags, "Muster answered 403")
	f.failNext(http.MethodGet, "/users/", http.StatusForbidden, "forbidden", "")
	_, diags = d.read(map[string]any{"id": alice})
	hasError(t, diags, "Muster answered 403")
}

func TestUserDataSource_validate(t *testing.T) {
	d := newDataHarness(t, "muster_user", nil)
	for _, cfg := range []map[string]any{{}, {"login": "a", "id": "SR1"}, {"login": "a", "email": "a@b"}} {
		errorAt(t, d.validate(cfg), path.Root("login"), "set exactly one of them")
	}
	for _, cfg := range []map[string]any{{"login": "a"}, {"email": "a@b"}, {"id": "SR1"},
		{"login": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}} {
		mustOK(t, d.validate(cfg))
	}
}

// The acceptance tests, against muster dev.

type namedUser struct {
	id, login string
}

// createNamedUser creates a Responder with the login and, when it is not empty, the email, deleted when the test ends.
func createNamedUser(t *testing.T, c *client.Client, login, email string) namedUser {
	t.Helper()
	in := gen.UserCreate{Name: "Name of " + login, Login: login, Role: gen.RoleNameResponder}
	if email != "" {
		in.Email = nullable.NewNullableWithValue(email)
	}
	resp, err := c.CreateUserWithResponse(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	id := resp.JSON201.User.Id
	t.Cleanup(func() {
		_, _ = c.DeleteUserWithResponse(cleanupContext(), id, &gen.DeleteUserParams{})
	})
	return namedUser{id: id, login: login}
}

// TestAccDataSourceUser: data.muster_user finds a User by login, by email and by id with its name, role and status;
// a value that matches nothing, or an email of two Users, is an error that names it (C-33.FR-6).
func TestAccDataSourceUser(t *testing.T) {
	c := accTest(t)
	suffix := randomString(8)
	alice := createNamedUser(t, c, "tf-acc-alice-"+suffix, "tf-acc-alice-"+suffix+"@example.org")
	shared := "tf-acc-shared-" + suffix + "@example.org"
	createNamedUser(t, c, "tf-acc-one-"+suffix, shared)
	createNamedUser(t, c, "tf-acc-two-"+suffix, shared)
	data := func(key, attribute, value string) string {
		return fmt.Sprintf("\ndata \"muster_user\" %q {\n  %s = %q\n}\n", key, attribute, value)
	}
	expect := func(key string) []statecheck.StateCheck {
		address := "data.muster_user." + key
		return []statecheck.StateCheck{
			statecheck.ExpectKnownValue(address, tfjsonpath.New("id"), knownvalue.StringExact(alice.id)),
			statecheck.ExpectKnownValue(address, tfjsonpath.New("login"), knownvalue.StringExact(alice.login)),
			statecheck.ExpectKnownValue(address, tfjsonpath.New("email"),
				knownvalue.StringExact(alice.login+"@example.org")),
			statecheck.ExpectKnownValue(address, tfjsonpath.New("name"), knownvalue.StringExact("Name of "+alice.login)),
			statecheck.ExpectKnownValue(address, tfjsonpath.New("role"), knownvalue.StringExact("responder")),
			statecheck.ExpectKnownValue(address, tfjsonpath.New("status"), knownvalue.StringExact("active")),
		}
	}
	var checks []statecheck.StateCheck
	for _, key := range []string{"by_login", "by_email", "by_id"} {
		checks = append(checks, expect(key)...)
	}
	missing := "tf-acc-nobody-" + suffix
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config:      acctest.ProviderConfig + data("x", "login", missing),
				ExpectError: spaced(fmt.Sprintf(`No User has the login "%s"`, missing)),
			},
			{
				Config:      acctest.ProviderConfig + data("x", "email", missing+"@example.org"),
				ExpectError: spaced(fmt.Sprintf(`No User has the email "%s@example.org"`, missing)),
			},
			{
				Config:      acctest.ProviderConfig + data("x", "id", "SR000000000000"),
				ExpectError: spaced(`No User has the id "SR000000000000"`),
			},
			{
				Config:      acctest.ProviderConfig + data("x", "email", shared),
				ExpectError: spaced(fmt.Sprintf(`2 Users have the email "%s"`, shared)),
			},
			{
				Config: acctest.ProviderConfig + fmt.Sprintf(
					"data \"muster_user\" \"x\" {\n  login = %q\n  id = %q\n}\n", alice.login, alice.id),
				ExpectError: regexp.MustCompile(`Set login, email or id`),
			},
			{
				Config: acctest.ProviderConfig + data("by_login", "login", alice.login) +
					data("by_email", "email", alice.login+"@example.org") + `
data "muster_user" "by_id" {
  id = data.muster_user.by_login.id
}
`,
				ConfigStateChecks: checks,
			},
		},
	})
}
