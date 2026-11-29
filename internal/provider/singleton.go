// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/muster-io/terraform-provider-muster/internal/client"
)

// Singleton is the lifecycle of an object that exists once, such as the Organization's settings or the Default route
// (C-33.FR-14): the provider never creates or deletes it. Create adopts it: it reads the object and writes the
// configured attributes onto that read with its ETag, so that what the configuration leaves out keeps Muster's value.
// Read and Update are those of any resource. Delete changes nothing but clears managed_by, and warns that the object
// stays in Muster. Any import id imports it (ImportSingleton). R is the object as read, I its request body.
type Singleton[R, I any] struct {
	// Object names the object in diagnostics; an empty Name is taken from the read through NameOf.
	Object Object
	NameOf func(read *R) string
	// Get reads the object and its ETag.
	Get func(ctx context.Context) (*R, string, error)
	// Put writes the object with If-Match: etag, and returns Muster's answer and its ETag.
	Put func(ctx context.Context, etag string, body I) (*R, string, error)
	// Input is the request body that writes read back as it is, with managed_by left out.
	Input func(read *R) I
	// Kept says why the object is never deleted, for the warning of Release; empty for an object that exists once.
	Kept string
}

func (s *Singleton[R, I]) get(ctx context.Context) (*R, string, error) {
	read, etag, err := s.Get(ctx)
	if err == nil && s.Object.Name == "" && s.NameOf != nil {
		s.Object.Name = s.NameOf(read)
	}
	return read, etag, err
}

// Read reads the object for the Read of the resource; found is false when Muster answered 404, which removes the
// resource from state.
func (s Singleton[R, I]) Read(ctx context.Context, state *tfsdk.State) (*R, string, bool, diag.Diagnostics) {
	read, etag, err := s.get(ctx)
	if RemoveIfNotFound(ctx, err, state) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, s.Object.ErrorDiagnostics(ctx, "read", err)
	}
	return read, etag, true, nil
}

// Write is the write of Create and Update: it reads the object, changes the body of that read with build, marks it
// managed_by terraform and writes it with If-Match: etag, the ETag of the state; an empty etag, on create, sends the
// ETag of that read, which adopts the object. It returns Muster's answer and its ETag.
func (s Singleton[R, I]) Write(ctx context.Context, etag string, build func(body *I) diag.Diagnostics) (*R, string,
	diag.Diagnostics) {
	read, readETag, err := s.get(ctx)
	if err != nil {
		return nil, "", s.Object.ErrorDiagnostics(ctx, "read", err)
	}
	if etag == "" {
		etag = readETag
	}
	body := s.Input(read)
	diags := build(&body)
	diags.Append(RequireManagedBy(&body)...)
	if diags.HasError() {
		return nil, "", diags
	}
	written, writtenETag, err := s.Put(ctx, etag, body)
	if err != nil {
		diags.Append(s.Object.ErrorDiagnostics(ctx, "update", err)...)
		return nil, "", diags
	}
	return written, writtenETag, diags
}

// Release is the Delete of the resource: it writes the object back as read, with managed_by null and If-Match: etag,
// the ETag of the state, and warns that the object stays in Muster.
func (s Singleton[R, I]) Release(ctx context.Context, etag string) diag.Diagnostics {
	read, readETag, err := s.get(ctx)
	if err != nil {
		return s.Object.ErrorDiagnostics(ctx, "read", err)
	}
	if etag == "" {
		etag = readETag
	}
	body := s.Input(read)
	if !ClearManagedBy(&body) {
		return diag.Diagnostics{diag.NewErrorDiagnostic("Provider bug: the request body has no managed_by",
			fmt.Sprintf("The provider cannot clear the mark of %s in the request body %T. Report this to the "+
				"provider's maintainers.", s.Object.Kind, body))}
	}
	if _, _, err := s.Put(ctx, etag, body); err != nil {
		return s.Object.ErrorDiagnostics(ctx, "update", err)
	}
	kept := s.Kept
	if kept == "" {
		kept = "exists once and is never deleted"
	}
	var diags diag.Diagnostics
	diags.AddWarning(fmt.Sprintf("%s stays in Muster; Terraform no longer manages it.", s.Object.Kind),
		fmt.Sprintf("%s %s: destroying its resource changed none of its settings and only cleared its managed_by "+
			"mark.", s.Object.Kind, kept))
	return diags
}

