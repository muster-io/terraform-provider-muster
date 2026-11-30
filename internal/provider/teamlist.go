// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// teamList is one list of a Team that a resource of its own holds, authoritatively, apart from muster_team
// (C-33.FR-16): its Destination entries (muster_team_destinations) or its Escalation chains
// (muster_team_escalation_chains). Each entry names an object and has a Severity condition. Muster reads a list in
// the order of the ids it names, so the resource holds it as a set.
type teamList struct {
	// TypeName is the resource's name after muster_, such as "team_destinations".
	TypeName string
	// Field is the list's field in the Team of the API, such as "destination_entries".
	Field string
	// IDAttribute is the attribute of an entry that names its object, such as "destination_id".
	IDAttribute string
	// Noun names the objects of the list, such as "Destination".
	Noun string
	// Description is the resource's own part of its documentation.
	Description string
	// Of is the list of a read Team.
	Of func(t *gen.Team) []teamListEntry
	// Put sets the list in the request body of the Team.
	Put func(in *gen.TeamInput, entries []teamListEntry)
}

// teamListEntry is an entry of a Team's list: the public_id of the object it names and its Severity condition.
type teamListEntry struct {
	ID        string
	Condition string
}

// conditionAny is the Severity condition of an entry that names none.
const conditionAny = string(gen.SeverityConditionAny)

type teamListModel struct {
	TeamID  types.String `tfsdk:"team_id"`
	Entries types.Set    `tfsdk:"entries"`
	ETag    types.String `tfsdk:"etag"`
}

// teamListResource is the resource of one teamList.
type teamListResource struct {
	configuredClient
	list   teamList
	schema schema.Schema
}

var (
	_ resource.ResourceWithConfigure   = (*teamListResource)(nil)
	_ resource.ResourceWithImportState = (*teamListResource)(nil)
)

func newTeamListResource(list teamList) *teamListResource {
	return &teamListResource{list: list, schema: list.schema()}
}

// entryType is the object type of an entry of the list.
func (l teamList) entryType() basetypes.ObjectType {
	return basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		l.IDAttribute: types.StringType, "severity_condition": types.StringType,
	}}
}

func (l teamList) schema() schema.Schema {
	return schema.Schema{
		MarkdownDescription: l.Description + " Authoritative for this list only: the rest of the Team is " +
			"`muster_team`'s, or Muster's. Since several resources write the Team, each write of this one reads the " +
			"Team right before it, under the provider's lock of the Team, stops when the list changed in Muster " +
			"since Terraform last read it, and sends the ETag of that read. Destroying it empties the " +
			"list and leaves the Team. Imported by the Team's `public_id`.",
		Attributes: map[string]schema.Attribute{
			"team_id": schema.StringAttribute{Required: true, MarkdownDescription: "The `public_id` of the Team. " +
				"A change replaces the resource.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"entries": schema.SetNestedAttribute{
				Required: true,
				MarkdownDescription: fmt.Sprintf("The %ss of the Team, each once with its Severity condition. A "+
					"set: Muster keeps them in the order of their ids. `[]` leaves the Team without any.", l.Noun),
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					l.IDAttribute: schema.StringAttribute{Required: true, MarkdownDescription: fmt.Sprintf("The "+
						"`public_id` of the %s.", l.Noun)},
					"severity_condition": OneOf(schema.StringAttribute{Optional: true, Computed: true,
						Default: stringdefault.StaticString(conditionAny),
						MarkdownDescription: "The Severity levels of the Alert Groups it applies to: `any`, only " +
							"`critical`, or `below_critical`. Defaults to `any`."}, gen.SeverityConditionValues()),
				}},
			},
			"etag": schema.StringAttribute{Computed: true, MarkdownDescription: "The Team's ETag from Muster's last " +
				"answer, for the plan only: every write sends the ETag of the read right before it."},
		},
	}
}

func (r *teamListResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.list.TypeName
}

func (r *teamListResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = r.schema
}

// object names the Team, by its id until a read names it.
func (r *teamListResource) object(teamID string) Object {
	return Object{Kind: "Team", Name: teamID, Schema: &r.schema, Renames: map[string]string{r.list.Field: "entries"}}
}

func (r *teamListResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan teamListModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	want := r.entriesOf(ctx, plan.Entries, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, plan.TeamID.ValueString(), nil, want, &resp.State, &resp.Diagnostics)
}

