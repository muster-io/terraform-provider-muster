// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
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
	_ resource.ResourceWithConfigure      = (*teamResource)(nil)
	_ resource.ResourceWithImportState    = (*teamResource)(nil)
	_ resource.ResourceWithValidateConfig = (*teamResource)(nil)
)

// teamResource is muster_team: a Team with its Team matchers, identity provider entries, Team mentions and Working
// hours. Its Destination entries and Escalation chains are resources of their own that write the same object, so its
// update and delete are shared writes under the Team's lock (C-33.FR-8, FR-16); its people are muster_team_member.
type teamResource struct {
	configuredClient
}

func newTeamResource() resource.Resource {
	return &teamResource{}
}

type teamModel struct {
	ID              types.String `tfsdk:"id"`
	ETag            types.String `tfsdk:"etag"`
	Name            types.String `tfsdk:"name"`
	Slug            types.String `tfsdk:"slug"`
	Description     types.String `tfsdk:"description"`
	OwnWorkingHours types.Bool   `tfsdk:"own_working_hours"`
	WorkingHours    types.Object `tfsdk:"working_hours"`
	Matchers        types.List   `tfsdk:"matchers"`
	IdpEntries      types.List   `tfsdk:"idp_entries"`
	TeamMentions    types.Set    `tfsdk:"team_mentions"`
}

type workingHoursModel struct {
	Days     types.Set    `tfsdk:"days"`
	Start    types.String `tfsdk:"start"`
	End      types.String `tfsdk:"end"`
	TimeZone types.String `tfsdk:"time_zone"`
}

type idpEntryModel struct {
	Claim types.String `tfsdk:"claim"`
	Group types.String `tfsdk:"group"`
}

type teamMentionModel struct {
	ConnectionID types.String `tfsdk:"connection_id"`
	Group        types.String `tfsdk:"group"`
	GroupID      types.String `tfsdk:"group_id"`
}

var (
	workingHoursType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"days": types.SetType{ElemType: types.StringType}, "start": types.StringType, "end": types.StringType,
		"time_zone": types.StringType,
	}}
	idpEntryType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"claim": types.StringType, "group": types.StringType,
	}}
	teamMentionType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"connection_id": types.StringType, "group": types.StringType, "group_id": types.StringType,
	}}
)

