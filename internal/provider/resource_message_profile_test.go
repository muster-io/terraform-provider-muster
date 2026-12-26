// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

func profileDocumentConfig() map[string]any {
	return map[string]any{"blocks": []any{map[string]any{"id": "MB000000000001", "kind": "heading", "settings": `{ "show_number": true }`}}}
}

func TestMessageProfileLifecycle(t *testing.T) {
	var mu sync.Mutex
	var stored map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/message-profiles", func(w http.ResponseWriter, _ *http.Request) {
		fakeJSON(w, http.StatusOK, "", map[string]any{"items": []any{}, "default_message_profile_id": "MP0"})
	})
	mux.HandleFunc("POST /api/v1/message-profiles", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost {
			t.Error("unexpected method")
		}
		if err := json.NewDecoder(r.Body).Decode(&stored); err != nil {
			t.Error(err)
		}
		if stored["managed_by"] != "terraform" || stored["name"] != "Operations" {
			t.Error("missing mark or name")
		}
		stored["id"], stored["content_revision"], stored["etag"] = "MP1", 1, `"1"`
		fakeJSON(w, http.StatusCreated, `"1"`, stored)
	})
	mux.HandleFunc("/api/v1/message-profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.PathValue("id") == "MP0" {
			fakeJSON(w, http.StatusOK, `"1"`, map[string]any{"name": "Compact", "system_key": "compact", "id": "MP0"})
			return
		}
		if r.Method == http.MethodPut {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["managed_by"] != "terraform" || r.Header.Get("If-Match") != `"1"` || body["document"] != nil {
				t.Error("wrong rename request")
			}
			stored["name"], stored["etag"] = body["name"], `"2"`
		}
		fakeJSON(w, http.StatusOK, stored["etag"].(string), stored)
	})
	f := profileServer(t, mux)
	h := fakeHarness(t, "muster_message_profile", f)
	cfg := map[string]any{"name": "Operations", "document": profileDocumentConfig()}
	mustOK(t, h.validate(cfg, true))
	for _, bad := range []map[string]any{
		{"name": " Operations ", "document": profileDocumentConfig()},
		{"name": "Operations", "owning_team_id": "tm000000000001", "document": profileDocumentConfig()},
		{"name": "Operations", "document": map[string]any{"blocks": []any{map[string]any{"id": "mb000000000001", "kind": "heading", "settings": "{}"}}}},
	} {
		if d := h.validate(bad, true); !d.HasError() {
			t.Fatal("accepted noncanonical configuration")
		}
		if _, d := h.create(bad); !d.HasError() {
			t.Fatal("created noncanonical configuration")
		}
	}
	for _, atPlan := range []bool{true, false} {
		f.failNext(http.MethodGet, "/message-profiles", http.StatusForbidden, "forbidden", "")
		if atPlan {
			req := profilePlanRequest(t, h, "muster_message_profile", h.nullState(), cfg)
			plan, err := profileProtocol(t, f).PlanResourceChange(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			checkProfileDiagnostics(t, plan.Diagnostics, "403")
		} else {
			_, d := h.create(cfg)
			hasError(t, d, "403")
		}
		mu.Lock()
		wrote := stored != nil
		mu.Unlock()
		if wrote {
			t.Fatal("profile created without catalogue access")
		}
	}
	s, d := h.create(cfg)
	mustOK(t, d)
	read, d := h.read(s)
	mustOK(t, d)
	if !read.Raw.Equal(s.Raw) {
		t.Fatal("read lost the configured JSON spelling")
	}
	cfg["name"] = "Updated"
	s, d = h.update(s, cfg)
	mustOK(t, d)
	if stringAt(t, s, path.Root("name")).ValueString() != "Updated" || stringAt(t, s, path.Root("etag")).ValueString() != `"2"` {
		t.Fatal("rename not stored")
	}
	imported, d := h.importAndRead("MP1")
	mustOK(t, d)
	if stringAt(t, imported, path.Root("name")).ValueString() != "Updated" {
		t.Error("import")
	}
	_, d = h.importAndRead("MP0")
	hasError(t, d, "read-only")
	f.failNext(http.MethodGet, "/message-profiles/MP1", http.StatusNotFound, "not_found", "")
	gone, d := h.read(imported)
	mustOK(t, d)
	if !gone.Raw.IsNull() {
		t.Fatal("deleted profile still in state")
	}
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		f.failNext(http.MethodGet, "/message-profile-upgrade", status, "unavailable", "")
		if _, d := h.create(cfg); !d.HasError() {
			t.Errorf("create allowed after status %d", status)
		}
	}
	cfg["replacements"] = []any{map[string]any{"route_id": "RT1", "inherit": true, "profile_id": "MP2"}}
	hasError(t, h.validate(cfg, true), "Incomplete Message profile replacement")
}

