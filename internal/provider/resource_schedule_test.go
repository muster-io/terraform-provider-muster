// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// applyScheduleWrite stores a write of a Schedule as Muster reads it back: a Rotation layer with an id keeps it, one
// without gets a new one, an omitted time zone keeps the stored one (UTC on create) and gap_alert by_default on
// create, and main true makes every other Schedule of the Team not main.
func (f *fakeMuster) applyScheduleWrite(o, body map[string]any) {
	for _, k := range []string{"name", "team_id", "time_zone", "gap_alert", "managed_by", "main"} {
		if v, ok := body[k]; ok {
			o[k] = v
		}
	}
	layers := []any{}
	for i, l := range body["rotation_layers"].([]any) {
		layer := l.(map[string]any)
		if layer["id"] == nil {
			layer["id"] = f.newID("RY")
		}
		if layer["limits"] == nil {
			layer["limits"] = nil
		}
		layer["number"], layer["users"] = i+1, []any{}
		layers = append(layers, layer)
	}
	o["rotation_layers"] = layers
	if o["main"] == true {
		for id, s := range f.objects {
			if strings.HasPrefix(id, "SC") && s["team_id"] == o["team_id"] && s["id"] != o["id"] && s["main"] == true {
				s["main"] = false
				f.version[id]++
				s["etag"] = f.etag(id)
			}
		}
	}
}

func (f *fakeMuster) createSchedule(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.body(r)
	id := f.newID("SC")
	main := true
	for sid, s := range f.objects {
		if strings.HasPrefix(sid, "SC") && s["team_id"] == body["team_id"] {
			main = false
		}
	}
	o := map[string]any{"id": id, "created_at": "2026-11-29T10:00:00Z", "time_zone": "UTC", "gap_alert": "by_default",
		"gap_alert_active": main, "next_gap": nil, "main": main,
		"team": map[string]any{"id": body["team_id"], "name": "Payments", "slug": "payments", "deleted": false}}
	f.applyScheduleWrite(o, body)
	f.objects[id], f.version[id] = o, 1
	o["etag"] = f.etag(id)
	fakeJSON(w, http.StatusCreated, f.etag(id), o)
}

// scheduleObject serves the reads, updates and deletes of a Schedule; an update refuses another Team and main false on
// the main Schedule.
func (f *fakeMuster) scheduleObject(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	o, ok := f.objects[id]
	if !ok || !strings.HasPrefix(id, "SC") {
		fakeProblem(w, http.StatusNotFound, "not_found", "")
		return
	}
	ifMatch := r.Header.Get("If-Match")
	switch r.Method {
	case http.MethodGet:
		fakeJSON(w, http.StatusOK, f.etag(id), o)
	case http.MethodPut:
		body := f.body(r)
		switch {
		case ifMatch != f.etag(id):
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		case body["team_id"] != o["team_id"]:
			fakeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "/team_id")
			return
		case body["main"] == false && o["main"] == true:
			fakeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "/main")
			return
		}
		f.applyScheduleWrite(o, body)
		f.version[id]++
		o["etag"] = f.etag(id)
		fakeJSON(w, http.StatusOK, f.etag(id), o)
	case http.MethodDelete:
		f.body(r)
		if ifMatch != "" && ifMatch != f.etag(id) {
			fakeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "")
			return
		}
		delete(f.objects, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		fakeProblem(w, http.StatusMethodNotAllowed, "method", "")
	}
}

func rotationLayer(name string, users []any, rest map[string]any) map[string]any {
	l := map[string]any{"name": name, "user_ids": users, "handover_time": "10:00", "start_date": "2026-11-23"}
	for k, v := range rest {
		l[k] = v
	}
	return l
}

var (
	weekly = rotationLayer("Weekly", []any{"SR1"}, map[string]any{"shift_length": "week", "handover_day": "monday"})
	daily  = rotationLayer("Daily", []any{"SR2", "SR3"}, map[string]any{"shift_length": "day",
		"limits": map[string]any{"days": []any{"friday", "monday"}, "start": "09:00", "end": "18:00"}})
	halfDays = rotationLayer("Halves", []any{"SR2"}, map[string]any{"shift_length": "hours",
		"shift_seconds": 43200})
)

// scheduleConfig is a Schedule "Main" of the Team TM1 with the layers.
func scheduleConfig(layers ...any) map[string]any {
	return map[string]any{"team_id": "TM1", "name": "Main", "rotation_layers": layers}
}