var teamSchema = schema.Schema{
	MarkdownDescription: "A Team (the Team operations) with its Team matchers, its identity provider entries, its " +
		"Team mentions and its Working hours. An optional attribute that the configuration leaves out takes the " +
		"default it states, so that a change made elsewhere is undone by the next apply. Membership is not " +
		"authoritative: the people of the identity provider and those added by hand in the web UI stay, and " +
		"`muster_team_member` adds one person by hand. The Team's Destinations and Escalation chains are the " +
		"resources `muster_team_destinations` and `muster_team_escalation_chains`, which this resource leaves " +
		"alone; since they write the same object, each write of the three reads the Team right before it, under " +
		"the provider's lock of the Team, and stops when the part it manages changed in Muster since Terraform " +
		"last read it. The number of people, the Connections that may mention the Team and the Destinations and " +
		"chains as read are not attributes. Muster refuses to delete a Team that has Schedules or owns Escalation " +
		"chains. Imported by its `public_id`.",
	Attributes: map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Team's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag": ETagAttribute(),
		"name": schema.StringAttribute{Required: true, MarkdownDescription: "The Team's name, unique, ignoring " +
			"case, among the Teams that are not deleted."},
		"slug": schema.StringAttribute{Required: true, MarkdownDescription: "The value of the Team label that " +
			"names the Team, such as `payments`, unique among the Teams that are not deleted."},
		"description": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""),
			MarkdownDescription: "The description. Defaults to empty."},
		"own_working_hours": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
			MarkdownDescription: "Whether the Team has Working hours of its own, `working_hours`. Defaults to " +
				"`false`: the Team follows the Organization's Working hours."},
		"working_hours": schema.SingleNestedAttribute{
			Optional: true,
			MarkdownDescription: "The Team's own Working hours, set exactly when `own_working_hours` is `true`: " +
				"days of the week, a start and an end on the 24-hour clock, which never span midnight, and an IANA " +
				"time zone.",
			Attributes: map[string]schema.Attribute{
				"days": OneOf(schema.SetAttribute{Required: true, ElementType: types.StringType,
					MarkdownDescription: "The days, from `monday` to `sunday`."}, gen.WeekdayValues()),
				"start": schema.StringAttribute{Required: true, MarkdownDescription: "The start, such as `09:00`."},
				"end": schema.StringAttribute{Required: true, MarkdownDescription: "The end, later than the start, " +
					"such as `18:00`."},
				"time_zone": schema.StringAttribute{Required: true, MarkdownDescription: "The IANA time zone, such " +
					"as `Europe/Berlin`."},
			},
		},
		"matchers": schema.ListNestedAttribute{
			Optional: true, Computed: true,
			MarkdownDescription: "The Team matchers, in the syntax of a Route's Matchers on any label: an Alert " +
				"that any one of them picks belongs to the Team, beside the Alerts whose Team label is the slug. " +
				"Defaults to none.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"label": schema.StringAttribute{Required: true, MarkdownDescription: "The label's name."},
				"op": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`=`, `!=`, `=~` or `!~`."},
					gen.MatcherOpValues()),
				"value": schema.StringAttribute{Required: true, MarkdownDescription: "A value, or an RE2 " +
					"expression for `=~` and `!~`."},
			}},
			Default: listdefault.StaticValue(types.ListValueMust(matcherType, []attr.Value{})),
		},
		"idp_entries": schema.ListNestedAttribute{
			Optional: true, Computed: true,
			MarkdownDescription: "The groups of the identity provider whose people are in the Team, matched at " +
				"each OIDC sign-in and background re-check as the entries of the Role mapping are. A change applies " +
				"to each person at their next sign-in or re-check. Defaults to none.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"claim": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""),
					MarkdownDescription: "The claim the entry reads, by its exact name. Defaults to empty: the " +
						"groups claim of the OIDC settings."},
				"group": schema.StringAttribute{Required: true, MarkdownDescription: "A value of the claim, matched " +
					"exactly, or a subtree `a/b/*`, which matches `a/b` and every group below it."},
			}},
			Default: listdefault.StaticValue(types.ListValueMust(idpEntryType, []attr.Value{})),
		},
		"team_mentions": schema.SetNestedAttribute{
			Optional: true, Computed: true,
			MarkdownDescription: "The Team mentions, at most one per Connection: the group that mentions the Team " +
				"through that Connection. A set: Muster keeps them in the order of their Connections' names. " +
				"Defaults to none.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"connection_id": schema.StringAttribute{Required: true, MarkdownDescription: "The `public_id` of " +
					"the Connection."},
				"group": schema.StringAttribute{Required: true, MarkdownDescription: "The group without `@`: the " +
					"name of a Mattermost group, the handle of a Slack user group or a group name of the bridge."},
				"group_id": schema.StringAttribute{Optional: true, MarkdownDescription: "With a Slack Connection, " +
					"the Slack user group's id (`S…`), which Slack needs and the other messengers refuse."},
			}},
			Default: setdefault.StaticValue(types.SetValueMust(teamMentionType, []attr.Value{})),
		},
	},
}

func (r *teamResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_team"
}

func (r *teamResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = teamSchema
}

// ValidateConfig checks that working_hours is set exactly with own_working_hours: Muster reads them only with it, and
// a Team of its own Working hours needs them.
func (r *teamResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse) {
	var own types.Bool
	var hours types.Object
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("own_working_hours"), &own)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("working_hours"), &hours)...)
	if resp.Diagnostics.HasError() || own.IsUnknown() || hours.IsUnknown() {
		return
	}
	switch ownHours := own.ValueBool(); {
	case ownHours && hours.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("working_hours"), "Missing working_hours",
			"A Team with own_working_hours = true needs its working_hours.")
	case !ownHours && !hours.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("working_hours"), "working_hours without own_working_hours",
			"Muster reads a Team's working_hours only with own_working_hours = true; without it the Team follows "+
				"the Organization's Working hours.")
	}
}

func teamObject(name types.String) Object {
	return Object{Kind: "Team", Name: name.ValueString(), Schema: &teamSchema}
}

func teamETag(t *gen.Team) *string {
	return t.Etag
}

// getTeam reads the Team id and its ETag.
func getTeam(ctx context.Context, c *client.Client, id string) (*gen.Team, string, error) {
	answer, err := c.GetTeamWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, teamETag)
}

// putTeam writes the Team id with If-Match: etag.
func putTeam(ctx context.Context, c *client.Client, id, etag string, body gen.TeamInput) (*gen.Team, string, error) {
	answer, err := c.UpdateTeamWithResponse(ctx, id, &gen.UpdateTeamParams{IfMatch: etag}, body)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, teamETag)
}

