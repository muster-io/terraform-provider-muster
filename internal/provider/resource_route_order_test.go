// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

func routeIDs(ids ...string) map[string]any {
	list := make([]any, len(ids))
	for i, id := range ids {
		list[i] = id
	}
	return map[string]any{"route_ids": list}
}

// TestRouteOrderResource_lifecycle: the order is written with the ETag of the list read right before it; a move in
// Muster of the Routes of the state stops the update with the error of C-33.FR-8 without a write, while a Route
// created or deleted since does not; a Route missing from the list, or one unknown to Muster, is named; and the
// destroy writes nothing.
func TestRouteOrderResource_lifecycle(t *testing.T) {
	f := newFakeRouting(t)
	a, b, c := f.putRoute("a", nil), f.putRoute("b", nil), f.putRoute("c", nil)
	h := fakeHarness(t, "muster_route_order", f.fakeMuster)
	state, diags := h.create(routeIDs(c, a, b))
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPut)
	if w.ifMatch != `"4"` || jsonText(t, w.body["route_ids"]) != jsonText(t, []string{c, a, b}) ||
		strings.Join(f.order, " ") != strings.Join([]string{c, a, b}, " ") {
		t.Fatalf("create %+v, order %v", w, f.order)
	}
	if stringAt(t, state, path.Root("etag")).ValueString() != `"5"` {
		t.Fatalf("state %v", state.Raw)
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v", refreshed.Raw)
	}

	// A Route created and one deleted since: the update takes the list's new ETag.
	d := f.putRoute("d", nil)
	f.mu.Lock()
	f.order = slices.DeleteFunc(f.order, func(id string) bool { return id == b })
	delete(f.objects, b)
	f.listVersion++
	f.mu.Unlock()
	state, diags = h.update(state, routeIDs(d, a, c))
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); w.ifMatch != `"7"` || strings.Join(f.order, " ") != d+" "+a+" "+c {
		t.Fatalf("update %+v, order %v", w, f.order)
	}

	// A move in Muster since the refresh stops the update without a write.
	f.changeOrder(a, d, c)
	writes := f.writeCount()
	_, diags = h.update(state, routeIDs(c, a, d))
	hasError(t, diags, `Route order "Routes" changed in Muster since Terraform last read it`)
	if f.writeCount() != writes {
		t.Fatal("the update wrote")
	}
	state, diags = h.read(state)
	mustOK(t, diags)

	// A Route made in the web UI, missing from the list, and an id that names nothing.
	e := f.putRoute("made by hand", nil)
	_, diags = h.update(state, routeIDs(a, d, c, "RT00000000NONE"))
	errorAt(t, diags, path.Root("route_ids"), `missing from route_ids: "made by hand" (`+e+")")
	hasError(t, diags, "unknown to Muster: RT00000000NONE")
	f.failNext(http.MethodPut, "/route-order", http.StatusUnprocessableEntity, "validation_failed", "/route_ids")
	_, diags = h.update(state, routeIDs(a, d, c, e))
	errorAt(t, diags, path.Root("route_ids"), "invalid_format")

	// The Default route in the list is refused before any write.
	writes = f.writeCount()
	_, diags = h.update(state, routeIDs(a, d, c, e, fakeDefaultRoute))
	errorAt(t, diags, path.Root("route_ids").AtListIndex(4), `is the Default route "Default"`)
	if f.writeCount() != writes {
		t.Fatal("the update wrote")
	}

	writes = f.writeCount()
	mustOK(t, h.delete(state))
	if f.writeCount() != writes {
		t.Fatal("the destroy wrote")
	}
	imported, diags := h.importAndRead("anything")
	mustOK(t, diags)
	if got := attribute[types.List](t, imported, path.Root("route_ids")); len(got.Elements()) != 4 {
		t.Fatalf("imported %s", got)
	}
}

