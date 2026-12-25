// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func blockList(required bool) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Required: required, Optional: !required,
		MarkdownDescription: "Message blocks in display order. Keep each block's ID when moving it.",
		NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"id":       schema.StringAttribute{Required: true, MarkdownDescription: "A distinct canonical Message block public ID (MB and twelve upper-case Crockford base32 characters)."},
			"kind":     schema.StringAttribute{Required: true, MarkdownDescription: "The kind of this occurrence, such as heading, labels or alerts."},
			"settings": schema.StringAttribute{Required: true, MarkdownDescription: "Settings for this kind as a JSON object. Use jsonencode, including for an empty object."},
		}},
	}
}

func overrideAttributes(route bool) map[string]schema.Attribute {
	fields := map[string]schema.Attribute{
		"blocks":       blockList(false),
		"order":        schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Local order of middle blocks by ID."},
		"thread":       threadAttribute(),
		"reset_thread": schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Thread settings to reset. Omit these keys from thread."},
		"changes": schema.ListNestedAttribute{Optional: true, MarkdownDescription: "Sparse edits and moves by Message block ID.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"id":       schema.StringAttribute{Required: true, MarkdownDescription: "The Message block ID."},
				"settings": schema.StringAttribute{Optional: true, MarkdownDescription: "Settings to pin as a JSON object, including false, empty lists and values equal to the parent."},
				"reset":    schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Names of settings to reset. Omit these keys from settings."},
				"after":    schema.StringAttribute{Optional: true, MarkdownDescription: "Move after this Message block ID."},
				"before":   schema.StringAttribute{Optional: true, MarkdownDescription: "Move before this Message block ID when the predecessor is absent."},
			}}},
	}
	if route {
		// A Route layer is replaced in full. Unlike document overrides,
		// its reset commands are consumed by the write and never returned.
		delete(fields, "reset_thread")
		delete(fields["changes"].(schema.ListNestedAttribute).NestedObject.Attributes, "reset")
	}
	return fields
}

func threadAttribute() schema.StringAttribute {
	return schema.StringAttribute{Optional: true, MarkdownDescription: "Thread overrides of the Alert style as a JSON object, for example jsonencode({ limit = 3 })."}
}

func channelsAttribute(kept bool) schema.MapNestedAttribute {
	return schema.MapNestedAttribute{Optional: true, Computed: kept,
		MarkdownDescription: "Differences by messenger (mattermost, slack, telegram, bridge). An empty map clears the layer.",
		NestedObject:        schema.NestedAttributeObject{Attributes: overrideAttributes(kept)}}
}

func documentAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{Required: true, MarkdownDescription: "The common presentation and its messenger differences.",
		Attributes: map[string]schema.Attribute{
			"blocks":             blockList(true),
			"profile_channels":   channelsAttribute(false),
			"thread":             threadAttribute(),
			"ack_timeout_notice": schema.StringAttribute{Optional: true, MarkdownDescription: "Ack timeout notice template."},
		}}
}

// Muster accepts aliases in public IDs but always returns the canonical
// spelling. Terraform requires a configured value to survive the write.
func canonicalProfileID(id string) bool {
	return id != "" && id == strings.ToUpper(id) && !strings.ContainsAny(id, "ILOU")
}

const profileIDHint = "Use the canonical upper-case ID returned by Muster, without I, L, O or U."

// The typed Terraform objects mirror the API. The only open objects are settings
// and thread. Keep their contents intact, including booleans and heterogeneous lists.
func profileInput(v attr.Value, field string) (any, error) {
	if v.IsUnknown() {
		return nil, fmt.Errorf("%s is still unknown", field)
	}
	if v.IsNull() {
		return nil, nil
	}
	switch x := v.(type) {
	case types.String:
		switch field {
		case "id", "before", "after", "order", "profile_id":
			if !canonicalProfileID(x.ValueString()) {
				return nil, fmt.Errorf("noncanonical public ID. %s", profileIDHint)
			}
		}
		if field != "settings" && field != "thread" {
			return x.ValueString(), nil
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(x.ValueString()), &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("%s must be a JSON object. Use jsonencode({ ... })", field)
		}
		if rules, ok := obj["rules"].([]any); ok {
			for i, value := range rules {
				id, ok := value.(string)
				if !ok || !canonicalProfileID(id) {
					return nil, fmt.Errorf("rules[%d]: noncanonical public ID. %s", i, profileIDHint)
				}
			}
		}
		return obj, nil
	case types.Bool:
		return x.ValueBool(), nil
	case types.List:
		values := make([]any, 0, len(x.Elements()))
		for i, element := range x.Elements() {
			if element.IsNull() {
				return nil, fmt.Errorf("%s[%d] must have a value", field, i)
			}
			value, err := profileInput(element, field)
			if err != nil {
				return nil, fmt.Errorf("%s[%d]: %w", field, i, err)
			}
			values = append(values, value)
		}
		return values, nil
	case types.Map:
		return profileFieldsInput(x.Elements())
	case types.Object:
		return profileFieldsInput(x.Attributes())
	default:
		return nil, fmt.Errorf("unexpected type %T for %s", v, field)
	}
}