func (r *teamResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan teamModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateTeamWithResponse(ctx, body)
	var team *gen.Team
	var etag string
	if err == nil {
		team, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, teamETag)
	}
	if err != nil {
		resp.Diagnostics.Append(teamObject(plan.Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	storeTeam(ctx, team, etag, &resp.State, &resp.Diagnostics)
}

func (r *teamResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior teamModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	team, etag, err := getTeam(ctx, r.client, prior.ID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		name := prior.Name
		if !known(name) {
			name = prior.ID
		}
		resp.Diagnostics.Append(teamObject(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	storeTeam(ctx, team, etag, &resp.State, &resp.Diagnostics)
}

// Update writes the planned Team over a fresh read under the Team's lock, with the ETag of that read: its lists may
// have changed it since the state's ETag. The part this resource manages must still be as in the state.
func (r *teamResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state teamModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := plan.input(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	var written *gen.Team
	var etag string
	resp.Diagnostics.Append(SharedWrite[*gen.Team]{
		Key:    id,
		Object: teamObject(state.Name),
		Read: func(ctx context.Context) (*gen.Team, string, error) {
			return getTeam(ctx, r.client, id)
		},
		Unchanged: func(current *gen.Team) bool {
			return sameTeam(ctx, current, state)
		},
		Write: func(ctx context.Context, _ *gen.Team, readETag string) error {
			var err error
			written, etag, err = putTeam(ctx, r.client, id, readETag, body)
			return err
		},
	}.Run(ctx)...)
	if resp.Diagnostics.HasError() {
		return
	}
	storeTeam(ctx, written, etag, &resp.State, &resp.Diagnostics)
}

// Delete deletes the Team under its lock after a fresh read, with the ETag of that read; a Team already gone is not
// an error. Muster refuses a Team that has Schedules or owns Escalation chains, and the provider reports it as Muster
// gives it (C-33.FR-17).
func (r *teamResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state teamModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	id := state.ID.ValueString()
	gone := false
	resp.Diagnostics.Append(SharedWrite[*gen.Team]{
		Key:    id,
		Object: teamObject(state.Name),
		Verb:   "delete",
		Read: func(ctx context.Context) (*gen.Team, string, error) {
			team, etag, err := getTeam(ctx, r.client, id)
			if NotFound(err) {
				gone = true
				return nil, "", nil
			}
			return team, etag, err
		},
		Unchanged: func(current *gen.Team) bool {
			return gone || sameTeam(ctx, current, state)
		},
		Write: func(ctx context.Context, _ *gen.Team, readETag string) error {
			if gone {
				return nil
			}
			answer, err := r.client.DeleteTeamWithResponse(ctx, id, &gen.DeleteTeamParams{IfMatch: &readETag})
			if err == nil {
				err = client.CheckResponse(answer.HTTPResponse, answer.Body)
			}
			if NotFound(err) {
				return nil
			}
			return err
		},
	}.Run(ctx)...)
}

func (r *teamResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}

// input is the request body of the planned Team, never with its Destination entries or Escalation chains, which an
// update that leaves them out keeps; an attribute that the plan does not know yet takes its default.
func (m teamModel) input(ctx context.Context, diags *diag.Diagnostics) gen.TeamInput {
	description := ""
	assignString(m.Description, &description)
	own := false
	assignBool(m.OwnWorkingHours, &own)
	in := gen.TeamInput{Name: m.Name.ValueString(), Slug: m.Slug.ValueString(), Description: &description,
		OwnWorkingHours: own}
	if hours, ok := asObject[workingHoursModel](ctx, m.WorkingHours, diags); ok && own {
		days, _ := asSet[string](ctx, hours.Days, diags)
		weekdays := make([]gen.Weekday, len(days))
		for i, d := range days {
			weekdays[i] = gen.Weekday(d)
		}
		in.WorkingHours = &gen.WorkingHours{Days: weekdays, Start: hours.Start.ValueString(),
			End: hours.End.ValueString(), TimeZone: hours.TimeZone.ValueString()}
	}
	matchers := matchersInput(ctx, m.Matchers, diags)
	in.Matchers = &matchers
	entries, _ := asList[idpEntryModel](ctx, m.IdpEntries, diags)
	idp := make([]gen.TeamIdpEntry, 0, len(entries))
	for _, e := range entries {
		entry := gen.TeamIdpEntry{Group: e.Group.ValueString()}
		if known(e.Claim) && e.Claim.ValueString() != "" {
			entry.Claim = new(e.Claim.ValueString())
		}
		idp = append(idp, entry)
	}
	in.IdpEntries = &idp
	ms, _ := asSet[teamMentionModel](ctx, m.TeamMentions, diags)
	mentions := make([]gen.TeamMentionInput, 0, len(ms))
	for _, tm := range ms {
		mentions = append(mentions, gen.TeamMentionInput{ConnectionId: tm.ConnectionID.ValueString(),
			Group: tm.Group.ValueString(), GroupId: pointerOf[string](tm.GroupID)})
	}
	in.TeamMentions = &mentions
	diags.Append(RequireManagedBy(&in)...)
	return in
}

// matchersInput is the Matchers of a request body, in order.
func matchersInput(ctx context.Context, l types.List, diags *diag.Diagnostics) []gen.Matcher {
	matchers, _ := asList[matcherModel](ctx, l, diags)
	out := make([]gen.Matcher, 0, len(matchers))
	for _, mm := range matchers {
		out = append(out, gen.Matcher{Label: mm.Label.ValueString(), Op: gen.MatcherOp(mm.Op.ValueString()),
			Value: mm.Value.ValueString()})
	}
	return out
}

// matchersState is the Matchers of a read for the state.
func matchersState(ctx context.Context, matchers []gen.Matcher, diags *diag.Diagnostics) types.List {
	items := make([]matcherModel, 0, len(matchers))
	for _, mm := range matchers {
		items = append(items, matcherModel{Label: types.StringValue(mm.Label), Op: types.StringValue(string(mm.Op)),
			Value: types.StringValue(mm.Value)})
	}
	return listOf(ctx, matcherType, items, diags)
}

// teamModelOf is the Team as read, with its etag: the Working hours only when they are its own, since a read carries
// the Organization's otherwise.
func teamModelOf(ctx context.Context, t *gen.Team, etag string, diags *diag.Diagnostics) teamModel {
	if etag == "" && t.Etag != nil {
		etag = *t.Etag
	}
	m := teamModel{ID: types.StringValue(t.Id), ETag: types.StringValue(etag), Name: types.StringValue(t.Name),
		Slug: types.StringValue(t.Slug), Description: types.StringValue(t.Description),
		OwnWorkingHours: types.BoolValue(t.OwnWorkingHours), WorkingHours: types.ObjectNull(workingHoursType.AttrTypes),
		Matchers: matchersState(ctx, t.Matchers, diags)}
	if t.OwnWorkingHours {
		days := make([]string, len(t.WorkingHours.Days))
		for i, d := range t.WorkingHours.Days {
			days[i] = string(d)
		}
		m.WorkingHours = objectOf(ctx, workingHoursType, workingHoursModel{Days: setOf(ctx, days, diags),
			Start: types.StringValue(t.WorkingHours.Start), End: types.StringValue(t.WorkingHours.End),
			TimeZone: types.StringValue(t.WorkingHours.TimeZone)}, diags)
	}
	entries := make([]idpEntryModel, 0, len(t.IdpEntries))
	for _, e := range t.IdpEntries {
		claim := ""
		if e.Claim != nil {
			claim = *e.Claim
		}
		entries = append(entries, idpEntryModel{Claim: types.StringValue(claim), Group: types.StringValue(e.Group)})
	}
	m.IdpEntries = listOf(ctx, idpEntryType, entries, diags)
	mentions := make([]teamMentionModel, 0, len(t.TeamMentions))
	for _, tm := range t.TeamMentions {
		mentions = append(mentions, teamMentionModel{ConnectionID: types.StringValue(tm.ConnectionId),
			Group: types.StringValue(tm.Group), GroupID: stringOf(tm.GroupId)})
	}
	set, d := types.SetValueFrom(ctx, teamMentionType, mentions)
	diags.Append(d...)
	m.TeamMentions = set
	return m
}

// sameTeam reports whether the part of the Team current that muster_team manages is as in its prior state.
func sameTeam(ctx context.Context, current *gen.Team, prior teamModel) bool {
	var diags diag.Diagnostics
	m := teamModelOf(ctx, current, "", &diags)
	if diags.HasError() {
		return false
	}
	return !slices.ContainsFunc([][2]attr.Value{
		{m.Name, prior.Name}, {m.Slug, prior.Slug}, {m.Description, prior.Description},
		{m.OwnWorkingHours, prior.OwnWorkingHours}, {m.WorkingHours, prior.WorkingHours},
		{m.Matchers, prior.Matchers}, {m.IdpEntries, prior.IdpEntries}, {m.TeamMentions, prior.TeamMentions},
	}, func(pair [2]attr.Value) bool { return !pair[0].Equal(pair[1]) })
}

func storeTeam(ctx context.Context, t *gen.Team, etag string, state *tfsdk.State, diags *diag.Diagnostics) {
	m := teamModelOf(ctx, t, etag, diags)
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}
