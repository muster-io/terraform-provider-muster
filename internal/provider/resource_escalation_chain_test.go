// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
)

// The step kinds that take an importance, and those that take working_hours_only and a Severity condition.
var (
	fakePagingKinds  = []any{"page_on_call", "page_people"}
	fakeSendingKinds = []any{"page_on_call", "page_people", "page_team", "call", "webhook"}
)

// applyChainWrite stores a write of an Escalation chain as Muster reads it back: an omitted description or owner
// keeps the stored one, none on create, and each step reads its number and the defaults of its kind, a call without
// a gateway the only one.
func applyChainWrite(o, body map[string]any, creating bool) {
	o["name"] = body["name"]
	for k, empty := range map[string]any{"description": "", "owning_team_id": nil, "managed_by": nil} {
		if v, ok := body[k]; ok {
			o[k] = v
		} else if creating {
			o[k] = empty
		}
	}
	steps := []any{}
	for i, s := range body["steps"].([]any) {
		step := s.(map[string]any)
		step["number"] = i + 1
		if slices.Contains(fakePagingKinds, step["kind"]) && step["importance"] == nil {
			step["importance"] = "normal"
		}
		if slices.Contains(fakeSendingKinds, step["kind"]) {
			if step["working_hours_only"] == nil {
				step["working_hours_only"] = false
			}
			if step["severity_condition"] == nil {
				step["severity_condition"] = "any"
			}
		}
		if step["kind"] == "call" && step["gateway_id"] == nil {
			step["gateway_id"] = fakeGateway
		}
		steps = append(steps, step)
	}
	o["steps"] = steps
	o["owning_team"] = nil
	o["referrers"] = map[string]any{"routes": []any{}, "teams": []any{}}
	o["destinations"], o["warnings"] = []any{}, []any{}
}

func (f *fakeRouting) createChain(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.body(r)
	id := f.newID("EC")
	o := map[string]any{"id": id, "created_at": "2026-11-29T10:00:00Z"}
	applyChainWrite(o, body, true)
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	fakeJSON(w, http.StatusCreated, f.etag(id), o)
}

