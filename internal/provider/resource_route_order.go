// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure   = (*routeOrderResource)(nil)
	_ resource.ResourceWithImportState = (*routeOrderResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*routeOrderResource)(nil)
)

// routeOrderResource is muster_route_order: the evaluation order of every Route but the Default route. The ETag of
// the Route list covers the order, which every create and delete of a Route changes, so its writes are shared writes
// under the lock of the Route list, which muster_route takes on create and delete too (C-33.FR-8, FR-16).
type routeOrderResource struct {
	configuredClient
}

func newRouteOrderResource() resource.Resource {
	return &routeOrderResource{}
}

type routeOrderModel struct {
	RouteIDs types.List   `tfsdk:"route_ids"`
	ETag     types.String `tfsdk:"etag"`
}

var routeOrderSchema = schema.Schema{
	MarkdownDescription: "The evaluation order of the Routes (`listRoutes`, `reorderRoutes`): the first Route whose " +
		"Matchers all match an Alert takes it, and the Default route, which cannot move, is always last. It holds " +
		"every Route but the Default route: a Route that is not in the list, such as one made in the web UI, makes " +
		"the apply fail with an error that names it, and so does a Route of the list that Muster does not know. " +
		"Without this resource a new Route goes last before the Default route. Since every create and delete of a " +
		"Route changes the Route list, its writes and those of `muster_route` hold the provider's lock of the list; " +
		"each write of the order reads the list right before it, stops when the Routes of the state stand in " +
		"Muster in another order since Terraform last read it, and sends the ETag of that read. Destroying it " +
		"forgets the order and changes nothing in Muster. Any import id imports it.",
	Attributes: map[string]schema.Attribute{
		"route_ids": schema.ListAttribute{Required: true, ElementType: types.StringType,
			MarkdownDescription: "The `public_id`s of every Route but the Default route, in evaluation order, each " +
				"once. The Default route in the list is refused when its id is known at plan, else at apply."},
		"etag": schema.StringAttribute{Computed: true, MarkdownDescription: "The Route list's ETag from Muster's " +
			"last answer, for the plan only: every write sends the ETag of the read right before it."},
	},
}

// routeOrderObject names the Route list in diagnostics.
var routeOrderObject = Object{Kind: "Route order", Name: "Routes", Schema: &routeOrderSchema}

// errRouteOrderRefused stops a write of the order whose diagnostics the resource gives itself.
var errRouteOrderRefused = errors.New("the route order was refused")

// routeSetMismatch is the code of Muster's 422 for an order whose Routes differ from the Routes in Muster.
const routeSetMismatch = "route_set_mismatch"

func (r *routeOrderResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_route_order"
}

func (r *routeOrderResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = routeOrderSchema
}

