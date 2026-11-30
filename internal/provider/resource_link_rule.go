// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure   = (*linkRuleResource)(nil)
	_ resource.ResourceWithImportState = (*linkRuleResource)(nil)
)

// linkRuleResource is muster_link_rule: a Link rule, the built-in "Explore" included, which is imported, never
// created, and only released by a destroy.
type linkRuleResource struct {
	configuredClient
}

func newLinkRuleResource() resource.Resource {
	return &linkRuleResource{}
}

type linkRuleModel struct {
	ID          types.String `tfsdk:"id"`
	ETag        types.String `tfsdk:"etag"`
	Name        types.String `tfsdk:"name"`
	Matchers    types.List   `tfsdk:"matchers"`
	Scope       types.Object `tfsdk:"scope"`
	URLTemplate types.String `tfsdk:"url_template"`
}

type matcherModel struct {
	Label types.String `tfsdk:"label"`
	Op    types.String `tfsdk:"op"`
	Value types.String `tfsdk:"value"`
}

type linkRuleScopeModel struct {
	Type  types.String `tfsdk:"type"`
	Label types.String `tfsdk:"label"`
}

var (
	matcherType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"label": types.StringType, "op": types.StringType, "value": types.StringType,
	}}
	linkRuleScopeType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"type": types.StringType, "label": types.StringType,
	}}
)

var linkRuleSchema = schema.Schema{
	MarkdownDescription: "A Link rule (the Link rule operations): the links that the Root messages of the Alert " +
		"Groups it matches show, made by its URL template, which may read Lookup tables. An optional attribute " +
		"that the configuration leaves out takes the default it states, so that a change made elsewhere is undone " +
		"by the next apply. Imported by its `public_id`. The built-in rule \"Explore\" exists in every " +
		"Organization: it is imported, never created, keeps its name and scope, and destroying its resource " +
		"leaves it in Muster and only clears its `managed_by` mark.",
	Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Link rule's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag": ETagAttribute(),
		"name": schema.StringAttribute{Required: true, MarkdownDescription: "The rule's name, the text of its " +
			"links."},
		"matchers": schema.ListNestedAttribute{
			Optional: true, Computed: true,
			MarkdownDescription: "The Matchers on the labels of an Alert Group, all of which match for the rule " +
				"to apply, as a Route's. Defaults to none, which matches every Alert Group.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"label": schema.StringAttribute{Required: true, MarkdownDescription: "The label's name."},
				"op": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`=`, `!=`, `=~` or `!~`."},
					gen.MatcherOpValues()),
				"value": schema.StringAttribute{Required: true, MarkdownDescription: "A value, or an RE2 " +
					"expression for `=~` and `!~`."},
			}},
			Default: listdefault.StaticValue(types.ListValueMust(matcherType, []attr.Value{})),
		},
		"scope": schema.SingleNestedAttribute{
			Required:            true,
			MarkdownDescription: "How many links the rule makes.",
			Attributes: map[string]schema.Attribute{
				"type": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`alert_group`, one link " +
					"for the Alert Group, or `label_value`, one link per value of `label` among its Alerts."},
					gen.LinkRuleScopeTypeValues()),
				"label": schema.StringAttribute{Optional: true, MarkdownDescription: "With `label_value`, the " +
					"label whose every value makes a link, as `.Value` of the URL template."},
			},
		},
		"url_template": schema.StringAttribute{Required: true, MarkdownDescription: "The link's URL, a Go " +
			"template that may read a Lookup table with `lookup \"<table>\" <key> \"<column>\"`; it runs on a dry " +
			"run when the rule is saved, and one that fails it is refused with its line and column."},
	},
}

func (r *linkRuleResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_link_rule"
}

func (r *linkRuleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = linkRuleSchema
}

func linkRuleObject(name types.String) Object {
	return Object{Kind: "Link rule", Name: name.ValueString(), Schema: &linkRuleSchema}
}

func linkRuleETag(l *gen.LinkRule) *string {
	return l.Etag
}

func (r *linkRuleResource) get(ctx context.Context, id string) (*gen.LinkRule, string, error) {
	answer, err := r.client.GetLinkRuleWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, linkRuleETag)
}

func (r *linkRuleResource) put(ctx context.Context, id, etag string, body gen.LinkRuleBase) (*gen.LinkRule, string,
	error) {
	answer, err := r.client.UpdateLinkRuleWithResponse(ctx, id, &gen.UpdateLinkRuleParams{IfMatch: etag}, body)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, linkRuleETag)
}

