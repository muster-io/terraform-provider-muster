// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

func outboundPolicyHarness(t *testing.T) *harness {
	return newHarness(t, "muster_outbound_policy", "/organization/outbound-policy", map[string]any{
		"policy": "standard", "allowed": []any{"127.0.0.0/8"}, "denied": []any{},
		"always_blocked": []any{"169.254.0.0/16"}, "managed_by": nil,
	})
}

func TestOutboundPolicyResource(t *testing.T) {
	h := outboundPolicyHarness(t)
	for _, name := range []string{"policy", "allowed", "denied"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsOptional() || !a.IsComputed() {
			t.Errorf("%s is not optional and computed", name)
		}
	}
	for _, name := range []string{"always_blocked", "id", "managed_by"} {
		if _, ok := h.sch.Attributes[name]; ok {
			t.Errorf("%s is an attribute", name)
		}
	}

	state, diags := h.create(map[string]any{"denied": []any{"blocked.example.org"}})
	mustOK(t, diags)
	w := h.fake.lastWrite()
	if w.ifMatch != `"1"` || fmt.Sprint(w.body) !=
		"map[allowed:[127.0.0.0/8] denied:[blocked.example.org] managed_by:terraform policy:standard]" {
		t.Fatalf("adopted with %s: %v", w.ifMatch, w.body)
	}
	allowed := attribute[types.List](t, state, path.Root("allowed"))
	if len(allowed.Elements()) != 1 {
		t.Fatalf("allowed %s not read into the state", allowed)
	}

	h.fake.set("policy", "strict")
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("policy")); got.ValueString() != "strict" {
		t.Fatalf("policy %s after a refresh", got)
	}
	state, diags = h.update(state, map[string]any{"policy": "standard", "allowed": []any{}})
	mustOK(t, diags)
	if w := h.fake.lastWrite(); fmt.Sprint(w.body) !=
		"map[allowed:[] denied:[blocked.example.org] managed_by:terraform policy:standard]" || w.ifMatch != `"3"` {
		t.Fatalf("update wrote %v with %s", w.body, w.ifMatch)
	}

	diags = h.delete(state)
	mustOK(t, diags)
	if w := h.fake.lastWrite(); fmt.Sprint(w.body) != "map[allowed:[] denied:[blocked.example.org] "+
		"managed_by:<nil> policy:standard]" {
		t.Fatalf("release wrote %v", w.body)
	}
	if got := warningSummaries(diags); len(got) != 1 ||
		got[0] != "Outbound address policy stays in Muster; Terraform no longer manages it." {
		t.Fatalf("warnings %q", got)
	}

	state, diags = h.importAndRead("anything")
	mustOK(t, diags)
	if got := stringAt(t, state, path.Root("policy")); got.ValueString() != "standard" {
		t.Fatalf("imported policy %s", got)
	}

	h.fake.failNext(http.MethodPut, http.StatusUnprocessableEntity, "/allowed/1")
	_, diags = h.update(state, map[string]any{"allowed": []any{"127.0.0.0/8", "not an address"}})
	errorAt(t, diags, path.Root("allowed").AtListIndex(1), "invalid_format")
	h.fake.failNext(http.MethodGet, http.StatusInternalServerError, "")
	h.fake.failNext(http.MethodGet, http.StatusInternalServerError, "")
	h.fake.failNext(http.MethodGet, http.StatusInternalServerError, "")
	h.fake.failNext(http.MethodGet, http.StatusInternalServerError, "")
	h.fake.failNext(http.MethodGet, http.StatusInternalServerError, "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Outbound address policy "standard"`)
}

const outboundPolicyResource = "muster_outbound_policy.this"

func readOutboundPolicy(t *testing.T, c *client.Client) (*gen.OutboundPolicy, string) {
	t.Helper()
	resp, err := c.GetOutboundPolicyWithResponse(cleanupContext())
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	return resp.JSON200, client.ETag(resp.HTTPResponse)
}

// keepOutboundPolicy puts the policy back as it is now, without a mark, when the test ends: the fakes of muster dev
// need the loopback network it allows.
func keepOutboundPolicy(t *testing.T, c *client.Client) *gen.OutboundPolicy {
	t.Helper()
	before, _ := readOutboundPolicy(t, c)
	t.Cleanup(func() {
		_, etag := readOutboundPolicy(t, c)
		in := gen.OutboundPolicy{Policy: before.Policy, Allowed: before.Allowed, Denied: before.Denied}
		in.ManagedBy.SetNull()
		resp, err := c.UpdateOutboundPolicyWithResponse(cleanupContext(), &gen.UpdateOutboundPolicyParams{IfMatch: etag},
			in)
		if err != nil {
			t.Fatal(err)
		}
		checkResponse(t, resp.HTTPResponse, resp.Body)
	})
	return before
}

