// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"errors"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure      = (*defaultRouteResource)(nil)
	_ resource.ResourceWithImportState    = (*defaultRouteResource)(nil)
	_ resource.ResourceWithValidateConfig = (*defaultRouteResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*defaultRouteResource)(nil)
)

// defaultRouteResource is muster_default_route: the Route whose is_default is true, which takes every Alert that no
// other Route takes. Muster never creates or deletes it, so it has the lifecycle of an object that exists once
// (singleton.go).
type defaultRouteResource struct {
	configuredClient
}

func newDefaultRouteResource() resource.Resource {
	return &defaultRouteResource{}
}

var defaultRouteSchema = schema.Schema{
	MarkdownDescription: "The Default route (`getRoute`, `updateRoute`): the Route whose `is_default` is true, last " +
		"in the evaluation order, which takes every Alert that no other Route takes and has no Matchers. It " +
		"exists once: creating the resource adopts it and writes the attributes of the configuration onto it, each " +
		"attribute that the configuration leaves out keeping its value in Muster; destroying the resource changes " +
		"none of its settings and only clears its `managed_by` mark. It has the attributes of `muster_route` but " +
		"`name`, `matchers` and `profile`. Its position, the Destinations and chains as read, the Storm, the counts " +
		"and the template error are not attributes. Any import id imports it. Import before changing the " +
		"Message profile assignment, even when returning to inheritance without local differences.",
	Attributes: routeAttributes(true),
}

func (r *defaultRouteResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_default_route"
}

func (r *defaultRouteResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = defaultRouteSchema
}

// singleton reads the Default route from the Route list, whose items carry their own ETags, and writes it by its
// public_id.
func (r *defaultRouteResource) singleton() Singleton[gen.Route, gen.RouteInput] {
	var id string
	return Singleton[gen.Route, gen.RouteInput]{
		Object: Object{Kind: "Default route", Schema: &defaultRouteSchema},
		NameOf: func(route *gen.Route) string { return route.Name },
		Get: func(ctx context.Context) (*gen.Route, string, error) {
			list, _, err := listRoutes(ctx, r.client)
			if err != nil {
				return nil, "", err
			}
			for _, route := range list.Items {
				if !route.IsDefault {
					continue
				}
				id = route.Id
				if route.Etag == nil {
					return getRoute(ctx, r.client, id)
				}
				return &route, *route.Etag, nil
			}
			return nil, "", errors.New("muster has no Default route in its Route list")
		},
		Put: func(ctx context.Context, etag string, body gen.RouteInput) (*gen.Route, string, error) {
			return putRoute(ctx, r.client, id, etag, body)
		},
		Input: routeInputOf,
		Kept:  "takes every Alert that no other Route takes and is never deleted",
	}
}

func (r *defaultRouteResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse) {
	validateMessageLabels(ctx, req, resp, false)
}

func (r *defaultRouteResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || r.client == nil {
		return
	}
	var prior, plan routeSettings
	resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
	if req.State.Raw.IsNull() {
		planManagement(ctx, req, resp)
		r.planAdoption(ctx, req.Config, resp)
		return
	}
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	planAssignment(ctx, r.client, r.singleton().Object, prior, plan, req, resp)
}

func (r *defaultRouteResource) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var plan routeSettings
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	var cfg routeSettings
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	var etag string
	if !cfg.MessageProfile.IsNull() || !cfg.OwningTeamID.IsNull() {
		etag = adoptionETag(plan.Review, &resp.Diagnostics)
	}
	if !resp.Diagnostics.HasError() {
		r.write(ctx, req.Config, plan, types.Object{}, etag, &resp.State, &resp.Diagnostics)
	}
}

func (r *defaultRouteResource) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var plan, state routeSettings
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	if route, tag, confirmed := confirmRoute(ctx, r.client, r.singleton().Object, state, plan, req, resp); confirmed {
		if !resp.Diagnostics.HasError() {
			m := routeSettingsOf(ctx, route, tag, plan, &resp.Diagnostics)
			storeRouteState(ctx, r.client, route, m, plan.MessageProfile, true, nil, &resp.State, &resp.Diagnostics)
		}
		return
	}
	if !resp.Diagnostics.HasError() {
		r.write(ctx, req.Config, plan, state.MessageProfile, state.ETag.ValueString(), &resp.State, &resp.Diagnostics)
	}
}

func (r *defaultRouteResource) write(ctx context.Context, cfg tfsdk.Config, plan routeSettings, prior types.Object, etag string, state *tfsdk.State,
	diags *diag.Diagnostics) {
	var retained retainedLabels
	written, writtenETag, d := r.singleton().Write(ctx, etag, func(body *gen.RouteInput) diag.Diagnostics {
		var diags diag.Diagnostics
		// A direct adoption planned against an old server can outlive
		// activation without the Route ETag changing.
		if !known(prior) && known(plan.OwningTeamID) && !plan.OwningTeamID.Equal(nullableStringOf(body.OwningTeamId)) &&
			profileActivation(ctx, r.client, true, &diags) {
			importBeforeChange(r.singleton().Object, "muster_default_route", &diags)
		}
		plan.applyTo(ctx, body, &diags)
		retained = writeAssignment(ctx, r.client, cfg, plan.ID.ValueString(), prior, body, &diags)
		return diags
	})
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	m := routeSettingsOf(ctx, written, writtenETag, plan, diags)
	storeRouteState(ctx, r.client, written, m, plan.MessageProfile, true, retained, state, diags)
}

func (r *defaultRouteResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior routeSettings
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	read, etag, found, d := r.singleton().Read(ctx, &resp.State)
	resp.Diagnostics.Append(d...)
	if !found || resp.Diagnostics.HasError() {
		return
	}
	m := routeSettingsOf(ctx, read, etag, prior, &resp.Diagnostics)
	storeRouteState(ctx, r.client, read, m, prior.MessageProfile, false, nil, &resp.State, &resp.Diagnostics)
}

// Delete changes nothing but the mark of the Default route, and warns that it stays in Muster.
func (r *defaultRouteResource) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var state routeSettings
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(r.singleton().Release(ctx, state.ETag.ValueString())...)
}

func (r *defaultRouteResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportSingleton(ctx, req, resp)
}
