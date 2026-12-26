// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

func assignmentConfig(t *testing.T, raw string) types.Object {
	t.Helper()
	ctx := t.Context()
	typ := nestedType(ctx, defaultRouteSchema, path.Root("message_profile"))
	tv, err := tftypes.ValueFromJSONWithOpts([]byte(raw), typ.TerraformType(ctx), tftypes.ValueFromJSONOpts{})
	if err != nil {
		t.Fatal(err)
	}
	v, err := typ.ValueFromTerraform(ctx, tv)
	if err != nil {
		t.Fatal(err)
	}
	return v.(types.Object)
}

func TestMessageProfileChoice(t *testing.T) {
	for _, tc := range []struct{ cfg, wire string }{
		{"null", "null"},
		{"{}", "{}"},
		{`{"profile_id":null}`, "{}"},
		{`{"inherit":true}`, `{"profile_id":null}`},
		{`{"profile_id":"MP1"}`, `{"profile_id":"MP1"}`},
		{`{"route_override":{}}`, `{"route_override":{}}`},
		{`{"route_channels":{}}`, `{"route_channels":{}}`},
		{`{"route_channels":{"telegram":{"thread":"{\"limit\":3}"}}}`, `{"route_channels":{"telegram":{"thread":{"limit":3}}}}`},
	} {
		var d diag.Diagnostics
		raw, err := json.Marshal(assignmentInput(assignmentConfig(t, tc.cfg), &d))
		if d.HasError() || err != nil || string(raw) != tc.wire {
			t.Errorf("%s: %s, %v, %v", tc.cfg, raw, err, d)
		}
	}
	for _, s := range []string{`{"inherit":true,"profile_id":"MP1"}`, `{"inherit":false}`,
		`{"route_override":{"changes":[{"id":"MB1"}]}}`, `{"route_channels":{"telegram":{}}}`, `{"route_channels":{"telegram":{"thread":"{}"}}}`} {
		var d diag.Diagnostics
		assignmentInput(assignmentConfig(t, s), &d)
		if !d.HasError() {
			t.Errorf("accepted %s", s)
		}
	}
}

func TestMessageProfileRouteOwnerReplacement(t *testing.T) {
	ctx := t.Context()
	var d diag.Diagnostics
	current := gen.RouteMessageProfile{}
	current.ProfileId.Set("MP1")
	prior := routeSettings{ID: types.StringValue("RT1"), OwningTeamID: types.StringValue("TM1"),
		MessageProfile: assignmentState(ctx, &current, types.Object{}, &d)}
	reset := assignmentInput(assignmentConfig(t, `{"inherit":true}`), &d)
	if op := routeOperation(ctx, nil, prior, prior.OwningTeamID, nil, &d); op.Action != "" {
		t.Error("omission changed the assignment")
	}
	if op := routeOperation(ctx, nil, prior, prior.OwningTeamID, reset, &d); op.Action != gen.AssignRoute || !op.ProfileId.IsNull() {
		t.Errorf("inheritance: %+v", op)
	}
	op := routeOperation(ctx, nil, prior, types.StringNull(), reset, &d)
	if d.HasError() || op.Action != gen.ChangeRouteOwner || !op.OwningTeamId.IsNull() || op.Replacements == nil ||
		(*op.Replacements)[0].RouteId != "RT1" || !(*op.Replacements)[0].ProfileId.IsNull() {
		t.Fatalf("replacement: %+v, %v", op, d)
	}
}

func TestMessageProfileInheritedOwner(t *testing.T) {
	for _, layer := range []string{"", `,"route_override":{"thread":"{\"limit\":2}"}`} {
		prior := routeSettings{ID: types.StringValue("RT1"), OwningTeamID: types.StringNull(),
			MessageProfile: assignmentConfig(t, `{"inherit":true`+layer+`}`)}
		for _, configuration := range []string{"null", `{"inherit":true}`} {
			var d diag.Diagnostics
			choice := assignmentInput(assignmentConfig(t, configuration), &d)
			op := routeOperation(t.Context(), nil, prior, types.StringValue("TM1"), choice, &d)
			if d.HasError() || op.Action != gen.ChangeRouteOwner || op.RouteId == nil || *op.RouteId != "RT1" ||
				op.OwningTeamId.MustGet() != "TM1" || op.ProfileId.IsSpecified() || op.Replacements != nil {
				t.Fatalf("owner change %s %s: %+v, %v", layer, configuration, op, d)
			}
			routeOperation(t.Context(), nil, prior, types.StringUnknown(), choice, &d)
			if !d.HasError() {
				t.Fatal("accepted an unknown owner")
			}
		}
	}
}