func (r *teamListResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior teamListModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	id := prior.TeamID.ValueString()
	team, etag, err := getTeam(ctx, r.client, id)
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		resp.Diagnostics.Append(r.object(id).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	r.store(ctx, team, etag, &resp.State, &resp.Diagnostics)
}

func (r *teamListResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state teamListModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	want := r.entriesOf(ctx, plan.Entries, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, state.TeamID.ValueString(), &state.Entries, want, &resp.State, &resp.Diagnostics)
}

// Delete empties the list and leaves the Team; a Team already gone has nothing to empty.
func (r *teamListResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state teamListModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	r.write(ctx, state.TeamID.ValueString(), &state.Entries, []teamListEntry{}, nil, &resp.Diagnostics)
}

func (r *teamListResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("team_id"), req, resp)
}

// write makes want the list of the Team teamID, as a shared write under the Team's lock: it reads the Team, stops
// when its list is no longer prior, the list of the state (nil on create, which takes the Team's list over), and
// writes the Team as read with only the list replaced, with the ETag of that read. state, nil on delete, gets the
// answer; on delete, a Team already gone is not an error.
func (r *teamListResource) write(ctx context.Context, teamID string, prior *types.Set, want []teamListEntry,
	state *tfsdk.State, diags *diag.Diagnostics) {
	deleting := state == nil
	gone := false
	var written *gen.Team
	var etag string
	w := SharedWrite[*gen.Team]{
		Key:    teamID,
		Object: r.object(teamID),
		Read: func(ctx context.Context) (*gen.Team, string, error) {
			team, etag, err := getTeam(ctx, r.client, teamID)
			if deleting && NotFound(err) {
				gone = true
				return nil, "", nil
			}
			return team, etag, err
		},
		NameOf: func(current *gen.Team) string {
			if current == nil {
				return ""
			}
			return current.Name
		},
		Write: func(ctx context.Context, current *gen.Team, readETag string) error {
			if gone {
				return nil
			}
			in := gen.TeamInput{Name: current.Name, Slug: current.Slug, OwnWorkingHours: current.OwnWorkingHours}
			r.list.Put(&in, want)
			if d := RequireManagedBy(&in); d.HasError() {
				return fmt.Errorf("%s: %s", d[0].Summary(), d[0].Detail())
			}
			var err error
			written, etag, err = putTeam(ctx, r.client, teamID, readETag, in)
			return err
		},
	}
	if prior != nil {
		w.Unchanged = func(current *gen.Team) bool {
			if gone {
				return true
			}
			var d diag.Diagnostics
			read := r.entriesState(r.list.Of(current), &d)
			return !d.HasError() && read.Equal(*prior)
		}
	}
	diags.Append(w.Run(ctx)...)
	if diags.HasError() || deleting {
		return
	}
	r.store(ctx, written, etag, state, diags)
}

// store sets the state of the resource from the Team as read and its ETag.
func (r *teamListResource) store(ctx context.Context, t *gen.Team, etag string, state *tfsdk.State,
	diags *diag.Diagnostics) {
	if etag == "" && t.Etag != nil {
		etag = *t.Etag
	}
	m := teamListModel{TeamID: types.StringValue(t.Id), Entries: r.entriesState(r.list.Of(t), diags),
		ETag: types.StringValue(etag)}
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}

// entriesOf are the planned entries, by id; an entry whose Severity condition the plan does not know is any.
func (r *teamListResource) entriesOf(ctx context.Context, s types.Set, diags *diag.Diagnostics) []teamListEntry {
	objects, _ := asSet[types.Object](ctx, s, diags)
	out := make([]teamListEntry, 0, len(objects))
	for _, o := range objects {
		attrs := o.Attributes()
		e := teamListEntry{Condition: conditionAny}
		if id, ok := attrs[r.list.IDAttribute].(types.String); ok {
			e.ID = id.ValueString()
		}
		if c, ok := attrs["severity_condition"].(types.String); ok && known(c) {
			e.Condition = c.ValueString()
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// entriesState is the set of the entries as read.
func (r *teamListResource) entriesState(entries []teamListEntry, diags *diag.Diagnostics) types.Set {
	t := r.list.entryType()
	values := make([]attr.Value, 0, len(entries))
	for _, e := range entries {
		condition := e.Condition
		if condition == "" {
			condition = conditionAny
		}
		o, d := types.ObjectValue(t.AttrTypes, map[string]attr.Value{r.list.IDAttribute: types.StringValue(e.ID),
			"severity_condition": types.StringValue(condition)})
		diags.Append(d...)
		values = append(values, o)
	}
	set, d := types.SetValue(t, values)
	diags.Append(d...)
	return set
}

// conditionOf is a Severity condition of the API, any when it names none.
func conditionOf(c *gen.SeverityCondition) string {
	if c == nil || *c == "" {
		return conditionAny
	}
	return string(*c)
}