// TestRouteOrderResource_modifyPlan: the Default route in route_ids is refused by the plan when its id is known; the
// unknown ids of Routes still to be created pass.
func TestRouteOrderResource_modifyPlan(t *testing.T) {
	f := newFakeRouting(t)
	a := f.putRoute("a", nil)
	h := fakeHarness(t, "muster_route_order", f.fakeMuster)
	_, err := h.modifyPlan(h.nullState(), routeIDs(a, fakeDefaultRoute))
	if err == nil || !strings.Contains(err.Error(), "The Default route is not in the Route order") {
		t.Fatalf("plan error %v", err)
	}
	// An id that Muster reads as a known Route's but writes otherwise would read as a change after every apply.
	lower := strings.ToLower(strings.ReplaceAll(a, "0", "O"))
	_, err = h.modifyPlan(h.nullState(), routeIDs(lower))
	if err == nil || !strings.Contains(err.Error(), lower+` names the Route "a", whose public_id Muster writes as `+
		a) {
		t.Fatalf("plan error %v", err)
	}
	_, err = h.modifyPlan(h.nullState(), routeIDs(strings.ToLower(fakeDefaultRoute)))
	if err == nil || !strings.Contains(err.Error(), "The Default route is not in the Route order") {
		t.Fatalf("plan error %v", err)
	}
	cfg := map[string]any{"route_ids": []any{unknownString, a}}
	if _, err := h.modifyPlan(h.nullState(), cfg); err != nil {
		t.Fatal(err)
	}
	cfg = map[string]any{"route_ids": []any{unknownString}}
	writes := f.writeCount()
	if _, err := h.modifyPlan(h.nullState(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := h.modifyPlan(h.nullState(), map[string]any{"route_ids": tftypes.NewValue(
		tftypes.List{ElementType: tftypes.String}, tftypes.UnknownValue)}); err != nil {
		t.Fatal(err)
	}
	f.failNext(http.MethodGet, "/routes", http.StatusForbidden, "forbidden", "")
	if _, err := h.modifyPlan(h.nullState(), routeIDs(a)); err == nil || !strings.Contains(err.Error(),
		`Cannot read Route order "Routes"`) {
		t.Fatalf("plan error %v", err)
	}
	if f.writeCount() != writes {
		t.Fatal("the plan wrote")
	}
	f.failNext(http.MethodGet, "/routes", http.StatusForbidden, "forbidden", "")
	_, diags := h.read(h.state(routeIDs(a)))
	hasError(t, diags, "Muster answered 403")
	f.failNext(http.MethodGet, "/routes", http.StatusForbidden, "forbidden", "")
	_, diags = h.create(routeIDs(a))
	hasError(t, diags, `Cannot read Route order "Routes"`)
}

// The acceptance tests, against muster dev.

const routeOrderResource = "muster_route_order.this"

// routeOrder is the public_ids of the Routes of muster dev but the Default route, in evaluation order, and the ETag
// of the list.
func routeOrder(t *testing.T, c *client.Client) ([]string, string) {
	t.Helper()
	resp, err := c.ListRoutesWithResponse(cleanupContext(), &gen.ListRoutesParams{})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	ids := []string{}
	for _, r := range resp.JSON200.Items {
		if !r.IsDefault {
			ids = append(ids, r.Id)
		}
	}
	return ids, client.ETag(resp.HTTPResponse)
}

// reorder sets the order of the Routes through the API.
func reorder(t *testing.T, c *client.Client, ids []string) {
	t.Helper()
	_, etag := routeOrder(t, c)
	resp, err := c.ReorderRoutesWithResponse(cleanupContext(), &gen.ReorderRoutesParams{IfMatch: etag},
		gen.RouteOrder{RouteIds: append([]string{}, ids...)})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

// keepRouteOrder puts the Routes that exist now back in their order when the test ends, after the test's own are
// gone, and returns them: later tests and the next run find the order they left.
func keepRouteOrder(t *testing.T, c *client.Client) []string {
	t.Helper()
	before, _ := routeOrder(t, c)
	t.Cleanup(func() {
		now, _ := routeOrder(t, c)
		var kept, rest []string
		for _, id := range before {
			if strings.Contains(strings.Join(now, " "), id) {
				kept = append(kept, id)
			}
		}
		for _, id := range now {
			if !strings.Contains(strings.Join(before, " "), id) {
				rest = append(rest, id)
			}
		}
		reorder(t, c, append(kept, rest...))
	})
	return before
}

// createRoute creates a Route through the API, deleted when the test ends.
func createRoute(t *testing.T, c *client.Client, name string) string {
	t.Helper()
	profiles := routeProfiles(t, c)
	in := roundTrip[gen.RouteInput](t, map[string]any{"name": name,
		"matchers":  []any{map[string]any{"label": "tf_acc", "op": "=", "value": name}},
		"group_key": profiles["paging"]["group_key"], "policy": profiles["paging"]["policy"]})
	resp, err := c.CreateRouteWithResponse(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	id := resp.JSON201.Id
	t.Cleanup(func() {
		_, _ = c.DeleteRouteWithResponse(cleanupContext(), id, &gen.DeleteRouteParams{})
	})
	return id
}

// routeOrderConfig is a Route for each key of order, such as a, b and c, and their order, then the Routes of others,
// which the test did not make.
func routeOrderConfig(slug string, order []string, others []string) string {
	config := acctest.ProviderConfig
	for _, key := range order {
		config += fmt.Sprintf(`
resource "muster_route" %q {
  name     = "%s-%s"
  matchers = [{ label = "tf_acc", op = "=", value = "%s-%s" }]
}
`, key, slug, key, slug, key)
	}
	ids := make([]string, 0, len(order)+len(others))
	for _, key := range order {
		ids = append(ids, "muster_route."+key+".id")
	}
	for _, id := range others {
		ids = append(ids, fmt.Sprintf("%q", id))
	}
	return config + fmt.Sprintf(`
resource "muster_route_order" "this" {
  route_ids = [%s]
}
`, strings.Join(ids, ", "))
}

// expectOrder checks that the Routes of muster dev stand in Muster in the order of keys, then others, and that the
// state reads it.
func expectOrder(t *testing.T, c *client.Client, ids map[string]*string, keys []string, others []string) helperresource.TestCheckFunc {
	return func(s *terraform.State) error {
		want := make([]string, 0, len(keys)+len(others))
		for _, k := range keys {
			want = append(want, *ids[k])
		}
		want = append(want, others...)
		got, _ := routeOrder(t, c)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			return fmt.Errorf("the Routes stand in the order %v, want %v", got, want)
		}
		r := s.RootModule().Resources[routeOrderResource]
		for i, id := range want {
			if r.Primary.Attributes[fmt.Sprintf("route_ids.%d", i)] != id {
				return fmt.Errorf("route_ids %v, want %v", r.Primary.Attributes, want)
			}
		}
		return nil
	}
}

// TestAccRouteOrder_basic: the order of three Routes created in the same apply applies without a 412 and reads back;
// a new order moves them; a Route created through the API makes the next apply fail with an error that names it; a
// move through the API between the plan and the apply stops the apply with the error of C-33.FR-8; the Default route
// in the list is refused by the provider's plan; and a Route removed from the configuration with its id applies in
// one apply (C-33.FR-8, FR-16, AC-11).
func TestAccRouteOrder_basic(t *testing.T) {
	c := accTest(t)
	others := keepRouteOrder(t, c)
	slug := "tf-acc-" + randomString(8)
	var a, b, cr, fourth string
	for _, id := range []*string{&a, &b, &cr} {
		deleteRouteLater(t, c, id)
	}
	ids := map[string]*string{"a": &a, "b": &b, "c": &cr}
	defaultID := defaultRouteID(t, c)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             helperresource.ComposeTestCheckFunc(routeGone(c, &a), routeGone(c, &b), routeGone(c, &cr)),
		Steps: []helperresource.TestStep{
			{
				Config: routeOrderConfig(slug, []string{"c", "a", "b"}, others),
				Check: helperresource.ComposeTestCheckFunc(captureID("muster_route.a", &a),
					captureID("muster_route.b", &b), captureID("muster_route.c", &cr),
					expectOrder(t, c, ids, []string{"c", "a", "b"}, others),
					helperresource.TestCheckResourceAttrSet(routeOrderResource, "etag")),
			},
			{
				Config: routeOrderConfig(slug, []string{"b", "c", "a"}, others),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(routeOrderResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction("muster_route.a", plancheck.ResourceActionNoop),
				}},
				Check: expectOrder(t, c, ids, []string{"b", "c", "a"}, others),
			},
			{
				PreConfig: func() { fourth = createRoute(t, c, slug+"-fourth") },
				Config:    routeOrderConfig(slug, []string{"b", "c", "a"}, others),
				ExpectError: regexp.MustCompile(`(?s)route_set_mismatch.*missing from route_ids:\s+"` + slug +
					`-fourth"`),
			},
			{
				PreConfig: func() {
					if _, err := c.DeleteRouteWithResponse(t.Context(), fourth, &gen.DeleteRouteParams{}); err != nil {
						t.Fatal(err)
					}
				},
				Config: routeOrderConfig(slug, []string{"a", "b", "c"}, others),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					changeBetweenPlanAndApply(func() {
						reorder(t, c, append([]string{cr, b, a}, others...))
					}),
				}},
				ExpectError: regexp.MustCompile(`Route order "Routes" changed in Muster since Terraform last read it`),
			},
			{
				Config:      routeOrderConfig(slug, []string{"a", "b", "c"}, append([]string{defaultID}, others...)),
				ExpectError: regexp.MustCompile(`(?s)The Default route is not in the Route order.*` + defaultID),
			},
			{
				Config: routeOrderConfig(slug, []string{"a", "b", "c"}, others),
				Check:  expectOrder(t, c, ids, []string{"a", "b", "c"}, others),
			},
			{
				// The Route c and its id leave the configuration in one apply: Terraform updates the order before it
				// destroys c, which the order sends after the listed Routes.
				Config: routeOrderConfig(slug, []string{"a", "b"}, others),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(routeOrderResource, plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction("muster_route.c", plancheck.ResourceActionDestroy),
				}},
				Check: helperresource.ComposeTestCheckFunc(routeGone(c, &cr),
					expectOrder(t, c, ids, []string{"a", "b"}, others)),
			},
		},
	})
}

// TestAccRouteOrder_import: imported by any id, the order plans without changes (C-33.FR-9, AC-7).
func TestAccRouteOrder_import(t *testing.T) {
	c := accTest(t)
	others := keepRouteOrder(t, c)
	slug := "tf-acc-" + randomString(8)
	var a, b, cr string
	for _, id := range []*string{&a, &b, &cr} {
		deleteRouteLater(t, c, id)
	}
	config := routeOrderConfig(slug, []string{"b", "a", "c"}, others)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             helperresource.ComposeTestCheckFunc(routeGone(c, &a), routeGone(c, &b), routeGone(c, &cr)),
		Steps: []helperresource.TestStep{
			{Config: config, Check: helperresource.ComposeTestCheckFunc(captureID("muster_route.a", &a),
				captureID("muster_route.b", &b), captureID("muster_route.c", &cr))},
			{Config: config, ResourceName: routeOrderResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID, ImportStateId: "anything"},
			{Config: config, ResourceName: routeOrderResource, ImportState: true, ImportStateId: "order",
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "etag"},
		},
	})
}