const messageProfileResource = "muster_message_profile.this"

func operationsProfileConfig(name, blocks string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_message_profile" "this" {
  name = %q
  document = {
    blocks = [
      { id = "MB000000000001", kind = "heading", settings = jsonencode({ show_number = true }) },
      %s
    ]
    thread = jsonencode({ limit = 3 })
  }
}
`, name, blocks)
}

func TestAccMessageProfileLifecycle(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	const first = `{ id = "MB000000000002", kind = "labels", settings = jsonencode({ source = "group" }) },`
	const second = `{ id = "MB000000000003", kind = "labels", settings = jsonencode({ source = "group" }) },`
	initial := operationsProfileConfig(name, first)
	reordered := operationsProfileConfig(name+"-updated", second+"\n      "+first)
	removed := operationsProfileConfig(name+"-updated", second)
	var id string
	verify := func(blocks ...string) helperresource.TestCheckFunc {
		return func(*terraform.State) error {
			reply, err := c.GetMessageProfileWithResponse(cleanupContext(), id)
			if err != nil {
				return err
			}
			checkResponse(t, reply.HTTPResponse, reply.Body)
			if reply.JSON200 == nil || mark(reply.JSON200.ManagedBy) != "terraform" || len(reply.JSON200.Document.Blocks) != len(blocks)+1 {
				return fmt.Errorf("unexpected profile after update")
			}
			for i, want := range blocks {
				if reply.JSON200.Document.Blocks[i+1].Id != want {
					return fmt.Errorf("block %d lost its identity", i)
				}
			}
			return nil
		}
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			if id != "" {
				if _, status := objectJSON(t, c, "message-profiles", id); status != http.StatusNotFound {
					return fmt.Errorf("profile survived destroy: %d", status)
				}
			}
			return nil
		},
		Steps: []helperresource.TestStep{
			{Config: initial, Check: helperresource.ComposeTestCheckFunc(captureID(messageProfileResource, &id), verify("MB000000000002"))},
			{Config: initial, ResourceName: messageProfileResource, ImportState: true, ImportStateVerify: true},
			{Config: reordered, Check: verify("MB000000000003", "MB000000000002")},
			{Config: removed, Check: verify("MB000000000003")},
			{Config: removed, ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
	})
}

func TestAccMessageProfileCanonical(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	config := func(heading string, show bool, resetBlock, resetThread string) string {
		return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_message_profile" "this" {
  name = %q
  document = {
    blocks = [{id = %q, kind = "heading", settings = jsonencode({show_number = true})}]
    profile_channels = {
      telegram = {
        changes = [{id = %q, settings = jsonencode({show_number = %t}), reset = [%q]}]
        thread = jsonencode({limit = 3})
        reset_thread = [%q]
      }
    }
  }
}
`, name, heading, heading, show, resetBlock, resetThread)
	}
	const heading = "MB000000000001"
	initial := config(heading, false, "show_title", "format")
	changed := config(heading, true, "show_title", "format")
	lower := config(strings.ToLower(heading), false, "show_title", "format")
	thread := config(heading, false, "show_title", "limit")
	block := config(heading, false, "show_number", "format")
	idError := spaced("noncanonical public ID")
	conflict := spaced("cannot set and reset")
	empty := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	var id, tag string
	snapshot := func() string {
		read, err := c.GetMessageProfileWithResponse(cleanupContext(), id)
		if err != nil {
			t.Fatal(err)
		}
		checkResponse(t, read.HTTPResponse, read.Body)
		return *read.JSON200.Etag
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: lower, ExpectError: idError},
			{Config: thread, ExpectError: conflict},
			{Config: block, ExpectError: conflict},
			{Config: initial, Check: helperresource.ComposeTestCheckFunc(captureID(messageProfileResource, &id),
				func(*terraform.State) error { tag = snapshot(); return nil })},
			{Config: initial, ConfigPlanChecks: empty},
			{Config: lower, ExpectError: idError},
			{Config: thread, ExpectError: conflict},
			{Config: block, ExpectError: conflict},
			{PreConfig: func() {
				if snapshot() != tag {
					t.Fatal("rejected plan changed the profile")
				}
			}, Config: changed},
			{Config: changed, ConfigPlanChecks: empty},
		},
	})
}