// chainObject serves the reads, updates and deletes of a chain; a chain with in_use refuses its delete.
func (f *fakeRouting) chainObject(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	o, ok := f.objects[id]
	if !ok || !strings.HasPrefix(id, "EC") {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	ifMatch := r.Header.Get("If-Match")
	switch r.Method {
	case http.MethodGet:
		fakeJSON(w, http.StatusOK, f.etag(id), o)
	case http.MethodPut:
		body := f.body(r)
		if ifMatch != f.etag(id) {
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		}
		applyChainWrite(o, body, false)
		f.version[id]++
		o["etag"] = f.etag(id)
		fakeJSON(w, http.StatusOK, f.etag(id), o)
	case http.MethodDelete:
		f.body(r)
		switch {
		case ifMatch != "" && ifMatch != f.etag(id):
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
		case o["in_use"] == true:
			fakeProblem(w, http.StatusConflict, "chain_in_use", "")
		default:
			delete(f.objects, id)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		fakeProblem(w, http.StatusMethodNotAllowed, "method", "")
	}
}

// chainConfig is a chain of every step kind, each with the fields of its kind only.
var chainConfig = map[string]any{"name": "Payments", "owning_team_id": "TM1", "steps": []any{
	map[string]any{"kind": "page_on_call", "schedule_id": "SC1"},
	map[string]any{"kind": "wait", "wait_seconds": 600},
	map[string]any{"kind": "page_people", "user_ids": []any{"SR1", "SR2"}, "importance": "important"},
	map[string]any{"kind": "page_team", "everyone": "here", "severity_condition": "critical"},
	map[string]any{"kind": "call", "call_target": "people", "user_ids": []any{"SR1"}, "working_hours_only": true},
	map[string]any{"kind": "webhook", "destination_id": "DS1"},
	map[string]any{"kind": "repeat", "repeat_from": 1, "repeat_times": 2},
}}

func TestEscalationChainResource_schema(t *testing.T) {
	h := fakeHarness(t, "muster_escalation_chain", newFakeRouting(t).fakeMuster)
	for _, name := range []string{"name", "steps"} {
		if a := h.sch.Attributes[name]; a == nil || !a.IsRequired() {
			t.Errorf("%s is not required", name)
		}
	}
	for _, name := range []string{"referrers", "destinations", "warnings", "owning_team", "managed_by",
		"created_at"} {
		if _, ok := h.sch.Attributes[name]; ok {
			t.Errorf("%s is an attribute", name)
		}
	}
	steps := h.sch.Attributes["steps"].(schema.ListNestedAttribute).NestedObject.Attributes
	for _, name := range []string{"importance", "gateway_id", "working_hours_only", "severity_condition"} {
		if a := steps[name]; a == nil || !a.IsOptional() || !a.IsComputed() {
			t.Errorf("steps.%s is not optional with a default", name)
		}
	}
	for _, name := range []string{"number", "schedule", "users", "team", "gateway", "destination"} {
		if _, ok := steps[name]; ok {
			t.Errorf("steps.%s is an attribute", name)
		}
	}
}

// TestEscalationChainResource_lifecycle: the create sends each step with the fields of its kind only, marked
// managed_by terraform, and the state reads the defaults Muster gives; the update sends the ETag of the state and
// clears the owner; a step changed in Muster shows on the refresh.
func TestEscalationChainResource_lifecycle(t *testing.T) {
	f := newFakeRouting(t)
	h := fakeHarness(t, "muster_escalation_chain", f.fakeMuster)
	state, diags := h.create(chainConfig)
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPost)
	if w.body["managed_by"] != "terraform" || w.body["owning_team_id"] != "TM1" || w.body["description"] != "" ||
		jsonText(t, w.body["steps"]) != `[{"kind":"page_on_call","schedule_id":"SC1"},`+
			`{"kind":"wait","wait_seconds":600},`+
			`{"importance":"important","kind":"page_people","user_ids":["SR1","SR2"]},`+
			`{"everyone":"here","kind":"page_team","severity_condition":"critical"},`+
			`{"call_target":"people","kind":"call","user_ids":["SR1"],"working_hours_only":true},`+
			`{"destination_id":"DS1","kind":"webhook"},`+
			`{"kind":"repeat","repeat_from":1,"repeat_times":2}]` {
		t.Fatalf("create %s", jsonText(t, w.body))
	}
	steps := path.Root("steps")
	for p, want := range map[string]string{
		"0.importance": "normal", "0.severity_condition": "any", "4.gateway_id": fakeGateway,
		"3.severity_condition": "critical", "2.importance": "important",
	} {
		index, name, _ := strings.Cut(p, ".")
		i := int(index[0] - '0')
		if got := stringAt(t, state, steps.AtListIndex(i).AtName(name)).ValueString(); got != want {
			t.Errorf("steps[%d].%s is %q, want %q", i, name, got, want)
		}
	}
	if !stringAt(t, state, steps.AtListIndex(1).AtName("severity_condition")).IsNull() ||
		!attribute[types.Bool](t, state, steps.AtListIndex(6).AtName("working_hours_only")).IsNull() ||
		attribute[types.Bool](t, state, steps.AtListIndex(4).AtName("working_hours_only")).ValueBool() != true ||
		attribute[types.Int64](t, state, steps.AtListIndex(1).AtName("wait_seconds")).ValueInt64() != 600 {
		t.Fatalf("state %v", state.Raw)
	}
	id := stringAt(t, state, path.Root("id")).ValueString()
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v", refreshed.Raw)
	}

	updated := map[string]any{"name": "Payments EU", "description": "on call", "steps": []any{
		map[string]any{"kind": "wait", "wait_seconds": 1200}}}
	state, diags = h.update(state, updated)
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	if w.ifMatch != `"1"` || w.body["owning_team_id"] != nil || w.body["description"] != "on call" ||
		jsonText(t, w.body["steps"]) != `[{"kind":"wait","wait_seconds":1200}]` || w.body["managed_by"] != "terraform" {
		t.Fatalf("update %+v", w)
	}
	if _, ok := w.body["owning_team_id"]; !ok {
		t.Fatal("the update kept the owner")
	}

	f.change(id, func(o map[string]any) { o["steps"].([]any)[0].(map[string]any)["wait_seconds"] = 300 })
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := attribute[types.Int64](t, state, steps.AtListIndex(0).AtName("wait_seconds")); got.ValueInt64() != 300 {
		t.Fatalf("wait %s after the refresh", got)
	}

	mustOK(t, h.delete(state))
	if w := f.lastWrite(http.MethodDelete); w.ifMatch != stringAt(t, state, path.Root("etag")).ValueString() {
		t.Errorf("delete sent If-Match %s", w.ifMatch)
	}
	gone, diags := h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("a deleted chain stayed in the state")
	}
	mustOK(t, h.delete(state))
}