func TestPlannedMessageProfileProjection(t *testing.T) {
	ctx := t.Context()
	prior := assignmentConfig(t, `{"profile_id":"MP1","inherit":false,"route_override":{"changes":[{"id":"MB1","settings":"{\"labels\":[\"service\"]}"}]},"route_channels":{}}`)
	var d diag.Diagnostics
	omitted := assignmentConfig(t, "null")
	if got := plannedAssignment(ctx, prior, omitted, false, &d); !got.Equal(prior) {
		t.Fatal("unrelated edit changed the planned presentation")
	}
	for _, tc := range []struct {
		cfg                            string
		commonUnknown, channelsUnknown bool
	}{
		{"null", true, true},
		{`{"profile_id":"MP1"}`, true, true},
		{`{"route_override":{}}`, false, true},
		{`{"route_channels":{"telegram":{"thread":"{\"limit\":2}"}}}`, true, false},
		{`{"route_override":{},"route_channels":{}}`, false, false},
	} {
		cfg := assignmentConfig(t, tc.cfg)
		got := plannedAssignment(ctx, prior, cfg, true, &d).Attributes()
		if d.HasError() || !got["profile_id"].Equal(prior.Attributes()["profile_id"]) || !got["inherit"].Equal(prior.Attributes()["inherit"]) ||
			got["route_override"].IsUnknown() != tc.commonUnknown || got["route_channels"].IsUnknown() != tc.channelsUnknown {
			t.Fatalf("projection of %s: %v, %v", tc.cfg, got, d)
		}
		for key, value := range cfg.Attributes() {
			if !value.IsNull() && !value.Equal(got[key]) {
				t.Fatalf("%s changed a configured %s", tc.cfg, key)
			}
		}
	}
}

func TestMessageProfileErrorPath(t *testing.T) {
	for _, tc := range []struct {
		object  Object
		pointer string
		want    path.Path
	}{
		{Object{Schema: &organizationSchema}, "/default_profile_id", path.Root("default_message_profile_id")},
		{Object{Schema: &defaultRouteSchema}, "/profile_id", path.Root("message_profile").AtName("profile_id")},
		{Object{Schema: &routeSchema}, "/change/profile_id", path.Root("message_profile").AtName("profile_id")},
		{Object{Schema: &routeSchema}, "/replacements/0/profile_id", path.Root("message_profile").AtName("profile_id")},
		{Object{Schema: &messageProfileSchema}, "/default_profile_id", path.Root("default_profile_id")},
		{Object{Schema: &messageProfileSchema}, "/replacements/0/profile_id", path.Root("replacements").AtListIndex(0).AtName("profile_id")},
	} {
		err := &client.Error{Status: http.StatusUnprocessableEntity, Problem: client.Problem{
			Title: "Invalid assignment", Code: "validation_failed", Errors: []client.FieldError{{Pointer: tc.pointer, Code: "unknown_id"}},
		}}
		ds := tc.object.ErrorDiagnostics(t.Context(), "analyze", changeError(tc.object, err))
		if len(ds) != 1 {
			t.Fatalf("%s diagnostics: %v", tc.pointer, ds)
		}
		d, ok := ds[0].(diag.DiagnosticWithPath)
		if !ok || !d.Path().Equal(tc.want) || err.Problem.Errors[0].Pointer != tc.pointer {
			t.Errorf("%s: %v, want %s", tc.pointer, ds, tc.want)
		}
	}
}