func TestScheduleResource_lifecycle(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_schedule", f)
	state, diags := h.create(scheduleConfig(weekly, daily))
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPost)
	if w.body["managed_by"] != "terraform" || w.body["gap_alert"] != "by_default" || w.body["team_id"] != "TM1" {
		t.Fatalf("create body %v", w.body)
	}
	for _, k := range []string{"main", "time_zone"} {
		if _, ok := w.body[k]; ok {
			t.Errorf("the create sent %s, which the configuration leaves to Muster", k)
		}
	}
	layers := w.body["rotation_layers"].([]any)
	if len(layers) != 2 || layers[0].(map[string]any)["id"] != nil || layers[1].(map[string]any)["limits"] == nil ||
		layers[0].(map[string]any)["limits"] != nil {
		t.Fatalf("layers %v", layers)
	}
	first := stringAt(t, state, path.Root("rotation_layers").AtListIndex(0).AtName("id")).ValueString()
	second := stringAt(t, state, path.Root("rotation_layers").AtListIndex(1).AtName("id")).ValueString()
	if !strings.HasPrefix(first, "RY") || !strings.HasPrefix(second, "RY") ||
		!attribute[types.Bool](t, state, path.Root("main")).ValueBool() ||
		stringAt(t, state, path.Root("time_zone")).ValueString() != "UTC" {
		t.Fatalf("state %v", state.Raw)
	}
	if got := attribute[types.Int64](t, state, path.Root("rotation_layers").AtListIndex(0).AtName("shift_seconds")); !got.IsNull() {
		t.Errorf("shift_seconds %s", got)
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v, created %v", refreshed.Raw, state.Raw)
	}

	// A change of the second layer's people sends both layers back with their ids, by position; a third is new.
	changed := rotationLayer("Daily", []any{"SR3"}, map[string]any{"shift_length": "day"})
	state, diags = h.update(state, withConfig(scheduleConfig(weekly, changed, halfDays),
		map[string]any{"time_zone": "Europe/Berlin", "main": true, "gap_alert": "off"}))
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	layers = w.body["rotation_layers"].([]any)
	if w.ifMatch != `"1"` || layers[0].(map[string]any)["id"] != first || layers[1].(map[string]any)["id"] != second ||
		layers[2].(map[string]any)["id"] != nil || w.body["main"] != true || w.body["time_zone"] != "Europe/Berlin" ||
		w.body["gap_alert"] != "off" || layers[2].(map[string]any)["shift_seconds"] != 43200.0 {
		t.Fatalf("update %+v", w)
	}
	if got := stringAt(t, state, path.Root("rotation_layers").AtListIndex(1).AtName("id")).ValueString(); got != second {
		t.Errorf("the second layer is %s, was %s", got, second)
	}
	if got := attribute[types.Int64](t, state, path.Root("rotation_layers").AtListIndex(2).AtName("shift_seconds")); got.ValueInt64() != 43200 {
		t.Errorf("shift_seconds %s", got)
	}

	// A layer left out at the end is deleted; main and the time zone that the plan does not know are left out.
	state, diags = h.update(state, scheduleConfig(weekly))
	mustOK(t, diags)
	w = f.lastWrite(http.MethodPut)
	if len(w.body["rotation_layers"].([]any)) != 1 || w.body["time_zone"] != "Europe/Berlin" {
		t.Fatalf("update %+v", w)
	}

	// Another Schedule of the Team made main makes this one not main, which the refresh reads.
	other, diags := h.create(withConfig(scheduleConfig(weekly), map[string]any{"name": "Other",
		"main": true}))
	mustOK(t, diags)
	state, diags = h.read(state)
	mustOK(t, diags)
	if attribute[types.Bool](t, state, path.Root("main")).ValueBool() ||
		!attribute[types.Bool](t, other, path.Root("main")).ValueBool() {
		t.Fatal("main did not move")
	}

	mustOK(t, h.delete(state))
	if w := f.lastWrite(http.MethodDelete); w.ifMatch != stringAt(t, state, path.Root("etag")).ValueString() {
		t.Errorf("delete sent If-Match %s", w.ifMatch)
	}
	gone, diags := h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("a deleted Schedule stayed in the state")
	}
	mustOK(t, h.delete(state))
}