// builtin is the lifecycle of the built-in rule id, which is never deleted.
func (r *linkRuleResource) builtin(id string, name types.String) Singleton[gen.LinkRule, gen.LinkRuleBase] {
	return Singleton[gen.LinkRule, gen.LinkRuleBase]{
		Object: linkRuleObject(name),
		Get:    func(ctx context.Context) (*gen.LinkRule, string, error) { return r.get(ctx, id) },
		Put: func(ctx context.Context, etag string, body gen.LinkRuleBase) (*gen.LinkRule, string, error) {
			return r.put(ctx, id, etag, body)
		},
		Input: func(l *gen.LinkRule) gen.LinkRuleBase {
			return gen.LinkRuleBase{Name: l.Name, Matchers: nonNil(l.Matchers), Scope: l.Scope, UrlTemplate: l.UrlTemplate}
		},
		Kept: "is built in and cannot be deleted",
	}
}

func (r *linkRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan linkRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateLinkRuleWithResponse(ctx, body)
	var rule *gen.LinkRule
	var etag string
	if err == nil {
		rule, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, linkRuleETag)
	}
	if err != nil {
		resp.Diagnostics.Append(linkRuleObject(plan.Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	storeLinkRule(ctx, rule, etag, &resp.State, &resp.Diagnostics)
}

func (r *linkRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior linkRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	rule, etag, err := r.get(ctx, prior.ID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		name := prior.Name
		if !known(name) {
			name = prior.ID
		}
		resp.Diagnostics.Append(linkRuleObject(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	storeLinkRule(ctx, rule, etag, &resp.State, &resp.Diagnostics)
}

func (r *linkRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state linkRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	rule, etag, err := r.put(ctx, state.ID.ValueString(), state.ETag.ValueString(), body)
	if err != nil {
		resp.Diagnostics.Append(linkRuleObject(state.Name).ErrorDiagnostics(ctx, "update", err)...)
		return
	}
	storeLinkRule(ctx, rule, etag, &resp.State, &resp.Diagnostics)
}

// Delete deletes a rule; the built-in one, which cannot be deleted, keeps its settings and loses its mark.
func (r *linkRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state linkRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	id, etag := state.ID.ValueString(), state.ETag.ValueString()
	rule, _, err := r.get(ctx, id)
	switch {
	case NotFound(err):
		return
	case err != nil:
		resp.Diagnostics.Append(linkRuleObject(state.Name).ErrorDiagnostics(ctx, "read", err)...)
		return
	case rule.Builtin:
		resp.Diagnostics.Append(r.builtin(id, state.Name).Release(ctx, etag)...)
		return
	}
	answer, err := r.client.DeleteLinkRuleWithResponse(ctx, id, &gen.DeleteLinkRuleParams{IfMatch: &etag})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(linkRuleObject(state.Name).ErrorDiagnostics(ctx, "delete", err)...)
	}
}

func (r *linkRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}

// input is the request body of the planned Link rule.
func (m linkRuleModel) input(ctx context.Context, diags *diag.Diagnostics) gen.LinkRuleBase {
	in := gen.LinkRuleBase{Name: m.Name.ValueString(), Matchers: []gen.Matcher{}, UrlTemplate: m.URLTemplate.ValueString()}
	matchers, _ := asList[matcherModel](ctx, m.Matchers, diags)
	for _, mt := range matchers {
		in.Matchers = append(in.Matchers, gen.Matcher{Label: mt.Label.ValueString(), Op: gen.MatcherOp(mt.Op.ValueString()),
			Value: mt.Value.ValueString()})
	}
	if s, ok := asObject[linkRuleScopeModel](ctx, m.Scope, diags); ok {
		in.Scope.Type = gen.LinkRuleScopeType(s.Type.ValueString())
		if known(s.Label) {
			in.Scope.Label.Set(s.Label.ValueString())
		} else {
			in.Scope.Label.SetNull()
		}
	}
	diags.Append(RequireManagedBy(&in)...)
	return in
}

func storeLinkRule(ctx context.Context, l *gen.LinkRule, etag string, state *tfsdk.State, diags *diag.Diagnostics) {
	matchers := make([]matcherModel, 0, len(l.Matchers))
	for _, mt := range l.Matchers {
		matchers = append(matchers, matcherModel{Label: types.StringValue(mt.Label), Op: types.StringValue(string(mt.Op)),
			Value: types.StringValue(mt.Value)})
	}
	if etag == "" && l.Etag != nil {
		etag = *l.Etag
	}
	m := linkRuleModel{ID: types.StringValue(l.Id), ETag: types.StringValue(etag), Name: types.StringValue(l.Name),
		Matchers: listOf(ctx, matcherType, matchers, diags),
		Scope: objectOf(ctx, linkRuleScopeType, linkRuleScopeModel{Type: types.StringValue(string(l.Scope.Type)),
			Label: nullableStringOf(l.Scope.Label)}, diags),
		URLTemplate: types.StringValue(l.UrlTemplate)}
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}
