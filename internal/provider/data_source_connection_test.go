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
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/provider"
)

// connectionData runs data.muster_connection against f, as the framework calls it.
type connectionData struct {
	t   *testing.T
	d   datasource.DataSource
	sch tfsdk.Config
	typ tftypes.Object
}

func newConnectionData(t *testing.T, providerData any) *connectionData {
	t.Helper()
	ctx := t.Context()
	var d datasource.DataSource
	for _, factory := range provider.New("test")().DataSources(ctx) {
		candidate := factory()
		meta := &datasource.MetadataResponse{}
		candidate.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "muster"}, meta)
		if meta.TypeName == "muster_connection" {
			d = candidate
		}
	}
	if d == nil {
		t.Fatal("no data source muster_connection")
	}
	schemaResp := &datasource.SchemaResponse{}
	d.Schema(ctx, datasource.SchemaRequest{}, schemaResp)
	if diags := schemaResp.Schema.ValidateImplementation(ctx); diags.HasError() {
		t.Fatal(diags)
	}
	configureResp := &datasource.ConfigureResponse{}
	d.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: providerData},
		configureResp)
	mustOK(t, configureResp.Diagnostics)
	return &connectionData{t: t, d: d, sch: tfsdk.Config{Schema: schemaResp.Schema},
		typ: schemaResp.Schema.Type().TerraformType(ctx).(tftypes.Object)}
}

func (c *connectionData) config(cfg map[string]any) tfsdk.Config {
	return tfsdk.Config{Schema: c.sch.Schema, Raw: tfValue(c.t, c.typ, cfg)}
}

func (c *connectionData) read(cfg map[string]any) (tfsdk.State, diag.Diagnostics) {
	c.t.Helper()
	resp := &datasource.ReadResponse{State: tfsdk.State{Schema: c.sch.Schema, Raw: tftypes.NewValue(c.typ, nil)}}
	c.d.Read(c.t.Context(), datasource.ReadRequest{Config: c.config(cfg)}, resp)
	return resp.State, resp.Diagnostics
}

func (c *connectionData) validate(cfg map[string]any) diag.Diagnostics {
	c.t.Helper()
	resp := &datasource.ValidateConfigResponse{}
	c.d.(datasource.DataSourceWithValidateConfig).ValidateConfig(c.t.Context(),
		datasource.ValidateConfigRequest{Config: c.config(cfg)}, resp)
	return resp.Diagnostics
}

func TestConnectionDataSource(t *testing.T) {
	f := newFakeMuster(t)
	f.pageSize = 1
	var ids []string
	for _, tc := range []connectionCase{connectionCases[0], connectionCases[2]} {
		state, diags := fakeHarness(t, tc.resource, f).create(tc.config)
		mustOK(t, diags)
		ids = append(ids, stringAt(t, state, path.Root("id")).ValueString())
	}
	f.change(ids[1], func(o map[string]any) { o["roles"] = []any{"gateway"} })
	d := newConnectionData(t, f.client())

	// By name, across pages, with the roles of a Bridge Connection.
	state, diags := d.read(map[string]any{"name": "br"})
	mustOK(t, diags)
	if stringAt(t, state, path.Root("id")).ValueString() != ids[1] ||
		stringAt(t, state, path.Root("type")).ValueString() != "bridge" ||
		attribute[types.List](t, state, path.Root("roles")).String() != `["gateway"]` {
		t.Fatalf("state %v", state.Raw)
	}
	// By id, with no roles for another type.
	state, diags = d.read(map[string]any{"id": ids[0]})
	mustOK(t, diags)
	if stringAt(t, state, path.Root("name")).ValueString() != "mm" ||
		stringAt(t, state, path.Root("type")).ValueString() != "mattermost" ||
		attribute[types.List](t, state, path.Root("roles")).String() != `[]` {
		t.Fatalf("state %v", state.Raw)
	}

	_, diags = d.read(map[string]any{"name": "nothing"})
	errorAt(t, diags, path.Root("name"), `No Connection is named "nothing"`)
	_, diags = d.read(map[string]any{"id": "CN000000000NONE"})
	errorAt(t, diags, path.Root("id"), `No Connection has the id "CN000000000NONE"`)

	// Two Connections of one name: find the one by its id.
	_, diags = fakeHarness(t, "muster_mattermost_connection", f).create(connectionCases[0].config)
	mustOK(t, diags)
	_, diags = d.read(map[string]any{"name": "mm"})
	errorAt(t, diags, path.Root("name"), `2 Connections are named "mm"`)

	f.failNext(http.MethodGet, "/connections", http.StatusForbidden, "forbidden", "")
	_, diags = d.read(map[string]any{"name": "mm"})
	hasError(t, diags, "Muster answered 403")
	f.failNext(http.MethodGet, "/connections/", http.StatusForbidden, "forbidden", "")
	_, diags = d.read(map[string]any{"id": ids[0]})
	hasError(t, diags, "Muster answered 403")
}