func outboundPolicyConfig(policy gen.OutboundPolicyPolicy, allowed, denied []string) string {
	return acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_outbound_policy" "this" {
  policy  = %q
  allowed = %s
  denied  = %s
}
`, policy, hclList(allowed), hclList(denied))
}

// TestAccOutboundPolicy_basic: the policy is adopted, changed, and left in Muster by its destroy, which clears only
// managed_by (C-33.FR-14, AC-2); always_blocked is not an attribute (C-33.FR-7).
func TestAccOutboundPolicy_basic(t *testing.T) {
	c := accTest(t)
	before := keepOutboundPolicy(t, c)
	allowed := append(slices.Clone(before.Allowed), "10.99.0.0/16")
	var applied *gen.OutboundPolicy
	check := func(denied []string) helperresource.TestCheckFunc {
		return func(*terraform.State) error {
			p, _ := readOutboundPolicy(t, c)
			if markedBy(p.ManagedBy) != "terraform" || !slices.Equal(p.Allowed, allowed) ||
				!slices.Equal(p.Denied, denied) || p.Policy != before.Policy {
				return fmt.Errorf("policy %+v", p)
			}
			applied = p
			return nil
		}
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{
				Config: outboundPolicyConfig(before.Policy, allowed, []string{"blocked.example.org"}),
				Check: helperresource.ComposeTestCheckFunc(check([]string{"blocked.example.org"}),
					noAttributes(outboundPolicyResource, "always_blocked", "id", "managed_by")),
			},
			{
				Config: outboundPolicyConfig(before.Policy, allowed, []string{"*.blocked.example.org"}),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(outboundPolicyResource, plancheck.ResourceActionUpdate),
				}},
				Check: check([]string{"*.blocked.example.org"}),
			},
		},
		CheckDestroy: func(*terraform.State) error {
			p, _ := readOutboundPolicy(t, c)
			if markedBy(p.ManagedBy) != "null" {
				return fmt.Errorf("managed_by %s after the destroy", markedBy(p.ManagedBy))
			}
			return sameJSON(t, "the Outbound address policy", applied, p, "managed_by", "etag")
		},
	})
}

// TestAccOutboundPolicy_invalidAllowed: the provider accepts any string as an allowed entry, and Muster refuses one
// that is no network, address, host name or domain with invalid_format at /allowed/1, which the provider reports at
// allowed[1] and the CLI at that entry's line (C-33.FR-7).
func TestAccOutboundPolicy_invalidAllowed(t *testing.T) {
	c := accTest(t)
	before := keepOutboundPolicy(t, c)
	_, diags := liveHarness(t, "muster_outbound_policy", c).create(map[string]any{
		"allowed": []any{"127.0.0.0/8", "not an address"}})
	errorAt(t, diags, path.Root("allowed").AtListIndex(1), "(invalid_format)")
	config := acctest.ProviderConfig + fmt.Sprintf(`
resource "muster_outbound_policy" "this" {
  policy = %q
  allowed = [
    "127.0.0.0/8",
    "not an address",
  ]
  denied = %s
}
`, before.Policy, hclList(before.Denied))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: config, PlanOnly: true, ExpectNonEmptyPlan: true},
			{
				Config: config,
				ExpectError: regexp.MustCompile(
					`(?s)Cannot update Outbound address policy.*\d+:\s+"not an address",.*\(invalid_format\)`),
			},
		},
	})
}

// TestAccOutboundPolicy_import: imported with any id, the policy plans without changes (C-33.FR-9, AC-7).
func TestAccOutboundPolicy_import(t *testing.T) {
	c := accTest(t)
	before := keepOutboundPolicy(t, c)
	config := outboundPolicyConfig(before.Policy, before.Allowed, []string{"import.example.org"})
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		Steps: []helperresource.TestStep{
			{Config: config},
			{
				Config:          config,
				ResourceName:    outboundPolicyResource,
				ImportState:     true,
				ImportStateKind: helperresource.ImportBlockWithID,
				ImportStateId:   "outbound-policy",
			},
			{
				Config:                               config,
				ResourceName:                         outboundPolicyResource,
				ImportState:                          true,
				ImportStateId:                        "anything",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "etag",
			},
		},
	})
}
