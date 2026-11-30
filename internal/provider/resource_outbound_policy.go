// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure   = (*outboundPolicyResource)(nil)
	_ resource.ResourceWithImportState = (*outboundPolicyResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*outboundPolicyResource)(nil)
)

// outboundPolicyResource is muster_outbound_policy: the Outbound address policy, which exists once.
type outboundPolicyResource struct {
	configuredClient
}

func newOutboundPolicyResource() resource.Resource {
	return &outboundPolicyResource{}
}

type outboundPolicyModel struct {
	ETag    types.String `tfsdk:"etag"`
	Policy  types.String `tfsdk:"policy"`
	Allowed types.List   `tfsdk:"allowed"`
	Denied  types.List   `tfsdk:"denied"`
}

var outboundPolicySchema = schema.Schema{
	MarkdownDescription: "The Outbound address policy: which network addresses Muster may call " +
		"(`getOutboundPolicy`, `updateOutboundPolicy`). It exists once: creating the resource adopts it and writes " +
		"the attributes of the configuration onto it, each attribute that the configuration leaves out keeping its " +
		"value in Muster; destroying the resource changes nothing and only clears its `managed_by` mark. Any import " +
		"id imports it. The rules that always apply — link-local, cloud metadata, unspecified and multicast " +
		"addresses — are Muster's and not an attribute.",
	Attributes: map[string]schema.Attribute{
		"etag": ETagAttribute(),
		"policy": OneOf(keptString("`standard` allows private addresses and blocks loopback unless an allowed "+
			"network includes it; `strict` allows only public addresses and the allowed networks."),
			gen.OutboundPolicyPolicyValues()),
		"allowed": keptStringList("The allowed networks in CIDR form or bare addresses, host names, and domains " +
			"written `*.example.org`."),
		"denied": keptStringList("The denied networks, host names and domains, written as in `allowed`; a denied " +
			"entry always wins."),
	},
}

func (r *outboundPolicyResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_outbound_policy"
}

func (r *outboundPolicyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = outboundPolicySchema
}

func (r *outboundPolicyResource) singleton(name types.String) Singleton[gen.OutboundPolicy, gen.OutboundPolicy] {
	etagOf := func(p *gen.OutboundPolicy) *string { return p.Etag }
	return Singleton[gen.OutboundPolicy, gen.OutboundPolicy]{
		Object: Object{Kind: "Outbound address policy", Name: name.ValueString(), Schema: &outboundPolicySchema},
		NameOf: func(p *gen.OutboundPolicy) string { return string(p.Policy) },
		Get: func(ctx context.Context) (*gen.OutboundPolicy, string, error) {
			resp, err := r.client.GetOutboundPolicyWithResponse(ctx)
			if err != nil {
				return nil, "", err
			}
			return answerOf(resp.HTTPResponse, resp.Body, resp.JSON200, etagOf)
		},
		Put: func(ctx context.Context, etag string, body gen.OutboundPolicy) (*gen.OutboundPolicy, string, error) {
			resp, err := r.client.UpdateOutboundPolicyWithResponse(ctx,
				&gen.UpdateOutboundPolicyParams{IfMatch: etag}, body)
			if err != nil {
				return nil, "", err
			}
			return answerOf(resp.HTTPResponse, resp.Body, resp.JSON200, etagOf)
		},
		Input: outboundPolicyInputOf,
	}
}

func (r *outboundPolicyResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse) {
	KeepPlanUnchanged(ctx, req, resp)
}

func (r *outboundPolicyResource) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var plan outboundPolicyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	r.write(ctx, plan, "", &resp.State, &resp.Diagnostics)
}

func (r *outboundPolicyResource) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var plan, state outboundPolicyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	r.write(ctx, plan, state.ETag.ValueString(), &resp.State, &resp.Diagnostics)
}

func (r *outboundPolicyResource) write(ctx context.Context, plan outboundPolicyModel, etag string,
	state *tfsdk.State, diags *diag.Diagnostics) {
	written, writtenETag, d := r.singleton(plan.Policy).Write(ctx, etag, func(body *gen.OutboundPolicy) diag.Diagnostics {
		return plan.applyTo(ctx, body)
	})
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	m, d := outboundPolicyStateOf(ctx, written, writtenETag)
	diags.Append(d...)
	diags.Append(state.Set(ctx, m)...)
}

func (r *outboundPolicyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior outboundPolicyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	read, etag, found, d := r.singleton(prior.Policy).Read(ctx, &resp.State)
	resp.Diagnostics.Append(d...)
	if !found || resp.Diagnostics.HasError() {
		return
	}
	m, d := outboundPolicyStateOf(ctx, read, etag)
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *outboundPolicyResource) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var state outboundPolicyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(r.singleton(state.Policy).Release(ctx, state.ETag.ValueString())...)
}

func (r *outboundPolicyResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportSingleton(ctx, req, resp)
}

// outboundPolicyInputOf is the request body that writes the policy back as read; always_blocked, which Muster
// ignores in a request, is left out.
func outboundPolicyInputOf(p *gen.OutboundPolicy) gen.OutboundPolicy {
	return gen.OutboundPolicy{Policy: p.Policy, Allowed: nonNil(slices.Clone(p.Allowed)),
		Denied: nonNil(slices.Clone(p.Denied))}
}

func (m outboundPolicyModel) applyTo(ctx context.Context, in *gen.OutboundPolicy) diag.Diagnostics {
	var diags diag.Diagnostics
	if v := pointerOf[gen.OutboundPolicyPolicy](m.Policy); v != nil {
		in.Policy = *v
	}
	if allowed, ok := asList[string](ctx, m.Allowed, &diags); ok {
		in.Allowed = allowed
	}
	if denied, ok := asList[string](ctx, m.Denied, &diags); ok {
		in.Denied = denied
	}
	return diags
}

func outboundPolicyStateOf(ctx context.Context, p *gen.OutboundPolicy, etag string) (outboundPolicyModel,
	diag.Diagnostics) {
	var diags diag.Diagnostics
	m := outboundPolicyModel{ETag: types.StringValue(etag), Policy: types.StringValue(string(p.Policy)),
		Allowed: listOf(ctx, nil, p.Allowed, &diags), Denied: listOf(ctx, nil, p.Denied, &diags)}
	return m, diags
}