func TestConnectionDataSource_validateAndConfigure(t *testing.T) {
	d := newConnectionData(t, nil)
	for _, cfg := range []map[string]any{{}, {"name": "a", "id": "CN1"}} {
		errorAt(t, d.validate(cfg), path.Root("name"), "set exactly one of them")
	}
	for _, cfg := range []map[string]any{{"name": "a"}, {"id": "CN1"},
		{"name": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}} {
		mustOK(t, d.validate(cfg))
	}
	_, diags := d.read(map[string]any{"name": "a"})
	hasError(t, diags, "Provider not configured")

	resp := &datasource.ConfigureResponse{}
	d.d.(datasource.DataSourceWithConfigure).Configure(t.Context(), datasource.ConfigureRequest{ProviderData: "x"}, resp)
	hasError(t, resp.Diagnostics, "instead of the provider's client")
}

// TestAccDataSourceConnection: data.muster_connection finds the demo Connection "Example Gateway" of muster dev by
// name and by id, with its type and bridge roles, and a Connection that Terraform creates in the same apply; a name
// that matches nothing is an error that names it (C-33.FR-6).
func TestAccDataSourceConnection(t *testing.T) {
	c := accTest(t)
	gateway := connectionByName(t, c, "Example Gateway")
	var id string
	missing := "tf-acc-no-such-" + randomString(8)
	config := mattermostConfig("tf-acc-"+randomString(8), fmt.Sprintf("  bot_token = %q\n", mattermostTokenB)) + `
data "muster_connection" "by_name" {
  name = "Example Gateway"
}

data "muster_connection" "by_id" {
  id = data.muster_connection.by_name.id
}

data "muster_connection" "created" {
  name = muster_mattermost_connection.this.name
}
`
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             connectionGone(t, c, &id),
		// The steps that fail come first: the destroy at the end of the test plans the last step's configuration.
		Steps: []helperresource.TestStep{
			{
				Config:      acctest.ProviderConfig + fmt.Sprintf("data \"muster_connection\" \"x\" {\n  name = %q\n}\n", missing),
				ExpectError: spaced(fmt.Sprintf(`No Connection is named "%s"`, missing)),
			},
			{
				Config:      acctest.ProviderConfig + "data \"muster_connection\" \"x\" {\n  id = \"CN000000000000\"\n}\n",
				ExpectError: spaced(`No Connection has the id "CN000000000000"`),
			},
			{
				Config: acctest.ProviderConfig + fmt.Sprintf(
					"data \"muster_connection\" \"x\" {\n  name = \"Example Gateway\"\n  id = %q\n}\n", gateway),
				ExpectError: regexp.MustCompile(`Set name or id`),
			},
			{
				Config: config,
				Check:  captureID(mattermostResource, &id),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("data.muster_connection.by_name", tfjsonpath.New("id"),
						knownvalue.StringExact(gateway)),
					statecheck.ExpectKnownValue("data.muster_connection.by_name", tfjsonpath.New("type"),
						knownvalue.StringExact("bridge")),
					statecheck.ExpectKnownValue("data.muster_connection.by_name", tfjsonpath.New("roles"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("gateway")})),
					statecheck.ExpectKnownValue("data.muster_connection.by_id", tfjsonpath.New("name"),
						knownvalue.StringExact("Example Gateway")),
					statecheck.ExpectKnownValue("data.muster_connection.by_id", tfjsonpath.New("roles"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("gateway")})),
					statecheck.CompareValuePairs("data.muster_connection.created", tfjsonpath.New("id"),
						mattermostResource, tfjsonpath.New("id"), sameValue{}),
					statecheck.ExpectKnownValue("data.muster_connection.created", tfjsonpath.New("type"),
						knownvalue.StringExact("mattermost")),
					statecheck.ExpectKnownValue("data.muster_connection.created", tfjsonpath.New("roles"),
						knownvalue.ListSizeExact(0)),
				},
			},
		},
	})
}