// ImportSingleton imports an object that exists once by any id, which it ignores; the Read that follows fills the
// state.
func ImportSingleton(ctx context.Context, _ resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("etag"), types.StringValue(""))...)
}

// KeepPlanUnchanged is the ModifyPlan of an object that exists once. Terraform proposes a change for an optional and
// computed nested attribute that the configuration leaves out, although its plan modifier keeps the prior value, and
// the framework then plans the etag unknown: an update that changes nothing. When the plan with the prior etag is
// the prior state, it keeps that etag, so that the plan has no change.
func KeepPlanUnchanged(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || resp.Plan.Raw.IsNull() {
		return
	}
	var etag types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("etag"), &etag)...)
	unchanged := resp.Plan
	resp.Diagnostics.Append(unchanged.SetAttribute(ctx, path.Root("etag"), etag)...)
	if !resp.Diagnostics.HasError() && unchanged.Raw.Equal(req.State.Raw) {
		resp.Plan = unchanged
	}
}

// ClearManagedBy sets the nullable field of body, a pointer to a request body struct, whose JSON name is managed_by,
// to null, which clears the mark. It reports whether body has such a field.
func ClearManagedBy(body any) bool {
	v := reflect.ValueOf(body)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return false
	}
	s := v.Elem()
	for i := range s.NumField() {
		f := s.Type().Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		t := f.Type
		if name != "managed_by" || !f.IsExported() || t.Kind() != reflect.Map || t.Key().Kind() != reflect.Bool ||
			t.Elem().Kind() != reflect.String {
			continue
		}
		m := reflect.MakeMapWithSize(t, 1)
		m.SetMapIndex(reflect.ValueOf(false).Convert(t.Key()), reflect.Zero(t.Elem()))
		s.Field(i).Set(m)
		return true
	}
	return false
}

// answerOf is the object of Muster's 2xx answer and its ETag: the header, or the object's etag when the header is
// missing.
func answerOf[T any](resp *http.Response, body []byte, value *T, etagOf func(*T) *string) (*T, string, error) {
	if err := client.CheckResponse(resp, body); err != nil {
		return nil, "", err
	}
	if value == nil {
		return nil, "", fmt.Errorf("no object in the answer %d of Muster", resp.StatusCode)
	}
	etag := client.ETag(resp)
	if etag == "" {
		if e := etagOf(value); e != nil {
			etag = *e
		}
	}
	return value, etag, nil
}

// configuredClient holds the client that the provider's Configure made, for the resources that embed it.
type configuredClient struct {
	client *client.Client
}

func (c *configuredClient) Configure(_ context.Context, req resource.ConfigureRequest,
	resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	cl, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("The resource got %T instead of the "+
			"provider's client. Report this to the provider's maintainers.", req.ProviderData))
		return
	}
	c.client = cl
}

func (c *configuredClient) ready(diags *diag.Diagnostics) bool {
	if c.client == nil {
		diags.AddError("Provider not configured", "The resource has no client of Muster: the provider was not "+
			"configured.")
		return false
	}
	return true
}

// change is what a create or an update writes: the plan, the configuration, for the write-only attributes, and the
// prior state, nil on create.
type change struct {
	config tfsdk.Config
	plan   tfsdk.Plan
	state  *tfsdk.State
}

// secret is SecretToSend for the Secret name under base.
func (c change) secret(ctx context.Context, base path.Path, name string, diags *diag.Diagnostics) (string, bool) {
	value, send, d := SecretToSend(ctx, base, name, c.config, c.plan, c.state)
	diags.Append(d...)
	return value, send && !d.HasError()
}

const keptNote = " Left out, it keeps its value in Muster, which is read into the state."

// The kept attributes of an object that exists once are optional and computed: one that the configuration leaves out
// keeps Muster's value, read into the state, without a difference in the plan.

func keptString(description string) schema.StringAttribute {
	return schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: description + keptNote,
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
}

func keptBool(description string) schema.BoolAttribute {
	return schema.BoolAttribute{Optional: true, Computed: true, MarkdownDescription: description + keptNote,
		PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}}
}

func keptInt64(description string) schema.Int64Attribute {
	return schema.Int64Attribute{Optional: true, Computed: true, MarkdownDescription: description + keptNote,
		PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}}
}

func keptStringList(description string) schema.ListAttribute {
	return schema.ListAttribute{Optional: true, Computed: true, ElementType: types.StringType,
		MarkdownDescription: description + keptNote,
		PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()}}
}