func TestEscalationChainResource_errors(t *testing.T) {
	f := newFakeRouting(t)
	h := fakeHarness(t, "muster_escalation_chain", f.fakeMuster)
	f.failNext(http.MethodPost, "/escalation-chains", http.StatusUnprocessableEntity, "validation_failed",
		"/steps/1/wait_seconds")
	_, diags := h.create(chainConfig)
	errorAt(t, diags, path.Root("steps").AtListIndex(1).AtName("wait_seconds"), "invalid_format")

	state, diags := h.create(chainConfig)
	mustOK(t, diags)
	f.failNext(http.MethodGet, "/escalation-chains/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Escalation chain "Payments"`)
	f.change(stringAt(t, state, path.Root("id")).ValueString(), func(o map[string]any) { o["name"] = "by hand" })
	_, diags = h.update(state, chainConfig)
	hasError(t, diags, `Escalation chain "Payments" changed in Muster since Terraform last read it`)
	state, diags = h.read(state)
	mustOK(t, diags)
	f.mu.Lock()
	f.objects[stringAt(t, state, path.Root("id")).ValueString()]["in_use"] = true
	f.mu.Unlock()
	hasError(t, h.delete(state), "(chain_in_use)")

	imported, diags := h.importAndRead(stringAt(t, state, path.Root("id")).ValueString())
	mustOK(t, diags)
	if !imported.Raw.Equal(state.Raw) {
		t.Fatalf("imported %v, read %v", imported.Raw, state.Raw)
	}
	imported, diags = h.importAndRead("EC00000000NONE")
	mustOK(t, diags)
	if !imported.Raw.IsNull() {
		t.Fatalf("imported %v", imported.Raw)
	}
}

// TestEscalationChainResource_stepDefaults: a field that the configuration leaves out plans as Muster reads it for the
// step's kind, null for a kind that refuses it, and stays unknown while the kind is; a call keeps the gateway that
// Muster took.
func TestEscalationChainResource_stepDefaults(t *testing.T) {
	h := fakeHarness(t, "muster_escalation_chain", newFakeRouting(t).fakeMuster)
	attrs := h.sch.Attributes["steps"].(schema.ListNestedAttribute).NestedObject.Attributes
	ctx := t.Context()
	planOfKinds := func(kinds ...any) tfsdk.Plan {
		steps := make([]any, len(kinds))
		for i, k := range kinds {
			steps[i] = map[string]any{"kind": k}
		}
		return tfsdk.Plan{Schema: h.sch, Raw: tfValue(t, h.typ, map[string]any{"name": "a", "steps": steps})}
	}
	plan := planOfKinds("page_on_call", "wait", unknownString)
	at := func(i int, name string) path.Path { return path.Root("steps").AtListIndex(i).AtName(name) }
	str := func(name string, i int) types.String {
		resp := &planmodifier.StringResponse{PlanValue: types.StringUnknown()}
		attrs[name].(schema.StringAttribute).PlanModifiers[0].PlanModifyString(ctx, planmodifier.StringRequest{
			Path: at(i, name), Plan: plan, ConfigValue: types.StringNull(), PlanValue: types.StringUnknown()}, resp)
		return resp.PlanValue
	}
	boolean := func(i int) types.Bool {
		resp := &planmodifier.BoolResponse{PlanValue: types.BoolUnknown()}
		attrs["working_hours_only"].(schema.BoolAttribute).PlanModifiers[0].PlanModifyBool(ctx,
			planmodifier.BoolRequest{Path: at(i, "working_hours_only"), Plan: plan, ConfigValue: types.BoolNull(),
				PlanValue: types.BoolUnknown()}, resp)
		return resp.PlanValue
	}
	if str("importance", 0).ValueString() != "normal" || !str("importance", 1).IsNull() ||
		!str("importance", 2).IsUnknown() || str("severity_condition", 0).ValueString() != "any" ||
		!str("severity_condition", 1).IsNull() || boolean(0).ValueBool() || !boolean(1).IsNull() ||
		!boolean(2).IsUnknown() {
		t.Fatal("the defaults of the step kinds")
	}
	resp := &planmodifier.StringResponse{PlanValue: types.StringUnknown()}
	attrs["importance"].(schema.StringAttribute).PlanModifiers[0].PlanModifyString(ctx, planmodifier.StringRequest{
		Path: at(1, "importance"), Plan: plan, ConfigValue: types.StringValue("important")}, resp)
	if !resp.PlanValue.IsUnknown() {
		t.Fatal("a configured importance was planned")
	}
	if d := attrs["importance"].(schema.StringAttribute).PlanModifiers[0]; d.Description(ctx) == "" ||
		d.MarkdownDescription(ctx) != d.Description(ctx) {
		t.Fatal("the plan modifier has no description")
	}
}

// The acceptance tests, against muster dev.

const chainResource = "muster_escalation_chain.this"

// chainHCL is muster_escalation_chain "this" with the name, owned by the Team this, with the steps of body.
func chainHCL(name, body string) string {
	return fmt.Sprintf(`
resource "muster_escalation_chain" "this" {
  name           = %q
  owning_team_id = muster_team.this.id
%s
}
`, name, body)
}

// chainSteps are the steps of AC-14: Page the On-call of the Schedule, wait, Page the two people found by
// data.muster_user, Page the Team found by data.muster_team, call the first through the fake gateway's Connection
// found by data.muster_connection, and repeat from step 1 twice.
func chainSteps(wait int) string {
	return fmt.Sprintf(`
  steps = [
    { kind = "page_on_call", schedule_id = muster_schedule.main.id },
    { kind = "wait", wait_seconds = %d },
    { kind = "page_people", user_ids = [data.muster_user.a.id, data.muster_user.b.id], importance = "important" },
    { kind = "page_team", team_id = data.muster_team.found.id, severity_condition = "critical" },
    {
      kind        = "call", call_target = "people", user_ids = [data.muster_user.a.id],
      gateway_id  = data.muster_connection.gateway.id, working_hours_only = true
    },
    { kind = "repeat", repeat_from = 1, repeat_times = 2 },
  ]
`, wait)
}

// chainTeam is the Team this with a Schedule of its two members, data.muster_team of the Team and
// data.muster_connection of the fake gateway.
func chainTeam(slug, a, b string) string {
	return scheduleTeam(slug, a, b) + scheduleHCL("Main", "[data.muster_user.b.id]", "") + `
data "muster_team" "found" {
  slug = muster_team.this.slug
}

data "muster_connection" "gateway" {
  name = "Example Gateway"
}
`
}

func readChain(t *testing.T, c *client.Client, id string) map[string]any {
	t.Helper()
	resp, err := c.GetEscalationChainWithResponse(cleanupContext(), id)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func checkChain(t *testing.T, c *client.Client, id *string, check func(chain map[string]any) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		return check(readChain(t, c, *id))
	}
}

// stepsText is the steps of a chain as read, such as "page_on_call(schedule_id=SC… …)", each field of the step but
// its number and the objects it names, sorted by name.
func stepsText(chain map[string]any) string {
	var out []string
	for _, s := range chain["steps"].([]any) {
		step := s.(map[string]any)
		var fields []string
		for _, k := range []string{"importance", "schedule_id", "user_ids", "team_id", "everyone", "call_target",
			"gateway_id", "wait_seconds", "destination_id", "repeat_from", "repeat_times", "working_hours_only",
			"severity_condition"} {
			if v, ok := step[k]; ok && v != nil {
				fields = append(fields, fmt.Sprintf("%s=%v", k, v))
			}
		}
		out = append(out, fmt.Sprintf("%v(%s)", step["kind"], strings.Join(fields, " ")))
	}
	return strings.Join(out, " ")
}

func chainGone(c *client.Client, id *string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if *id == "" {
			return nil
		}
		resp, err := c.GetEscalationChainWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Escalation chain %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return nil
	}
}

