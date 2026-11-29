// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func destinationEntry(id, condition string) map[string]any {
	e := map[string]any{"destination_id": id}
	if condition != "" {
		e["severity_condition"] = condition
	}
	return e
}

// teamByHand is a Team that the web UI made, with a description and a Destination entry of its own.
var teamByHand = map[string]any{"name": "Payments", "slug": "payments", "own_working_hours": false,
	"description": "by hand", "matchers": []any{map[string]any{"label": "a", "op": "=", "value": "b"}},
	"destination_entries": []any{destinationEntry("DS9", "any")}}

func TestTeamListResource_schema(t *testing.T) {
	h := fakeHarness(t, "muster_team_destinations", newFakeTeams(t))
	if a := h.sch.Attributes["team_id"]; a == nil || !a.IsRequired() {
		t.Error("team_id is not required")
	}
	if a := h.sch.Attributes["entries"]; a == nil || !a.IsRequired() {
		t.Error("entries is not required")
	}
	if a := h.sch.Attributes["etag"]; a == nil || !a.IsComputed() || a.IsOptional() {
		t.Error("etag is not computed")
	}
	if !strings.Contains(h.sch.MarkdownDescription, `kind = \"team\"`) &&
		!strings.Contains(h.sch.MarkdownDescription, `kind = "team"`) {
		t.Error("the documentation does not name the Mention entry Muster adds")
	}
}

// TestTeamListResource_lifecycle: the list replaces only the Team's Destination entries, writing the Team as read with
// the ETag of that read; the rest of the Team stays as Muster has it.
func TestTeamListResource_lifecycle(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_team_destinations", f)
	team := f.putTeam(teamByHand)
	cfg := map[string]any{"team_id": team, "entries": []any{destinationEntry("DS2", "critical"),
		destinationEntry("DS1", "")}}
	state, diags := h.create(cfg)
	mustOK(t, diags)
	w := f.lastWrite(http.MethodPut)
	if w.ifMatch != `"1"` || w.body["managed_by"] != "terraform" || w.body["name"] != "Payments" ||
		w.body["slug"] != "payments" || w.body["own_working_hours"] != false ||
		jsonText(t, w.body["destination_entries"]) != `[{"destination_id":"DS1","severity_condition":"any"},`+
			`{"destination_id":"DS2","severity_condition":"critical"}]` {
		t.Fatalf("create %+v", w)
	}
	for _, k := range []string{"description", "matchers", "idp_entries", "team_mentions", "chain_entries",
		"working_hours"} {
		if _, ok := w.body[k]; ok {
			t.Errorf("the create sent %s", k)
		}
	}
	if f.objects[team]["description"] != "by hand" || len(f.objects[team]["matchers"].([]any)) != 1 {
		t.Errorf("the rest of the Team changed: %v", f.objects[team])
	}
	if stringAt(t, state, path.Root("etag")).ValueString() != `"2"` ||
		len(attribute[types.Set](t, state, path.Root("entries")).Elements()) != 2 {
		t.Fatalf("state %v", state.Raw)
	}
	planned := h.state(map[string]any{"team_id": team, "entries": []any{destinationEntry("DS2", "critical"),
		destinationEntry("DS1", "any")}, "etag": `"2"`})
	if !planned.Raw.Equal(state.Raw) {
		t.Fatalf("state %v, want %v", state.Raw, planned.Raw)
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v", refreshed.Raw)
	}

	// muster_team renames the Team meanwhile: the list's update reads it again and keeps the name.
	f.change(team, func(o map[string]any) { o["name"] = "Payments EU" })
	state, diags = h.update(state, map[string]any{"team_id": team,
		"entries": []any{destinationEntry("DS3", "below_critical")}})
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPut); w.ifMatch != `"3"` || w.body["name"] != "Payments EU" ||
		jsonText(t, w.body["destination_entries"]) != `[{"destination_id":"DS3","severity_condition":"below_critical"}]` {
		t.Fatalf("update %+v", w)
	}

	// An entry added in Muster since the refresh stops the update without a write, naming the Team.
	f.change(team, func(o map[string]any) {
		o["destination_entries"] = append(o["destination_entries"].([]any), destinationEntry("DS4", "any"))
	})
	writes := f.writeCount()
	_, diags = h.update(state, map[string]any{"team_id": team, "entries": []any{}})
	hasError(t, diags, `Team "Payments EU" changed in Muster since Terraform last read it`)
	if f.writeCount() != writes {
		t.Fatal("the update wrote")
	}
	// The refresh shows it, and the next apply removes it.
	state, diags = h.read(state)
	mustOK(t, diags)
	if got := attribute[types.Set](t, state, path.Root("entries")); len(got.Elements()) != 2 {
		t.Fatalf("entries %s", got)
	}
	state, diags = h.update(state, map[string]any{"team_id": team,
		"entries": []any{destinationEntry("DS3", "below_critical")}})
	mustOK(t, diags)

	// The destroy empties the list and leaves the Team.
	mustOK(t, h.delete(state))
	if w := f.lastWrite(http.MethodPut); jsonText(t, w.body["destination_entries"]) != "[]" {
		t.Fatalf("delete %+v", w)
	}
	if _, ok := f.objects[team]; !ok {
		t.Fatal("the destroy deleted the Team")
	}
	// A list changed in Muster stops the destroy too.
	f.change(team, func(o map[string]any) { o["destination_entries"] = []any{destinationEntry("DS5", "any")} })
	hasError(t, h.delete(state), "changed in Muster since Terraform last read it")

	// A Team gone: the refresh removes the resource, and the destroy has nothing to empty.
	f.remove(team)
	gone, diags := h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("the list of a deleted Team stayed in the state")
	}
	mustOK(t, h.delete(state))
}

func TestTeamListResource_errors(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_team_destinations", f)
	_, diags := h.create(map[string]any{"team_id": "TM00000000NONE", "entries": []any{}})
	hasError(t, diags, `Cannot read Team "TM00000000NONE"`)

	team := f.putTeam(teamConfig)
	f.failNext(http.MethodPut, "/teams/", http.StatusUnprocessableEntity, "validation_failed",
		"/destination_entries/0/destination_id")
	_, diags = h.create(map[string]any{"team_id": team, "entries": []any{destinationEntry("DSX", "")}})
	hasError(t, diags, `Cannot update Team "Payments"`)
	hasError(t, diags, `at "/destination_entries/0/destination_id"`)
	f.failNext(http.MethodPut, "/teams/", http.StatusPreconditionFailed, "precondition_failed", "")
	_, diags = h.create(map[string]any{"team_id": team, "entries": []any{}})
	hasError(t, diags, `Team "Payments" changed in Muster since Terraform last read it`)

	state, diags := h.create(map[string]any{"team_id": team, "entries": []any{destinationEntry("DS1", "")}})
	mustOK(t, diags)
	f.failNext(http.MethodGet, "/teams/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, "Muster answered 403")
	f.failNext(http.MethodGet, "/teams/", http.StatusForbidden, "forbidden", "")
	hasError(t, h.delete(state), "Muster answered 403")

	// Imported by the Team's public_id, the list reads as created.
	imported, diags := h.importAndRead(team)
	mustOK(t, diags)
	if !imported.Raw.Equal(state.Raw) {
		t.Fatalf("imported %v, created %v", imported.Raw, state.Raw)
	}
}
