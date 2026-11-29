// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure   = (*lookupTableResource)(nil)
	_ resource.ResourceWithImportState = (*lookupTableResource)(nil)
)

// lookupTableResource is muster_lookup_table: a Lookup table, whose cells the URL templates of Link rules read.
type lookupTableResource struct {
	configuredClient
}

func newLookupTableResource() resource.Resource {
	return &lookupTableResource{}
}

type lookupTableModel struct {
	ID          types.String `tfsdk:"id"`
	ETag        types.String `tfsdk:"etag"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Columns     types.List   `tfsdk:"columns"`
	Entries     types.Set    `tfsdk:"entries"`
}

type lookupEntryModel struct {
	Key    types.String `tfsdk:"key"`
	Values types.Map    `tfsdk:"values"`
}

var lookupEntryType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
	"key": types.StringType, "values": types.MapType{ElemType: types.StringType},
}}

var lookupTableSchema = schema.Schema{
	MarkdownDescription: "A Lookup table (the Lookup table operations): rows of a key with a value per column, " +
		"which a template reads with `lookup \"<table>\" <key> \"<column>\"`, such as the URL template of a Link " +
		"rule. An optional attribute that the configuration leaves out takes the default it states, so that a " +
		"change made elsewhere is undone by the next apply. Muster refuses a new name and the delete of a table " +
		"that a Link rule reads by its name. Imported by its `public_id`.",
	Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Lookup table's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag": ETagAttribute(),
		"name": schema.StringAttribute{Required: true, MarkdownDescription: "The table's name, unique in the " +
			"Organization, by which templates read it."},
		"description": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""),
			MarkdownDescription: "The description. Defaults to empty."},
		"columns": schema.ListAttribute{Required: true, ElementType: types.StringType,
			MarkdownDescription: "The names of the columns, in order, each once."},
		"entries": schema.SetNestedAttribute{
			Optional: true, Computed: true,
			MarkdownDescription: "The rows, each with a key of its own and a value for every column. A set: Muster " +
				"keeps the rows in the order of their keys. Defaults to none.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"key": schema.StringAttribute{Required: true, MarkdownDescription: "The row's key, such as an " +
					"environment."},
				"values": schema.MapAttribute{Required: true, ElementType: types.StringType,
					MarkdownDescription: "The row's value of each column, by the column's name."},
			}},
			Default: setdefault.StaticValue(types.SetValueMust(lookupEntryType, []attr.Value{})),
		},
	},
}

func (r *lookupTableResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_lookup_table"
}

func (r *lookupTableResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = lookupTableSchema
}

func lookupTableObject(name types.String) Object {
	return Object{Kind: "Lookup table", Name: name.ValueString(), Schema: &lookupTableSchema}
}

func lookupTableETag(t *gen.LookupTable) *string {
	return t.Etag
}

func (r *lookupTableResource) get(ctx context.Context, id string) (*gen.LookupTable, string, error) {
	answer, err := r.client.GetLookupTableWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, lookupTableETag)
}

func (r *lookupTableResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan lookupTableModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateLookupTableWithResponse(ctx, body)
	var table *gen.LookupTable
	var etag string
	if err == nil {
		table, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, lookupTableETag)
	}
	if err != nil {
		resp.Diagnostics.Append(lookupTableObject(plan.Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	storeLookupTable(ctx, table, etag, &resp.State, &resp.Diagnostics)
}

func (r *lookupTableResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior lookupTableModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	table, etag, err := r.get(ctx, prior.ID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		name := prior.Name
		if !known(name) {
			name = prior.ID
		}
		resp.Diagnostics.Append(lookupTableObject(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	storeLookupTable(ctx, table, etag, &resp.State, &resp.Diagnostics)
}

func (r *lookupTableResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state lookupTableModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.UpdateLookupTableWithResponse(ctx, state.ID.ValueString(),
		&gen.UpdateLookupTableParams{IfMatch: state.ETag.ValueString()}, body)
	var table *gen.LookupTable
	var etag string
	if err == nil {
		table, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, lookupTableETag)
	}
	if err != nil {
		resp.Diagnostics.Append(lookupTableObject(state.Name).ErrorDiagnostics(ctx, "update", err)...)
		return
	}
	storeLookupTable(ctx, table, etag, &resp.State, &resp.Diagnostics)
}

func (r *lookupTableResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state lookupTableModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	etag := state.ETag.ValueString()
	answer, err := r.client.DeleteLookupTableWithResponse(ctx, state.ID.ValueString(),
		&gen.DeleteLookupTableParams{IfMatch: &etag})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(lookupTableObject(state.Name).ErrorDiagnostics(ctx, "delete", err)...)
	}
}

func (r *lookupTableResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}

// input is the request body of the planned Lookup table; an attribute that the plan does not know yet takes its
// default.
func (m lookupTableModel) input(ctx context.Context, diags *diag.Diagnostics) gen.LookupTableBase {
	description := ""
	assignString(m.Description, &description)
	columns, _ := asList[string](ctx, m.Columns, diags)
	in := gen.LookupTableBase{Name: m.Name.ValueString(), Description: &description, Columns: nonNil(columns),
		Entries: []gen.LookupEntry{}}
	entries, _ := asSet[lookupEntryModel](ctx, m.Entries, diags)
	for _, e := range entries {
		values := map[string]string{}
		if known(e.Values) {
			diags.Append(e.Values.ElementsAs(ctx, &values, false)...)
		}
		in.Entries = append(in.Entries, gen.LookupEntry{Key: e.Key.ValueString(), Values: values})
	}
	diags.Append(RequireManagedBy(&in)...)
	return in
}

func storeLookupTable(ctx context.Context, t *gen.LookupTable, etag string, state *tfsdk.State,
	diags *diag.Diagnostics) {
	description := ""
	if t.Description != nil {
		description = *t.Description
	}
	entries := make([]lookupEntryModel, 0, len(t.Entries))
	for _, e := range t.Entries {
		values, d := types.MapValueFrom(ctx, types.StringType, nonNilMap(e.Values))
		diags.Append(d...)
		entries = append(entries, lookupEntryModel{Key: types.StringValue(e.Key), Values: values})
	}
	rows, d := types.SetValueFrom(ctx, lookupEntryType, entries)
	diags.Append(d...)
	if etag == "" && t.Etag != nil {
		etag = *t.Etag
	}
	m := lookupTableModel{ID: types.StringValue(t.Id), ETag: types.StringValue(etag), Name: types.StringValue(t.Name),
		Description: types.StringValue(description), Columns: listOf(ctx, nil, t.Columns, diags), Entries: rows}
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