func TestAccMessageProfileStaleTarget(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	var id string
	initial := operationsProfileConfig(name, `{ id = "MB000000000002", kind = "labels", settings = jsonencode({ source = "group" }) },`)
	remove := operationsProfileConfig(name, "")
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: initial, Check: captureID(messageProfileResource, &id)},
			{Config: remove, ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				changeBetweenPlanAndApply(func() {
					read, err := c.GetMessageProfileWithResponse(cleanupContext(), id)
					if err != nil {
						t.Fatal(err)
					}
					checkResponse(t, read.HTTPResponse, read.Body)
					edit, err := c.UpdateMessageProfileWithResponse(cleanupContext(), id, &gen.UpdateMessageProfileParams{IfMatch: *read.JSON200.Etag},
						gen.UpdateMessageProfileInput{Name: new(name + "-changed")})
					if err != nil {
						t.Fatal(err)
					}
					checkResponse(t, edit.HTTPResponse, edit.Body)
				}),
			}}, ExpectError: spaced("changed in Muster since Terraform last read it")},
			{PreConfig: func() {
				read, err := c.GetMessageProfileWithResponse(cleanupContext(), id)
				if err != nil {
					t.Fatal(err)
				}
				checkResponse(t, read.HTTPResponse, read.Body)
				if read.JSON200.Name != name+"-changed" || len(read.JSON200.Document.Blocks) != 2 {
					t.Fatal("failed change wrote part of the profile")
				}
			}, Config: initial},
			{Config: remove},
		},
	})
}

// Breaking either dependency leaves the target ETag unchanged. Destroy has
// no planned attributes, so this also tests that the CLI carries private data.
func TestAccMessageProfileStaleDestroy(t *testing.T) {
	for _, drift := range []string{"new_route", "default"} {
		t.Run(drift, func(t *testing.T) {
			c := accTest(t)
			name := "tf-acc-" + randomString(8)
			var profile, route, etag, routeTag string
			var audit string
			var next string
			if drift == "default" {
				org := keepOrganization(t, c)
				next = builtinProfileID(t, c, "compact")
				if next == *org.DefaultMessageProfileId {
					next = builtinProfileID(t, c, "detailed")
				}
			}
			helperresource.Test(t, helperresource.TestCase{
				ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
				Steps: []helperresource.TestStep{
					{Config: operationsProfileConfig(name, ""), Check: captureID(messageProfileResource, &profile)},
					{Config: acctest.ProviderConfig, ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(messageProfileResource, plancheck.ResourceActionDestroy),
						changeBetweenPlanAndApply(func() {
							obj, status := objectJSON(t, c, "message-profiles", profile)
							if status != http.StatusOK {
								t.Fatalf("read profile before drift: %d", status)
							}
							etag = obj["etag"].(string)
							audit = latestProfileAudit(t, c, profile)
							if drift == "default" {
								changeOrganization(t, c, func(in *gen.OrganizationInput) { in.DefaultMessageProfileId = &next })
								return
							}
							route = createRoute(t, c, name)
							changeRoute(t, c, route, func(in map[string]any) { in["message_profile"] = map[string]any{"profile_id": profile} })
							_, routeTag = readRoute(t, c, route)
						}),
					}}, ExpectError: spaced("Muster answered 409")},
					{PreConfig: func() {
						obj, status := objectJSON(t, c, "message-profiles", profile)
						if status != http.StatusOK || obj["etag"] != etag || obj["managed_by"] != "terraform" || latestProfileAudit(t, c, profile) != audit {
							t.Fatal("stale destroy changed the profile")
						}
						if route != "" {
							got, tag := readRoute(t, c, route)
							if tag != routeTag || got["message_profile"].(map[string]any)["profile_id"] != profile {
								t.Fatal("stale destroy changed the new dependent Route")
							}
							changeRoute(t, c, route, func(in map[string]any) { in["message_profile"] = map[string]any{"profile_id": nil} })
						}
					}, Config: acctest.ProviderConfig},
				},
			})
		})
	}
}

func TestAccMessageProfileBulkDestroy(t *testing.T) {
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	first := createRoute(t, c, name+"-first")
	second := createRoute(t, c, name+"-second")
	target := builtinProfileID(t, c, "compact")
	var id string
	cfg := strings.Replace(operationsProfileConfig(name, ""), "  document = {", fmt.Sprintf(`  replacements = [
    { route_id = %q, inherit = true },
    { route_id = %q, profile_id = %q }
  ]
  document = {`, first, second, target), 1)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: cfg, Check: captureID(messageProfileResource, &id)},
			{PreConfig: func() {
				for _, route := range []string{first, second} {
					changeRoute(t, c, route, func(in map[string]any) {
						in["message_profile"] = map[string]any{"profile_id": id}
						in["managed_by"] = "other"
					})
				}
			}, Config: acctest.ProviderConfig, Check: func(*terraform.State) error {
				if _, status := objectJSON(t, c, "message-profiles", id); status != http.StatusNotFound {
					return fmt.Errorf("profile survived deletion: %d", status)
				}
				for route, want := range map[string]any{first: nil, second: target} {
					got, _ := readRoute(t, c, route)
					if got["message_profile"].(map[string]any)["profile_id"] != want || got["managed_by"] != "other" {
						return fmt.Errorf("incorrect assignment or mark on %s", route)
					}
				}
				return nil
			}},
		},
	})
}