// ModifyPlan refuses the Default route in route_ids when its id is known at plan: a Route that the configuration
// creates has no id yet, and the write checks the list again.
func (r *routeOrderResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || r.client == nil {
		return
	}
	var ids types.List
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("route_ids"), &ids)...)
	if resp.Diagnostics.HasError() || ids.IsNull() || ids.IsUnknown() {
		return
	}
	known := false
	for _, v := range ids.Elements() {
		known = known || !v.IsUnknown()
	}
	if !known {
		return
	}
	list, _, err := listRoutes(ctx, r.client)
	if err != nil {
		resp.Diagnostics.Append(routeOrderObject.ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	for i, v := range ids.Elements() {
		id, ok := v.(types.String)
		if !ok || id.IsUnknown() {
			continue
		}
		resp.Diagnostics.Append(defaultRouteRefusal(list, id.ValueString(), i)...)
	}
}

// defaultRouteRefusal is the error at route_ids[i] when id names the Default route of list.
func defaultRouteRefusal(list *gen.RouteList, id string, i int) diag.Diagnostics {
	for _, route := range list.Items {
		if route.IsDefault && strings.EqualFold(route.Id, id) {
			return diag.Diagnostics{diag.NewAttributeErrorDiagnostic(path.Root("route_ids").AtListIndex(i),
				"The Default route is not in the Route order",
				fmt.Sprintf("%s is the Default route %q, which is always last and cannot be moved: remove it from "+
					"route_ids, which lists every Route but the Default route.", route.Id, route.Name))}
		}
	}
	return nil
}

func (r *routeOrderResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan routeOrderModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	r.write(ctx, plan, nil, &resp.State, &resp.Diagnostics)
}

func (r *routeOrderResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state routeOrderModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	prior, _ := asList[string](ctx, state.RouteIDs, &resp.Diagnostics)
	if prior == nil {
		prior = []string{}
	}
	r.write(ctx, plan, prior, &resp.State, &resp.Diagnostics)
}

// write applies the planned order as a shared write under the lock of the Route list: it reads the list, stops when
// the Routes of prior, the order of the state (nil on create), stand in it in another order, refuses the Default
// route, and sends the order with the ETag of that read. Muster's route_set_mismatch becomes an error that names the
// Routes missing from the list and those unknown to Muster.
func (r *routeOrderResource) write(ctx context.Context, plan routeOrderModel, prior []string, state *tfsdk.State,
	diags *diag.Diagnostics) {
	want, _ := asList[string](ctx, plan.RouteIDs, diags)
	if diags.HasError() {
		return
	}
	var refused diag.Diagnostics
	var written *gen.RouteList
	var etag string
	w := SharedWrite[*gen.RouteList]{
		Key:    RouteListLockKey,
		Object: routeOrderObject,
		Read: func(ctx context.Context) (*gen.RouteList, string, error) {
			return listRoutes(ctx, r.client)
		},
		Write: func(ctx context.Context, current *gen.RouteList, readETag string) error {
			for i, id := range want {
				refused.Append(defaultRouteRefusal(current, id, i)...)
			}
			if refused.HasError() {
				return errRouteOrderRefused
			}
			answer, err := r.client.ReorderRoutesWithResponse(ctx, &gen.ReorderRoutesParams{IfMatch: readETag},
				gen.RouteOrder{RouteIds: nonNil(want)})
			if err == nil {
				err = client.CheckResponse(answer.HTTPResponse, answer.Body)
			}
			if err != nil {
				if d := setMismatch(current, want, err); d != nil {
					refused = d
					return errRouteOrderRefused
				}
				return err
			}
			if answer.JSON200 == nil {
				return fmt.Errorf("no Routes in the answer %d of Muster", answer.StatusCode())
			}
			written, etag = answer.JSON200, client.ETag(answer.HTTPResponse)
			return nil
		},
	}
	if prior != nil {
		w.Unchanged = func(current *gen.RouteList) bool {
			return sameRelativeOrder(prior, orderOf(current))
		}
	}
	d := w.Run(ctx)
	if refused.HasError() {
		diags.Append(refused...)
		return
	}
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	storeRouteOrder(ctx, written, etag, state, diags)
}

// orderOf is the public_ids of the Routes of list but the Default route, in evaluation order.
func orderOf(list *gen.RouteList) []string {
	out := []string{}
	for _, route := range list.Items {
		if !route.IsDefault {
			out = append(out, route.Id)
		}
	}
	return out
}

// sameRelativeOrder reports whether the Routes of prior that current still has stand in current in the order of
// prior: a Route created or deleted since changes nothing, a move does.
func sameRelativeOrder(prior, current []string) bool {
	var kept, inPrior []string
	for _, id := range prior {
		if slices.Contains(current, id) {
			kept = append(kept, id)
		}
	}
	for _, id := range current {
		if slices.Contains(prior, id) {
			inPrior = append(inPrior, id)
		}
	}
	return slices.Equal(kept, inPrior)
}

// setMismatch is the error of Muster's route_set_mismatch, naming the Routes of current that want lacks and the ids of
// want that current lacks; nil for another error, or when the read shows no difference.
func setMismatch(current *gen.RouteList, want []string, err error) diag.Diagnostics {
	var apiErr *client.Error
	if !errors.As(err, &apiErr) || !slices.ContainsFunc(apiErr.Problem.Errors, func(e client.FieldError) bool {
		return e.Code == routeSetMismatch
	}) {
		return nil
	}
	var missing, unknown []string
	for _, route := range current.Items {
		if !route.IsDefault && !slices.ContainsFunc(want, func(id string) bool { return strings.EqualFold(id, route.Id) }) {
			missing = append(missing, fmt.Sprintf("%q (%s)", route.Name, route.Id))
		}
	}
	for _, id := range want {
		if !slices.ContainsFunc(current.Items, func(route gen.Route) bool { return strings.EqualFold(id, route.Id) }) {
			unknown = append(unknown, id)
		}
	}
	if len(missing) == 0 && len(unknown) == 0 {
		return nil
	}
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "Routes in Muster missing from route_ids: "+strings.Join(missing, ", ")+".")
	}
	if len(unknown) > 0 {
		parts = append(parts, "Routes in route_ids unknown to Muster: "+strings.Join(unknown, ", ")+".")
	}
	return diag.Diagnostics{diag.NewAttributeErrorDiagnostic(path.Root("route_ids"),
		`Cannot update Route order "Routes"`,
		"route_ids must list every Route but the Default route, each once (route_set_mismatch). "+
			strings.Join(parts, " ")+" Add a Route made outside this configuration to route_ids, or delete it.")}
}

func (r *routeOrderResource) Read(ctx context.Context, _ resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	list, etag, err := listRoutes(ctx, r.client)
	if err != nil {
		resp.Diagnostics.Append(routeOrderObject.ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	storeRouteOrder(ctx, list, etag, &resp.State, &resp.Diagnostics)
}

// Delete forgets the order; the Routes keep their positions in Muster.
func (r *routeOrderResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {
}

func (r *routeOrderResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportSingleton(ctx, req, resp)
}

func storeRouteOrder(ctx context.Context, list *gen.RouteList, etag string, state *tfsdk.State,
	diags *diag.Diagnostics) {
	m := routeOrderModel{RouteIDs: listOf(ctx, nil, orderOf(list), diags), ETag: types.StringValue(etag)}
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}
