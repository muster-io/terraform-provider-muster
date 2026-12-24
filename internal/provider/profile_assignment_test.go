// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"encoding/json"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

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
	for _, s := range []string{`{"inherit":true,"profile_id":"MP1"}`, `{"inherit":false}`} {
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
	if op := routeOperation(prior, prior.OwningTeamID, nil, &d); op.Action != "" {
		t.Error("omission changed the assignment")
	}
	if op := routeOperation(prior, prior.OwningTeamID, reset, &d); op.Action != gen.AssignRoute || !op.ProfileId.IsNull() {
		t.Errorf("inheritance: %+v", op)
	}
	op := routeOperation(prior, types.StringNull(), reset, &d)
	if d.HasError() || op.Action != gen.ChangeRouteOwner || !op.OwningTeamId.IsNull() || op.Replacements == nil ||
		(*op.Replacements)[0].RouteId != "RT1" || !(*op.Replacements)[0].ProfileId.IsNull() {
		t.Fatalf("replacement: %+v, %v", op, d)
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