func TestMessageProfileLegacyProjection(t *testing.T) {
	ctx := t.Context()
	var d diag.Diagnostics
	var route gen.Route
	if err := json.Unmarshal([]byte(`{
		"own_message_labels":true,"message_labels":["service"],
		"message_profile":{"profile_id":"MP1","route_override":{
			"changes":[{"id":"MB1","settings":{"labels":["service"],"enabled":false}}],
			"thread":{"limit":2}},"route_channels":{"telegram":{"changes":[{"id":"MB1","settings":{"labels":["service"]}},{"id":"MB2","settings":{"labels":["service"]}}]}}}
	}`), &route); err != nil {
		t.Fatal(err)
	}
	doc := gen.MessageProfileDocument{Blocks: []gen.MessageBlock{{Id: "MB1", Kind: "labels"}, {Id: "MB2", Kind: "alerts"}}}
	state := projectedAssignment(ctx, doc, &route, types.Object{}, nil, &d)
	want := assignmentConfig(t, `{"profile_id":"MP1","inherit":false,"route_override":{"changes":[{"id":"MB1","settings":"{\"enabled\":false}"}],"thread":"{\"limit\":2}"},"route_channels":{"telegram":{"changes":[{"id":"MB2","settings":"{\"labels\":[\"service\"]}"}]}}}`)
	if d.HasError() || !state.Equal(want) {
		t.Fatalf("projected assignment %v: %v", state, d)
	}
	submit := assignmentInput(state, &d)
	submit.RouteChannels = &gen.ProfileChannels{}
	retainLegacyProjection(doc, &route, new(declaredLayers(ctx, state, &d)), submit, route.MessageLabels, &d)
	channel, _ := json.Marshal(submit.RouteChannels)
	if string(channel) != `{"telegram":{"changes":[{"id":"MB1","settings":{"labels":["service"]}}]}}` {
		t.Fatalf("reset retained Alerts or lost the channel Labels pin: %s", channel)
	}
	got, _ := json.Marshal(submit.RouteOverride)
	expected, _ := json.Marshal(route.MessageProfile.RouteOverride)
	if d.HasError() || string(got) != string(expected) {
		t.Fatalf("lost legacy labels during layer replacement: %s", got)
	}
}

func TestMessageProfileLocalLabelIdentity(t *testing.T) {
	label := func(id string) gen.ProfileOverride {
		return gen.ProfileOverride{Blocks: &[]gen.MessageBlock{{Id: id, Kind: "labels"}}}
	}
	doc := gen.MessageProfileDocument{Blocks: []gen.MessageBlock{{Id: "MB1", Kind: "alerts"}}, ProfileChannels: &gen.ProfileChannels{"telegram": label("MB2")}}
	p := gen.RouteMessageProfile{RouteChannels: &gen.ProfileChannels{"slack": label("MB3")}}
	if len(labelBlockIDs(doc, p, "")) != 0 || !slices.Equal(labelBlockIDs(doc, p, "telegram"), []string{"MB2"}) || !slices.Equal(labelBlockIDs(doc, p, "slack"), []string{"MB3"}) {
		t.Fatal("wrong channel occurrence")
	}
	p.RouteOverride = new(label("MB4"))
	if !slices.Equal(labelBlockIDs(doc, p, ""), []string{"MB4"}) || !slices.Equal(labelBlockIDs(doc, p, "bridge"), []string{"MB4"}) || !slices.Equal(labelBlockIDs(doc, p, "slack"), []string{"MB4", "MB3"}) {
		t.Fatal("missing or ambiguous local occurrence")
	}
}

func TestMessageProfileRepeatedLabels(t *testing.T) {
	doc := gen.MessageProfileDocument{Blocks: []gen.MessageBlock{{Id: "MB1", Kind: "labels"}}}
	pin := func(id string) gen.MessageBlockChange {
		return gen.MessageBlockChange{Id: id, Settings: &map[string]any{"labels": []any{"service"}}}
	}
	before := gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Changes: &[]gen.MessageBlockChange{pin("MB1")}}}
	current := gen.Route{OwnMessageLabels: true, MessageLabels: []string{"service"}, MessageProfile: &before}
	second := []gen.MessageBlock{{Id: "MB2", Kind: "labels", Settings: map[string]any{"source": "group"}}}
	next := gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Blocks: &second}}
	var d diag.Diagnostics
	retainLegacyProjection(doc, &current, nil, &next, current.MessageLabels, &d)
	if d.HasError() || !declaresLabels(next.RouteOverride, "MB1") || declaresLabels(next.RouteOverride, "MB2") {
		t.Fatal("lost or moved the saved Labels pin")
	}
	current.MessageProfile = &next
	third := gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Blocks: &second, Thread: &map[string]any{"limit": 2}}}
	prior := &gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Blocks: &second}}
	retainLegacyProjection(doc, &current, prior, &third, current.MessageLabels, &d)
	if d.HasError() || !declaresLabels(third.RouteOverride, "MB1") {
		t.Fatal("next replacement lost the pin in a repeated kind")
	}
	*next.RouteOverride.Changes = append(*next.RouteOverride.Changes, pin("MB2"))
	// When only the second occurrence was explicit, removing it must
	// carry the first occurrence across the replacement, even if equal.
	mixed := &gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Blocks: &second, Changes: &[]gen.MessageBlockChange{pin("MB2")}}}
	carry := gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Blocks: &second}}
	retained := retainLegacyProjection(doc, &current, mixed, &carry, current.MessageLabels, &d)
	if d.HasError() || retained[""] != "MB1" || !declaresLabels(carry.RouteOverride, "MB1") || declaresLabels(carry.RouteOverride, "MB2") {
		t.Fatal("could not distinguish an explicit edit from a legacy pin")
	}
	reset := gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Blocks: &second}}
	retainLegacyProjection(doc, &current, prior, &reset, current.MessageLabels, &d)
	if !d.HasError() || reset.RouteOverride.Changes != nil {
		t.Fatal("guessed between two matching pins")
	}
}