// TestAccEscalationChain_basic: a chain owned by a Team, with the steps of AC-14 that name a muster_schedule, two
// Users found by data.muster_user, the Team found by data.muster_team and the fake gateway's Connection found by
// data.muster_connection, applies marked managed_by terraform; the next plan shows no change; the referrers, the
// Destinations and the warnings are not attributes; a longer wait and a description update it (C-33.FR-5, FR-13,
// FR-19, AC-14).
func TestAccEscalationChain_basic(t *testing.T) {
	c := accTest(t)
	a, b := createNamedUser(t, c, "tf-acc-a-"+randomString(6), ""), createNamedUser(t, c, "tf-acc-b-"+randomString(6), "")
	slug := "tf-acc-" + randomString(8)
	gateway := connectionByName(t, c, "Example Gateway")
	var team, schedule, id string
	deleteTeamLater(t, c, &team)
	base := chainTeam(slug, a.login, b.login)
	want := func(wait int) string {
		return fmt.Sprintf("page_on_call(importance=normal schedule_id=%s working_hours_only=false "+
			"severity_condition=any) wait(wait_seconds=%d) page_people(importance=important user_ids=[%s %s] "+
			"working_hours_only=false severity_condition=any) page_team(team_id=%s working_hours_only=false "+
			"severity_condition=critical) call(user_ids=[%s] call_target=people gateway_id=%s working_hours_only=true "+
			"severity_condition=any) repeat(repeat_from=1 repeat_times=2)", schedule, wait, a.id, b.id, team, a.id,
			gateway)
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             helperresource.ComposeTestCheckFunc(chainGone(c, &id), teamGone(c, &team)),
		Steps: []helperresource.TestStep{
			{
				Config: base + chainHCL("tf-acc "+slug, chainSteps(600)),
				Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
					captureID(scheduleResource, &schedule), captureID(chainResource, &id),
					checkChain(t, c, &id, func(chain map[string]any) error {
						if chain["managed_by"] != "terraform" || chain["owning_team_id"] != team ||
							chain["description"] != "" || stepsText(chain) != want(600) {
							return fmt.Errorf("Escalation chain %v\nsteps %s\nwant  %s", chain, stepsText(chain),
								want(600))
						}
						return nil
					}),
					helperresource.TestCheckResourceAttr(chainResource, "steps.0.importance", "normal"),
					helperresource.TestCheckResourceAttr(chainResource, "steps.4.gateway_id", gateway),
					helperresource.TestCheckNoResourceAttr(chainResource, "steps.1.severity_condition"),
					noAttributes(chainResource, "referrers", "destinations", "warnings", "owning_team", "managed_by",
						"created_at", "steps.0.number", "steps.0.schedule", "steps.2.users", "steps.4.gateway")),
			},
			{
				Config: base + chainHCL("tf-acc "+slug, chainSteps(600)),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: base + chainHCL("tf-acc "+slug, `  description = "Payments on call"`+chainSteps(1200)),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(chainResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkChain(t, c, &id, func(chain map[string]any) error {
					if chain["description"] != "Payments on call" || stepsText(chain) != want(1200) {
						return fmt.Errorf("Escalation chain %v after the update", chain)
					}
					return nil
				}),
			},
		},
	})
}