func TestAccMessageProfileTransferAndOwner(t *testing.T) {
	for _, address := range []string{routeResource, defaultRouteResource} {
		t.Run(address, func(t *testing.T) { testMessageProfileOwner(t, address) })
	}
}

func testMessageProfileOwner(t *testing.T, address string) {
	t.Helper()
	c := accTest(t)
	name := "tf-acc-" + randomString(8)
	first, second := createTeam(t, c), createTeam(t, c)
	var route, profile string
	var selectProfile func()
	config := func(body string) string { return routeHCL(name, name, body) }
	if address == defaultRouteResource {
		original := keepDefaultRoute(t, c)
		route = original["id"].(string)
		config = defaultRouteHCL
		selectProfile = func() {
			changeRoute(t, c, route, func(in map[string]any) {
				in["owning_team_id"] = first
				in["message_profile"] = map[string]any{"profile_id": profile}
			})
		}
		t.Cleanup(func() {
			changeRoute(t, c, route, func(in map[string]any) {
				in["owning_team_id"] = original["owning_team_id"]
				in["message_profile"] = original["message_profile"]
			})
		})
	} else {
		deleteRouteLater(t, c, &route)
	}
	initial := operationsProfileConfig(name, "") + fmt.Sprintf(`
data "muster_team" "next" { id = %q }
`, second)
	transfer := strings.Replace(initial, "  document = {", fmt.Sprintf("  owning_team_id = %q\n  document = {", first), 1)
	assigned := config(fmt.Sprintf(`
  owning_team_id = %q
  message_profile = {
    profile_id = muster_message_profile.this.id
    route_override = {thread = jsonencode({limit = 2})}
  }
`, first))
	replaced := config(`
  owning_team_id = data.muster_team.next.id
  message_profile = {inherit = true}
`)
	invalid := strings.Replace(replaced, "data.muster_team.next.id", "lower(data.muster_team.next.id)", 1)
	var tag, audit string
	var before map[string]any
	empty := helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: initial, Check: captureID(messageProfileResource, &profile)},
			{PreConfig: selectProfile, Config: initial + assigned, Check: helperresource.ComposeTestCheckFunc(
				captureID(address, &route),
				checkRoute(t, c, &route, func(r map[string]any) error {
					before = r
					p := r["message_profile"].(map[string]any)
					if p["profile_id"] != profile || r["owning_team_id"] != first || jsonValue(p["route_override"]) != `{"thread":{"limit":2}}` {
						return fmt.Errorf("missing initial assignment")
					}
					return nil
				}))},
			{Config: transfer + assigned, Check: checkRoute(t, c, &route, func(r map[string]any) error {
				p, err := c.GetMessageProfileWithResponse(cleanupContext(), profile)
				if err != nil {
					return err
				}
				checkResponse(t, p.HTTPResponse, p.Body)
				if mark(p.JSON200.OwningTeamId) != first || mark(p.JSON200.ManagedBy) != "terraform" || jsonValue(before) != jsonValue(r) {
					return fmt.Errorf("transfer changed a compatible Route or failed to change profile owner")
				}
				return nil
			})},
			{Config: transfer + assigned, ConfigPlanChecks: empty},
			{PreConfig: func() {
				before, tag = readRoute(t, c, route)
				audit = latestProfileAudit(t, c, route)
			}, Config: transfer + invalid, ExpectError: spaced("Noncanonical owning Team ID")},
			{PreConfig: func() { checkRefusedAssignment(t, c, before, tag, audit) }, Config: transfer + replaced, Check: checkRoute(t, c, &route, func(r map[string]any) error {
				p := r["message_profile"].(map[string]any)
				if r["owning_team_id"] != second || p["profile_id"] != nil || p["route_override"] != nil || r["managed_by"] != "terraform" {
					return fmt.Errorf("owner and replacement were not committed together")
				}
				return nil
			})},
			{Config: transfer + replaced, ConfigPlanChecks: empty},
		},
	})
}