func TestMessageProfileExplicitLabelResets(t *testing.T) {
	ctx := t.Context()
	doc := gen.MessageProfileDocument{Blocks: []gen.MessageBlock{{Id: "MB1", Kind: "labels"}, {Id: "MB2", Kind: "labels"}}}
	layer := func(ids ...string) *gen.ProfileOverride {
		v := &gen.ProfileOverride{}
		if len(ids) > 0 {
			var changes []gen.MessageBlockChange
			for _, id := range ids {
				changes = append(changes, gen.MessageBlockChange{Id: id, Settings: &map[string]any{"labels": []any{"service"}}})
			}
			v.Changes = &changes
		}
		return v
	}
	pair := func(first, second string) *gen.RouteMessageProfile {
		common := layer()
		channels := gen.ProfileChannels{}
		if first != "" {
			common = layer(first)
		}
		if second != "" {
			channels["telegram"] = *layer(second)
		}
		return &gen.RouteMessageProfile{RouteOverride: common, RouteChannels: &channels}
	}
	previous := &gen.RouteMessageProfile{RouteOverride: layer("MB1", "MB2"), RouteChannels: &gen.ProfileChannels{"telegram": *layer("MB2", "MB1")}}
	saved := gen.Route{OwnMessageLabels: true, MessageLabels: []string{"service"}, MessageProfile: previous}
	for _, tc := range []struct{ common, channel string }{{"MB1", "MB2"}, {"MB2", "MB1"}, {"", ""}} {
		var d diag.Diagnostics
		next := pair(tc.common, tc.channel)
		want := assignmentState(ctx, next, types.Object{}, &d)
		retained := retainLegacyProjection(doc, &saved, previous, next, saved.MessageLabels, &d)
		if d.HasError() || !assignmentState(ctx, next, types.Object{}, &d).Equal(want) {
			t.Fatal("restored an explicitly removed selection")
		}
		// Even a stale response must not be disguised as a successful reset.
		if projectedAssignment(ctx, doc, &saved, want, retained, &d).Equal(want) {
			t.Fatal("a stale selection disappeared from the response")
		}
		current := saved
		current.MessageProfile = next
		committed := projectedAssignment(ctx, doc, &current, want, retained, &d)
		if d.HasError() || !committed.Equal(want) {
			t.Fatal("write hid an explicit selection")
		}
		for _, prior := range []types.Object{committed, assignmentConfig(t, "null")} {
			observed := projectedAssignment(ctx, doc, &current, prior, nil, &d)
			refreshed := projectedAssignment(ctx, doc, &current, observed, nil, &d)
			if d.HasError() || !observed.Equal(want) || !refreshed.Equal(want) {
				t.Fatal("import or refresh hid an explicit selection")
			}
		}
	}
	var d diag.Diagnostics
	imported := projectedAssignment(ctx, doc, &saved, assignmentConfig(t, "null"), nil, &d)
	if d.HasError() || !imported.Equal(assignmentState(ctx, previous, types.Object{}, &d)) {
		t.Fatal("import chose one of two identical selections")
	}
	retainLegacyProjection(doc, &saved, nil, pair("MB1", "MB2"), saved.MessageLabels, &d)
	if !d.HasError() {
		t.Fatal("direct adoption inferred prior ownership from the new layer")
	}
}