func keptStringSet(description string) schema.SetAttribute {
	return schema.SetAttribute{Optional: true, Computed: true, ElementType: types.StringType,
		MarkdownDescription: description + keptNote,
		PlanModifiers:       []planmodifier.Set{setplanmodifier.UseStateForUnknown()}}
}

func keptList(description string, attributes map[string]schema.Attribute) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{Optional: true, Computed: true, MarkdownDescription: description + keptNote,
		NestedObject:  schema.NestedAttributeObject{Attributes: attributes},
		PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()}}
}

func keptObject(description string, attributes map[string]schema.Attribute) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{Optional: true, Computed: true, MarkdownDescription: description + keptNote,
		Attributes:    attributes,
		PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()}}
}

func known(v attr.Value) bool {
	return !v.IsNull() && !v.IsUnknown()
}

// nestedType is the object type of the nested attribute at p: its own, or its list's element type.
func nestedType(ctx context.Context, sch schema.Schema, p path.Path) basetypes.ObjectType {
	t, _ := sch.TypeAtPath(ctx, p)
	if l, ok := t.(basetypes.ListType); ok {
		t = l.ElemType
	}
	o, _ := t.(basetypes.ObjectType)
	return o
}

// objectOf is the object value of model, a struct with tfsdk tags, of type t.
func objectOf(ctx context.Context, t basetypes.ObjectType, model any, diags *diag.Diagnostics) types.Object {
	v, d := types.ObjectValueFrom(ctx, t.AttrTypes, model)
	diags.Append(d...)
	return v
}

// listOf is the list value of items, structs with tfsdk tags of the object type t, or strings for a nil t.
func listOf[T any](ctx context.Context, t attr.Type, items []T, diags *diag.Diagnostics) types.List {
	if t == nil {
		t = types.StringType
	}
	if items == nil {
		items = []T{}
	}
	v, d := types.ListValueFrom(ctx, t, items)
	diags.Append(d...)
	return v
}

// setOf is the set value of strings.
func setOf(ctx context.Context, items []string, diags *diag.Diagnostics) types.Set {
	v, d := types.SetValueFrom(ctx, types.StringType, nonNil(items))
	diags.Append(d...)
	return v
}

// asSet decodes a known set into its elements; false for a null or unknown one.
func asSet[T any](ctx context.Context, s types.Set, diags *diag.Diagnostics) ([]T, bool) {
	if !known(s) {
		return nil, false
	}
	out := []T{}
	d := s.ElementsAs(ctx, &out, false)
	diags.Append(d...)
	return out, !d.HasError()
}

// asObject decodes a known object into a struct with tfsdk tags; false for a null or unknown one.
func asObject[T any](ctx context.Context, o types.Object, diags *diag.Diagnostics) (T, bool) {
	var out T
	if !known(o) {
		return out, false
	}
	d := o.As(ctx, &out, basetypes.ObjectAsOptions{})
	diags.Append(d...)
	return out, !d.HasError()
}

// asList decodes a known list into its elements; false for a null or unknown one.
func asList[T any](ctx context.Context, l types.List, diags *diag.Diagnostics) ([]T, bool) {
	if !known(l) {
		return nil, false
	}
	out := []T{}
	d := l.ElementsAs(ctx, &out, false)
	diags.Append(d...)
	return out, !d.HasError()
}

func assignString(v types.String, dst *string) {
	if known(v) {
		*dst = v.ValueString()
	}
}

func assignBool(v types.Bool, dst *bool) {
	if known(v) {
		*dst = v.ValueBool()
	}
}

func assignInt(v types.Int64, dst *int) {
	if known(v) {
		*dst = int(v.ValueInt64())
	}
}

// pointerOf is the value of v as a pointer to S, nil when v is null or unknown.
func pointerOf[S ~string](v types.String) *S {
	if !known(v) {
		return nil
	}
	s := S(v.ValueString())
	return &s
}

// stringOf is the value of an optional string of a read, null when it is missing.
func stringOf[S ~string](s *S) types.String {
	if s == nil {
		return types.StringNull()
	}
	return types.StringValue(string(*s))
}

func int64Of(n *int) types.Int64 {
	if n == nil {
		return types.Int64Null()
	}
	return types.Int64Value(int64(*n))
}

func intOf(v types.Int64) *int {
	if !known(v) {
		return nil
	}
	n := int(v.ValueInt64())
	return &n
}

// nonNil is items, or an empty slice for nil: a required array of the API is never sent as null.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