func profileFieldsInput(attrs map[string]attr.Value) (map[string]any, error) {
	obj := make(map[string]any)
	for k, a := range attrs {
		if a.IsNull() {
			continue
		}
		v, err := profileInput(a, k)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		obj[k] = v
	}
	for _, pair := range [][2]string{{"settings", "reset"}, {"thread", "reset_thread"}} {
		settings, _ := obj[pair[0]].(map[string]any)
		reset, _ := obj[pair[1]].([]any)
		for _, key := range reset {
			if name, ok := key.(string); ok {
				if _, set := settings[name]; set {
					return nil, fmt.Errorf("cannot set and reset %q together. Remove it from %s or from %s", name, pair[0], pair[1])
				}
			}
		}
	}
	return obj, nil
}

func decodeProfile(v attr.Value, dst any, diags *diag.Diagnostics) {
	input, err := profileInput(v, "value")
	if err == nil {
		var raw []byte
		raw, err = json.Marshal(input)
		if err == nil {
			err = json.Unmarshal(raw, dst)
		}
	}
	if err != nil {
		diags.AddError("Invalid Message profile configuration", err.Error())
	}
}

// encodeSettings preserves the configured JSON spelling when a read returns
// equivalent data. Muster can omit empty optional lists and objects.
func encodeSettings(v any, prior attr.Value) error {
	switch x := v.(type) {
	case map[string]any:
		var attrs map[string]attr.Value
		switch p := prior.(type) {
		case types.Object:
			attrs = p.Attributes()
		case types.Map:
			attrs = p.Elements()
		}
		for k, a := range attrs {
			if _, ok := x[k]; ok || !known(a) {
				continue
			}
			switch p := a.(type) {
			case types.Map:
				if len(p.Elements()) == 0 {
					x[k] = map[string]any{}
				}
			case types.List:
				if len(p.Elements()) == 0 {
					x[k] = []any{}
				}
			case types.String:
				if k == "settings" || k == "thread" {
					if obj, err := profileInput(p, k); err == nil && reflect.DeepEqual(obj, map[string]any{}) {
						x[k] = obj
					}
				}
			}
		}
		for k, value := range x {
			if k == "settings" || k == "thread" {
				raw, err := json.Marshal(value)
				if err != nil {
					return err
				}
				x[k] = string(raw)
				if p, ok := attrs[k].(types.String); ok && known(p) {
					if obj, err := profileInput(p, k); err == nil && reflect.DeepEqual(obj, value) {
						x[k] = p.ValueString()
					}
				}
				continue
			}
			if err := encodeSettings(value, attrs[k]); err != nil {
				return err
			}
		}
	case []any:
		p, _ := prior.(types.List)
		items := p.Elements()
		for i, item := range x {
			var previous attr.Value
			if i < len(items) {
				previous = items[i]
			}
			if err := encodeSettings(item, previous); err != nil {
				return err
			}
		}
	}
	return nil
}

func profileObject(ctx context.Context, typ types.ObjectType, src any, prior types.Object, diags *diag.Diagnostics) types.Object {
	raw, err := json.Marshal(src)
	var fields map[string]any
	if err == nil {
		err = json.Unmarshal(raw, &fields)
	}
	if err == nil && fields != nil {
		err = encodeSettings(fields, prior)
		if err == nil {
			raw, err = json.Marshal(fields)
		}
	}
	if err == nil {
		var tf tftypes.Value
		tf, err = tftypes.ValueFromJSONWithOpts(raw, typ.TerraformType(ctx), tftypes.ValueFromJSONOpts{})
		if err == nil {
			var value attr.Value
			value, err = typ.ValueFromTerraform(ctx, tf)
			if err == nil {
				return value.(types.Object)
			}
		}
	}
	diags.AddError("Cannot read Message profile data", err.Error())
	return types.ObjectNull(typ.AttrTypes)
}