// Explicit selections can cease to exist without changing the independent
// message_labels value. Only a single common occurrence projects that value.
func TestMessageProfileLabelTransitions(t *testing.T) {
	ctx := t.Context()
	doc := gen.MessageProfileDocument{}
	layers := func(count int, explicit bool) *gen.RouteMessageProfile {
		v := &gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{}, RouteChannels: &gen.ProfileChannels{}}
		if count == 0 {
			return v
		}
		var blocks []gen.MessageBlock
		var changes []gen.MessageBlockChange
		for _, id := range []string{"MB1", "MB2"}[:count] {
			blocks = append(blocks, gen.MessageBlock{Id: id, Kind: "labels", Settings: map[string]any{"source": "group"}})
			if explicit {
				changes = append(changes, gen.MessageBlockChange{Id: id, Settings: &map[string]any{"labels": []any{"service"}}})
			}
		}
		v.RouteOverride.Blocks = &blocks
		if explicit {
			v.RouteOverride.Changes = &changes
			(*v.RouteChannels)["telegram"] = gen.ProfileOverride{Changes: &changes}
		}
		return v
	}
	for from := range 3 {
		previous := layers(from, true)
		current := gen.Route{MessageProfile: previous, OwnMessageLabels: true, MessageLabels: []string{"service"}}
		for to := range 3 {
			var d diag.Diagnostics
			next := layers(to, false)
			want := assignmentState(ctx, next, types.Object{}, &d)
			retained := retainLegacyProjection(doc, &current, previous, next, current.MessageLabels, &d)
			pinned := next.RouteOverride.Changes
			if d.HasError() || len(*next.RouteChannels) != 0 || (pinned != nil) != (to == 1) {
				t.Fatalf("%d→%d: wrong common or channel selection: %v", from, to, d)
			}
			if to == 1 && (len(*pinned) != 1 || (*pinned)[0].Id != "MB1" || !projectsLabels((*pinned)[0], current.MessageLabels) || retained[""] != "MB1") {
				t.Fatalf("%d→%d: missing Route list on the single Labels block", from, to)
			}
			read := current
			read.MessageProfile = next
			state := projectedAssignment(ctx, doc, &read, want, retained, &d)
			again := projectedAssignment(ctx, doc, &read, state, nil, &d)
			if d.HasError() || !state.Equal(want) || !again.Equal(want) {
				t.Fatalf("%d→%d: projection changed the requested state: %v", from, to, d)
			}
		}
		var d diag.Diagnostics
		omitted := new(gen.RouteMessageProfile)
		retainLegacyProjection(doc, &current, previous, omitted, current.MessageLabels, &d)
		if d.HasError() || omitted.RouteOverride != nil || omitted.RouteChannels != nil {
			t.Fatalf("%d: materialized an omitted layer", from)
		}
	}
}

func TestMessageProfileChangedLabelBinding(t *testing.T) {
	ctx := t.Context()
	blocks := []gen.MessageBlock{{Id: "MB1", Kind: "labels"}}
	old := gen.ProfileOverride{Changes: &[]gen.MessageBlockChange{{Id: "MB1", Settings: &map[string]any{"labels": []any{"service"}}}}}
	thread := gen.ProfileOverride{Thread: &map[string]any{"limit": 3}}
	for _, tc := range []struct {
		name                      string
		channelOnly, clearChannel bool
	}{
		{"common", false, false},
		{"channel", true, false},
		{"cleared channel", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := gen.MessageProfileDocument{Blocks: blocks}
			previous := &gen.RouteMessageProfile{RouteOverride: &old}
			next := &gen.RouteMessageProfile{RouteOverride: new(thread), RouteChannels: &gen.ProfileChannels{"telegram": thread}}
			target := ""
			if tc.channelOnly {
				target = "telegram"
				doc = gen.MessageProfileDocument{ProfileChannels: &gen.ProfileChannels{"telegram": {Blocks: &blocks}}}
				previous = &gen.RouteMessageProfile{RouteChannels: &gen.ProfileChannels{"telegram": old}}
				if tc.clearChannel {
					next.RouteChannels = &gen.ProfileChannels{}
				}
			}
			current := gen.Route{MessageProfile: previous, OwnMessageLabels: true, MessageLabels: []string{"service"}}
			var d diag.Diagnostics
			want := assignmentState(ctx, next, types.Object{}, &d)
			labels := []string{"namespace"}
			retained := retainLegacyProjection(doc, &current, &gen.RouteMessageProfile{}, next, labels, &d)
			layer := routeLayer(next, target)
			if d.HasError() || layer.Changes == nil || len(*layer.Changes) != 1 || (*layer.Changes)[0].Id != "MB1" || !projectsLabels((*layer.Changes)[0], labels) {
				t.Fatalf("replacement omitted the new selection: %v", d)
			}
			if tc.channelOnly && next.RouteOverride.Changes != nil || !tc.channelOnly && routeLayer(next, "telegram").Changes != nil {
				t.Fatal("replacement pinned a selection in an unrelated layer")
			}
			current.MessageLabels = labels
			current.MessageProfile = next
			state := projectedAssignment(ctx, doc, &current, want, retained, &d)
			if d.HasError() || !state.Equal(want) {
				t.Fatalf("replacement changed the explicit Thread or exposed a synthetic selection: %v", d)
			}
		})
	}
}