func TestScheduleResource_errors(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_schedule", f)
	bad := rotationLayer("Weekly", []any{"SR1"}, map[string]any{"shift_length": "week", "start_date": "23.11.2026"})
	_, diags := h.create(scheduleConfig(bad))
	errorAt(t, diags, path.Root("rotation_layers").AtListIndex(0).AtName("start_date"), "is not a date")
	f.failNext(http.MethodPost, "/schedules", http.StatusUnprocessableEntity, "validation_failed",
		"/rotation_layers/0/handover_day")
	_, diags = h.create(scheduleConfig(weekly))
	errorAt(t, diags, path.Root("rotation_layers").AtListIndex(0).AtName("handover_day"), "invalid_format")

	state, diags := h.create(scheduleConfig(weekly))
	mustOK(t, diags)
	_, diags = h.update(state, withConfig(scheduleConfig(weekly), map[string]any{"main": false}))
	errorAt(t, diags, path.Root("main"), "invalid_format")
	f.failNext(http.MethodGet, "/schedules/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, `Cannot read Schedule "Main"`)
	f.failNext(http.MethodDelete, "/schedules/", http.StatusConflict, "schedule_in_use", "")
	hasError(t, h.delete(state), "(schedule_in_use)")

	imported, diags := h.importAndRead(stringAt(t, state, path.Root("id")).ValueString())
	mustOK(t, diags)
	if !imported.Raw.Equal(state.Raw) {
		t.Fatalf("imported %v, created %v", imported.Raw, state.Raw)
	}
}

// The acceptance tests, against muster dev.

const scheduleResource = "muster_schedule.main"

// scheduleTeam is a Team with two people added by hand, a and b, found by data.muster_user, which a Schedule of the
// Team names after their additions.
func scheduleTeam(slug, a, b string) string {
	return acctest.ProviderConfig + teamHCL("tf-acc "+slug, slug, "") + fmt.Sprintf(`
data "muster_user" "a" {
  login = %q
}

data "muster_user" "b" {
  login = %q
}
`, a, b) + memberHCL("a", "${data.muster_user.a.id}") + memberHCL("b", "${data.muster_user.b.id}")
}

// scheduleHCL is muster_schedule "main" of the Team this, after its members, with the second layer's people.
func scheduleHCL(name, second, body string) string {
	return fmt.Sprintf(`
resource "muster_schedule" "main" {
  team_id    = muster_team.this.id
  name       = %q
  time_zone  = "Europe/Berlin"
  depends_on = [muster_team_member.a, muster_team_member.b]
  rotation_layers = [
    {
      name = "Weekly", user_ids = [data.muster_user.a.id], shift_length = "week",
      handover_time = "10:00", handover_day = "monday", start_date = "2026-11-23"
    },
    {
      name = "Daily", user_ids = %s, shift_length = "day", handover_time = "09:00",
      start_date = "2026-11-23", limits = { days = ["monday", "tuesday", "friday"], start = "09:00", end = "18:00" }
    },
  ]
%s
}
`, name, second, body)
}

func readSchedule(t *testing.T, c *client.Client, id string) map[string]any {
	t.Helper()
	resp, err := c.GetScheduleWithResponse(cleanupContext(), id)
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

func checkSchedule(t *testing.T, c *client.Client, id *string, check func(s map[string]any) error) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		return check(readSchedule(t, c, *id))
	}
}

// layersText is the Rotation layers of a read, such as "RY…:Weekly:SR…,SR…", in order.
func layersText(s map[string]any) string {
	var out []string
	for _, l := range s["rotation_layers"].([]any) {
		layer := l.(map[string]any)
		var users []string
		for _, u := range layer["user_ids"].([]any) {
			users = append(users, u.(string))
		}
		out = append(out, fmt.Sprintf("%v:%v:%s", layer["id"], layer["name"], strings.Join(users, ",")))
	}
	return strings.Join(out, " ")
}

func scheduleGone(c *client.Client, id *string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if *id == "" {
			return nil
		}
		resp, err := c.GetScheduleWithResponse(cleanupContext(), *id)
		if err != nil {
			return err
		}
		if resp.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("Schedule %s answers %d after the destroy", *id, resp.StatusCode())
		}
		return nil
	}
}

// overrideCount is how many Overrides the Schedule id has.
func overrideCount(t *testing.T, c *client.Client, id string) int {
	t.Helper()
	resp, err := c.ListScheduleOverridesWithResponse(cleanupContext(), id, &gen.ListScheduleOverridesParams{})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &page); err != nil {
		t.Fatal(err)
	}
	return len(page.Items)
}