// liveHarness is the harness of a resource against muster dev, for the diagnostics that the CLI shows without their
// attribute path, such as one inside a list.
func liveHarness(t *testing.T, typeName string, c *client.Client) *harness {
	t.Helper()
	h := newHarness(t, typeName, "/unused", map[string]any{})
	resp := &resource.ConfigureResponse{}
	h.r.(resource.ResourceWithConfigure).Configure(h.ctx, resource.ConfigureRequest{ProviderData: c}, resp)
	mustOK(t, resp.Diagnostics)
	return h
}

// TestAccEscalationChain_bounds: the provider accepts any whole number as a wait, and Muster refuses a wait of 1,441
// minutes with out_of_range, which the provider reports at steps[1].wait_seconds; the CLI shows that error at the
// resource, since the attribute is inside a list (C-33.FR-7, AC-13).
func TestAccEscalationChain_bounds(t *testing.T) {
	c := accTest(t)
	slug := "tf-acc-" + randomString(8)
	var team string
	deleteTeamLater(t, c, &team)
	_, diags := liveHarness(t, "muster_escalation_chain", c).create(map[string]any{"name": "tf-acc " + slug,
		"steps": []any{map[string]any{"kind": "wait", "wait_seconds": 600},
			map[string]any{"kind": "wait", "wait_seconds": 86460}}})
	errorAt(t, diags, path.Root("steps").AtListIndex(1).AtName("wait_seconds"), "(out_of_range)")
	config := acctest.ProviderConfig + teamHCL("tf-acc "+slug, slug, "") + chainHCL("tf-acc "+slug, `
  steps = [
    { kind = "wait", wait_seconds = 600 },
    {
      kind         = "wait"
      wait_seconds = 86460
    },
  ]
`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &team),
		Steps: []helperresource.TestStep{
			{Config: config, PlanOnly: true, ExpectNonEmptyPlan: true},
			{
				Config:      config,
				ExpectError: regexp.MustCompile(`(?s)Cannot create Escalation chain.*\(out_of_range\)`),
			},
		},
	})
}

// TestAccEscalationChain_import: imported by its public_id, a chain plans without changes (C-33.FR-9, AC-7).
func TestAccEscalationChain_import(t *testing.T) {
	c := accTest(t)
	a, b := createNamedUser(t, c, "tf-acc-a-"+randomString(6), ""), createNamedUser(t, c, "tf-acc-b-"+randomString(6), "")
	slug := "tf-acc-" + randomString(8)
	var team, id string
	deleteTeamLater(t, c, &team)
	config := chainTeam(slug, a.login, b.login) + chainHCL("tf-acc "+slug, chainSteps(900))
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             chainGone(c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
				captureID(chainResource, &id))},
			{Config: config, ResourceName: chainResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: chainResource, ImportState: true, ImportStateVerify: true},
		},
	})
}