func TestMessageProfileLabelListTypes(t *testing.T) {
	root := path.Root("message_profile")
	for _, channel := range []string{"", "telegram"} {
		for _, field := range []string{"blocks", "changes"} {
			for _, tc := range []struct {
				settings          string
				invalid, explicit bool
			}{
				{`{"enabled":false}`, false, false},
				{`{"labels":[]}`, false, true},
				{`{"labels":["service"]}`, false, true},
				{`{"labels":null}`, true, true},
				{`{"labels":false}`, true, true},
				{`{"labels":["service",null]}`, true, true},
				{`{"labels":["service",2]}`, true, true},
				{`{"labels":[{}]}`, true, true},
			} {
				entry := map[string]any{"id": "MB1", "settings": tc.settings}
				if field == "blocks" {
					entry["kind"] = "labels"
				}
				layer := map[string]any{field: []any{entry}, "thread": `{"limit":2}`}
				cfg := map[string]any{"route_override": layer}
				at := root.AtName("route_override")
				if channel != "" {
					cfg = map[string]any{"route_channels": map[string]any{channel: layer}}
					at = root.AtName("route_channels").AtMapKey(channel)
				}
				raw, err := json.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				var d diag.Diagnostics
				p := assignmentInput(assignmentConfig(t, string(raw)), &d)
				if d.HasError() != tc.invalid {
					t.Fatalf("unexpected result for %s: %v", raw, d)
				}
				if tc.invalid {
					diagnostic, ok := d[0].(diag.DiagnosticWithPath)
					if !ok || !diagnostic.Path().Equal(at.AtName(field).AtListIndex(0).AtName("settings")) || d[0].Summary() != "Invalid Route label list" {
						t.Fatalf("wrong diagnostic for %s: %v", raw, d)
					}
				}
				selection := routeLayer(p, channel)
				_, set := localLabelSelection(selection, "MB1")
				if set != tc.explicit || field == "changes" && declaresLabels(selection, "MB1") != set {
					t.Fatalf("lost key presence for %s", raw)
				}
			}
		}
	}
	var d diag.Diagnostics
	assignmentInput(assignmentConfig(t, `{"route_override":{"changes":[{"id":"MB2","settings":"{\"labels\":\"all\"}"}]}}`), &d)
	if d.HasError() {
		t.Fatal("a string mode on Alerts must remain valid")
	}
}

func TestMessageProfileLabelOwnership(t *testing.T) {
	doc := gen.MessageProfileDocument{Blocks: []gen.MessageBlock{{Id: "MB1", Kind: "labels"}, {Id: "MB2", Kind: "alerts"}}}
	for _, channel := range []string{"", "telegram"} {
		for _, list := range [][]string{{"service"}, {}} {
			for _, id := range []string{"MB1", "MB2"} {
				var layer gen.ProfileOverride
				bindLabels(&layer, id, list)
				p := &gen.RouteMessageProfile{RouteOverride: &layer}
				if channel != "" {
					p = &gen.RouteMessageProfile{RouteChannels: &gen.ProfileChannels{channel: layer}}
				}
				for _, tc := range []struct {
					own    bool
					labels []string
					reject bool
				}{{false, nil, true}, {true, []string{"zone"}, true}, {true, list, false}} {
					var d diag.Diagnostics
					checkLabelOwnership(doc, *p, p, tc.own, tc.labels, &d)
					if d.HasError() != (tc.reject && id == "MB1") || !projectsLabels((*layer.Changes)[0], list) {
						t.Fatalf("channel %q block %s list %v ownership %v: %v", channel, id, list, tc.own, d)
					}
				}
			}
		}
	}
}