// TestAccSchedule_basic: a Schedule with a weekly and a daily Rotation layer of people found by data.muster_user
// applies, marked managed_by terraform, as its Team's main Schedule; a change of the second layer's people keeps both
// layers' ids; an Override created through the API shows no change and stays after the next apply; a second Schedule
// with main = true becomes the Team's main one; the next gap, the gap alert's state and the On-call are not attributes
// (C-33.FR-5, FR-7, FR-13, AC-14).
func TestAccSchedule_basic(t *testing.T) {
	c := accTest(t)
	a, b := createNamedUser(t, c, "tf-acc-a-"+randomString(6), ""), createNamedUser(t, c, "tf-acc-b-"+randomString(6), "")
	slug := "tf-acc-" + randomString(8)
	var team, id, other, weeklyID, dailyID string
	deleteTeamLater(t, c, &team)
	base := scheduleTeam(slug, a.login, b.login)
	both := "[data.muster_user.b.id, data.muster_user.a.id]"
	ids := func(s map[string]any) (string, string) {
		layers := s["rotation_layers"].([]any)
		return layers[0].(map[string]any)["id"].(string), layers[1].(map[string]any)["id"].(string)
	}
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             helperresource.ComposeTestCheckFunc(scheduleGone(c, &id), teamGone(c, &team)),
		Steps: []helperresource.TestStep{
			{
				Config: base + scheduleHCL("Main", "[data.muster_user.b.id]", ""),
				Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
					captureID(scheduleResource, &id),
					checkSchedule(t, c, &id, func(s map[string]any) error {
						weeklyID, dailyID = ids(s)
						if s["managed_by"] != "terraform" || s["main"] != true || s["gap_alert"] != "by_default" ||
							s["time_zone"] != "Europe/Berlin" || s["team_id"] != team ||
							layersText(s) != fmt.Sprintf("%s:Weekly:%s %s:Daily:%s", weeklyID, a.id, dailyID, b.id) {
							return fmt.Errorf("Schedule %v", s)
						}
						return nil
					}),
					noAttributes(scheduleResource, "next_gap", "gap_alert_active", "on_call", "overrides", "team",
						"managed_by", "created_at", "rotation_layers.0.users", "rotation_layers.0.number")),
			},
			{
				Config: base + scheduleHCL("Main", both, ""),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(scheduleResource, plancheck.ResourceActionUpdate),
				}},
				Check: checkSchedule(t, c, &id, func(s map[string]any) error {
					if layersText(s) != fmt.Sprintf("%s:Weekly:%s %s:Daily:%s,%s", weeklyID, a.id, dailyID, b.id, a.id) {
						return fmt.Errorf("Schedule %v after the change of the second layer", s)
					}
					return nil
				}),
			},
			{
				PreConfig: func() {
					// A month ahead: the acceptance tests never move the development clock.
					start := time.Now().UTC().Add(30 * 24 * time.Hour).Truncate(time.Hour)
					resp, err := c.CreateScheduleOverrideWithResponse(t.Context(), id, gen.ScheduleOverrideInput{
						UserId: b.id, Start: start, End: start.Add(2 * time.Hour)})
					if err != nil {
						t.Fatal(err)
					}
					checkResponse(t, resp.HTTPResponse, resp.Body)
				},
				Config: base + scheduleHCL("Main", both, ""),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
			},
			{
				Config: base + scheduleHCL("Main schedule", both, `  gap_alert = "on"`),
				Check: checkSchedule(t, c, &id, func(s map[string]any) error {
					if s["name"] != "Main schedule" || s["gap_alert"] != "on" || overrideCount(t, c, id) != 1 {
						return fmt.Errorf("Schedule %v with %d Overrides after the apply", s, overrideCount(t, c, id))
					}
					return nil
				}),
			},
			{
				Config: base + scheduleHCL("Main schedule", both, `  gap_alert = "on"`) + `
resource "muster_schedule" "other" {
  team_id = muster_team.this.id
  name    = "Other"
  main    = true
}
`,
				Check: helperresource.ComposeTestCheckFunc(captureID("muster_schedule.other", &other),
					checkSchedule(t, c, &other, func(s map[string]any) error {
						if s["main"] != true || layersText(s) != "" {
							return fmt.Errorf("Schedule %v", s)
						}
						return nil
					}),
					checkSchedule(t, c, &id, func(s map[string]any) error {
						if s["main"] != false {
							return fmt.Errorf("the first Schedule is still main: %v", s)
						}
						return nil
					}),
					helperresource.TestCheckResourceAttr("muster_schedule.other", "main", "true"),
					helperresource.TestCheckResourceAttr("muster_schedule.other", "gap_alert", "by_default")),
			},
			{
				// The first Schedule lost main, which gave it a new ETag; the destroy at the end of the test does not
				// refresh, so the state reads it first, as terraform destroy does.
				RefreshState: true,
				Check:        helperresource.TestCheckResourceAttr(scheduleResource, "main", "false"),
			},
		},
	})
}

// TestAccSchedule_import: imported by its public_id, a Schedule plans without changes (C-33.FR-9, AC-7).
func TestAccSchedule_import(t *testing.T) {
	c := accTest(t)
	a, b := createNamedUser(t, c, "tf-acc-a-"+randomString(6), ""), createNamedUser(t, c, "tf-acc-b-"+randomString(6), "")
	slug := "tf-acc-" + randomString(8)
	var team, id string
	deleteTeamLater(t, c, &team)
	config := scheduleTeam(slug, a.login, b.login) + scheduleHCL("Main", "[data.muster_user.b.id, data.muster_user.a.id]",
		`  gap_alert = "off"`)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             scheduleGone(c, &id),
		Steps: []helperresource.TestStep{
			{Config: config, Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
				captureID(scheduleResource, &id))},
			{Config: config, ResourceName: scheduleResource, ImportState: true,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: scheduleResource, ImportState: true, ImportStateVerify: true},
		},
	})
}
