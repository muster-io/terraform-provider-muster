// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

func TestMessageProfileLayers(t *testing.T) {
	ctx := t.Context()
	typ := nestedType(ctx, messageProfileSchema, path.Root("document"))
	var doc gen.MessageProfileDocument
	if err := json.Unmarshal([]byte(`{
		"blocks":[
			{"id":"MB000000000001","kind":"heading","settings":{"show_number":true}},
			{"id":"MB000000000002","kind":"labels","settings":{"source":"group"}},
			{"id":"MB000000000003","kind":"labels","settings":{"source":"group"}}
		],
		"profile_channels":{"telegram":{
			"blocks":[{"id":"MB000000000004","kind":"labels","settings":{"source":"group"}}],
			"changes":[
				{"id":"MB000000000001","settings":{"show_number":false}},
				{"id":"MB000000000002","settings":{"source":"group","exclude":[]},"reset":["include"],"before":"MB000000000003"},
				{"id":"MB000000000004","after":"MB000000000002"}
			],
			"order":["MB000000000002","MB000000000003"],
			"thread":{"limit":2},"reset_thread":["format"]
		}},
		"thread":{"limit":4}
	}`), &doc); err != nil {
		t.Fatal(err)
	}
	var d diag.Diagnostics
	v := profileObject(ctx, typ, doc, types.ObjectNull(typ.AttrTypes), &d)
	var got gen.MessageProfileDocument
	decodeProfile(v, &got, &d)
	if d.HasError() || !reflect.DeepEqual(got, doc) {
		t.Fatalf("round trip: %+v, %v", got, d)
	}
	doc.Blocks[1], doc.Blocks[2] = doc.Blocks[2], doc.Blocks[1]
	doc.Blocks[0].Settings["show_number"] = false
	edited := profileObject(ctx, typ, doc, v, &d)
	if edited.Equal(v) {
		t.Fatal("reorder and edit lost")
	}
	if !edited.Attributes()["profile_channels"].Equal(v.Attributes()["profile_channels"]) {
		t.Fatal("a parent edit rewrote explicit differences")
	}
	var old, newDoc messageProfileModel
	old.Document = v
	newDoc.Document = edited
	if op := newDoc.operation(ctx, old, false, &d); d.HasError() || op.Action != "" {
		t.Fatalf("move treated as removal: %v, %v", op, d)
	}
	doc.Blocks = doc.Blocks[:2]
	newDoc.Document = profileObject(ctx, typ, doc, v, &d)
	if op := newDoc.operation(ctx, old, false, &d); d.HasError() || op.Action != gen.DeleteBlock || *op.BlockId != "MB000000000002" {
		t.Fatalf("removal: %v, %v", op, d)
	}
	doc.Blocks = doc.Blocks[:1]
	newDoc.Document = profileObject(ctx, typ, doc, v, &d)
	newDoc.operation(ctx, old, false, &d)
	if !d.HasError() {
		t.Fatal("two deletions accepted")
	}
}

func TestProfileCanonicalIDs(t *testing.T) {
	for field, value := range map[string]string{
		"id": "mb000000000001", "before": "MB00000000000I", "after": "MB00000000000O",
		"order": "MB00000000000L", "profile_id": "mp000000000001", "settings": `{"rules":["kr000000000001"]}`,
	} {
		if _, err := profileInput(types.StringValue(value), field); err == nil {
			t.Errorf("accepted %s for %s", value, field)
		}
	}
}

func TestProfileSettingsOnlyObjects(t *testing.T) {
	for _, v := range []types.String{types.StringValue("["), types.StringValue("[]"), types.StringValue("null"), types.StringUnknown()} {
		if _, err := profileInput(v, "settings"); err == nil {
			t.Errorf("accepted %v", v)
		}
	}
}