func TestMessageProfileLabelConstraints(t *testing.T) {
	doc := gen.MessageProfileDocument{Blocks: []gen.MessageBlock{{Id: "MB1", Kind: "labels", Settings: map[string]any{"labels": []any{"namespace"}}}}}
	edit := func(label string) *gen.ProfileOverride {
		return &gen.ProfileOverride{Changes: &[]gen.MessageBlockChange{{Id: "MB1", Settings: &map[string]any{"labels": []any{label}}}}}
	}
	previous := &gen.RouteMessageProfile{RouteOverride: edit("service")}
	current := gen.Route{MessageProfile: previous, OwnMessageLabels: true, MessageLabels: []string{"service"}}
	for _, tc := range []struct {
		list, block               string
		channel, change, conflict bool
	}{
		{"service", "service", false, false, false},
		{"service", "namespace", false, false, true},
		{"service", "namespace", true, false, false},
		{"service", "service", true, false, false},
		{"pod", "service", false, true, true},
		{"pod", "service", true, true, true},
		{"pod", "pod", false, true, false},
	} {
		next := &gen.RouteMessageProfile{RouteOverride: edit(tc.block)}
		if tc.channel {
			next.RouteChannels = &gen.ProfileChannels{"telegram": *next.RouteOverride}
			next.RouteOverride = nil
		}
		var d diag.Diagnostics
		retained := retainLegacyProjection(doc, &current, previous, next, []string{tc.list}, &d)
		if d.HasError() != tc.conflict || (retained == nil) != tc.change || retained[""] != "" || retained["telegram"] != "" {
			t.Fatalf("%+v: wrong projection %v: %v", tc, retained, d)
		}
	}
	for _, label := range []string{"service", "namespace"} {
		var d diag.Diagnostics
		next := &gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Blocks: &[]gen.MessageBlock{
			{Id: "MB2", Kind: "labels", Settings: map[string]any{"labels": []any{label}}},
		}}}
		retainLegacyProjection(gen.MessageProfileDocument{}, &current, previous, next, current.MessageLabels, &d)
		if d.HasError() != (label != "service") || next.RouteOverride.Changes != nil {
			t.Fatalf("ignored labels in a local block: %v", d)
		}
	}
	// Pin an explicit empty list alongside a position and another setting.
	current.MessageLabels = []string{}
	next := &gen.RouteMessageProfile{RouteOverride: &gen.ProfileOverride{Changes: &[]gen.MessageBlockChange{
		{Id: "MB1", Before: new("MB3"), Settings: &map[string]any{"enabled": false}},
	}}}
	var d diag.Diagnostics
	retainLegacyProjection(doc, &current, previous, next, current.MessageLabels, &d)
	edits := *next.RouteOverride.Changes
	if d.HasError() || len(edits) != 1 || !projectsLabels(edits[0], []string{}) || edits[0].Before == nil || *edits[0].Before != "MB3" || (*edits[0].Settings)["enabled"] != false {
		t.Fatal("binding an empty list lost a setting or move")
	}
}

func TestMessageProfileChangeIDs(t *testing.T) {
	var op gen.ProfileChange
	op.OwningTeamId.Set("TM1")
	op.ProfileId.Set("MP1")
	op.DefaultProfileId = new("MP2")
	op.RouteId = new("RT1")
	op.BlockId = new("MB1")
	op.ResetRouteIds = &[]string{"RT2"}
	replacement := gen.ProfileReplacement{RouteId: "RT3"}
	replacement.ProfileId.Set("MP3")
	op.Replacements = &[]gen.ProfileReplacement{replacement}
	var d diag.Diagnostics
	validateChangeIDs(op, &d)
	if d.HasError() {
		t.Fatal(d)
	}
	op.OwningTeamId.Set("tm1")
	op.ProfileId.Set("mp1")
	op.DefaultProfileId = new("mp2")
	op.RouteId = new("rt1")
	op.BlockId = new("mb1")
	op.ResetRouteIds = &[]string{"rt2"}
	replacement.RouteId = "rt3"
	replacement.ProfileId.Set("mp3")
	op.Replacements = &[]gen.ProfileReplacement{replacement}
	validateChangeIDs(op, &d)
	if len(d.Errors()) != 8 {
		t.Fatalf("expected each ID to be rejected: %v", d)
	}
}
