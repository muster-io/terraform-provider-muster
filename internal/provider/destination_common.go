// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/oapi-codegen/nullable"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// destinationCommon is the part of the model that every Destination resource shares.
type destinationCommon struct {
	ID             types.String `tfsdk:"id"`
	ETag           types.String `tfsdk:"etag"`
	Name           types.String `tfsdk:"name"`
	MentionEntries types.List   `tfsdk:"mention_entries"`
	OwningTeamID   types.String `tfsdk:"owning_team_id"`
	Limiter        types.Object `tfsdk:"limiter"`
}

// messengerCommon is what the Destinations of messengers add: the Connection that posts, the channel and the button
// set. An outgoing webhook has none of them.
type messengerCommon struct {
	ConnectionID types.String `tfsdk:"connection_id"`
	ChannelID    types.String `tfsdk:"channel_id"`
	Buttons      types.Object `tfsdk:"buttons"`
}

type mentionEntryModel struct {
	Target types.Object `tfsdk:"target"`
	Events types.Set    `tfsdk:"events"`
}

type mentionTargetModel struct {
	Kind     types.String `tfsdk:"kind"`
	Everyone types.String `tfsdk:"everyone"`
	UserID   types.String `tfsdk:"user_id"`
	Group    types.String `tfsdk:"group"`
	GroupID  types.String `tfsdk:"group_id"`
	TeamID   types.String `tfsdk:"team_id"`
}

type destinationButtonsModel struct {
	Source types.String `tfsdk:"source"`
	Items  types.List   `tfsdk:"items"`
}

// mentionEvents are the Loud events of Mention entries, which an entry without events applies to.
var mentionEvents = []gen.MentionEvent{gen.MentionEventNewAlertGroup, gen.MentionEventNewAlerts,
	gen.MentionEventReopen, gen.MentionEventAckTimeout, gen.MentionEventSnoozeEnded, gen.MentionEventRiseToUrgent,
	gen.MentionEventStormStarted}

var (
	mentionTargetType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"kind": types.StringType, "everyone": types.StringType, "user_id": types.StringType,
		"group": types.StringType, "group_id": types.StringType, "team_id": types.StringType,
	}}
	mentionEntryType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"target": mentionTargetType, "events": types.SetType{ElemType: types.StringType},
	}}
	buttonItemType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"button": types.StringType, "snooze_seconds": types.Int64Type, "preset": types.StringType,
	}}
	destinationButtonsType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"source": types.StringType, "items": types.ListType{ElemType: buttonItemType},
	}}
)

// destinationShared is what the request body of every Destination type carries beside the type's own fields.
type destinationShared struct {
	Name           string
	MentionEntries []gen.MentionEntryInput
	OwningTeamID   nullable.Nullable[string]
	Limiter        gen.Limiter
}

// destinationRead is what the read of every Destination type carries beside the type's own fields.
type destinationRead struct {
	ID             string
	Name           string
	ETag           *string
	MentionEntries []gen.MentionEntry
	OwningTeamID   nullable.Nullable[string]
	Limiter        gen.Limiter
}

// destinationVariant is the model of the resource of one Destination type, with what the type adds to the lifecycle
// that the Destination resources share.
type destinationVariant[M any] interface {
	*M
	common() *destinationCommon
	// input is the request body of the planned model, with the shared fields.
	input(ctx context.Context, shared destinationShared, c change, diags *diag.Diagnostics) gen.DestinationInput
	// fill sets the type's own attributes from the read, over the model: the plan of a write or the prior state of a
	// refresh. It returns the shared fields of the read.
	fill(ctx context.Context, read gen.Destination, refresh bool, diags *diag.Diagnostics) destinationRead
}

// destinationKind describes the resource of one Destination type.
type destinationKind struct {
	// Type is the Destination type, which names the resource muster_<type>_destination.
	Type gen.DestinationType
	// Title is the type as people read it, such as "Mattermost" or "outgoing webhook".
	Title string
	// Limiter is the limiter that a configuration without one takes, and LimiterNote where it comes from.
	Limiter     gen.Limiter
	LimiterNote string
	// Mentions says whom the type's messenger can mention, for the documentation of mention_entries.
	Mentions string
	// Validate checks the configuration of the type, such as its write-only attributes; nil checks nothing.
	Validate func(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse)
}

// noun is the kind of the Destination with its article, such as "a Mattermost Destination".
func (k destinationKind) noun() string {
	if strings.ContainsAny(k.Title[:1], "aeiouAEIOU") {
		return "an " + k.Title + " Destination"
	}
	return "a " + k.Title + " Destination"
}

// destinationSchema is the schema of a Destination resource: the shared attributes and the type's own ones.
func destinationSchema(k destinationKind, description string, own map[string]schema.Attribute) schema.Schema {
	attributes := map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Destination's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag":            ETagAttribute(),
		"name":            schema.StringAttribute{Required: true, MarkdownDescription: "The Destination's name."},
		"mention_entries": mentionEntriesAttribute(k.Mentions),
		"owning_team_id": schema.StringAttribute{Optional: true, MarkdownDescription: "The `public_id` of the " +
			"Muster Team that owns the Destination, which only organizes and filters it: owning it never makes it " +
			"one of the Team's Destinations, which the Team's Destination entries name. Left out, none."},
		"limiter": destinationLimiterAttribute(k),
	}
	maps.Copy(attributes, own)
	return schema.Schema{
		MarkdownDescription: description + " Routes and Teams name it in their Destination entries. An optional " +
			"attribute that the configuration leaves out takes the default it states, so that a change made " +
			"elsewhere is undone by the next apply. The Destination's health, its Mention warnings, the Routes and " +
			"Teams that use it and the deprecated `mentions` are not attributes. Imported by its `public_id`; the " +
			"id of a Destination of another type fails the import.",
		Attributes: attributes,
	}
}

// messengerAttributes are the attributes of the Destinations of messengers: the Connection, the channel and the
// button set.
func messengerAttributes(title, channel string) map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"connection_id": schema.StringAttribute{Required: true, MarkdownDescription: fmt.Sprintf("The "+
			"`public_id` of the %s Connection that posts to the channel.", title)},
		"channel_id": schema.StringAttribute{Required: true, MarkdownDescription: channel + " Saving the " +
			"Destination runs its check, which posts nothing; one that fails it is refused."},
		"buttons": buttonsAttribute(),
	}
}

func destinationLimiterAttribute(k destinationKind) schema.SingleNestedAttribute {
	a := limiterAttribute(k.Limiter)
	a.MarkdownDescription = fmt.Sprintf("The rate limit of the Destination's requests, sends and edits together: "+
		"`limit` requests per `per_seconds` seconds. Left out, %d per %d s, %s.", k.Limiter.Limit,
		k.Limiter.PerSeconds, k.LimiterNote)
	return a
}

func mentionEntriesAttribute(mentions string) schema.ListNestedAttribute {
	events := make([]string, len(mentionEvents))
	values := make([]attr.Value, len(mentionEvents))
	for i, e := range mentionEvents {
		events[i] = "`" + string(e) + "`"
		values[i] = types.StringValue(string(e))
	}
	optional := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, MarkdownDescription: description}
	}
	return schema.ListNestedAttribute{
		Optional: true,
		Computed: true,
		MarkdownDescription: "The Mention entries, in order: whom the Destination's messages mention and on which " +
			"Loud events. " + mentions + " Left out, none, which mentions nobody.",
		NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"target": schema.SingleNestedAttribute{
				Required: true,
				MarkdownDescription: "Whom the entry mentions, with the attributes of its `kind` only: Muster refuses " +
					"another.",
				Attributes: map[string]schema.Attribute{
					"kind": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`everyone` in the " +
						"chat, a `user`, a messenger `group`, a `team`, the Teams of the Alert Group " +
						"(`teams_from_label`), the On-call of a Team's main Schedule (`on_call_of_team`), or the " +
						"On-call of each Team of the Alert Group (`on_call_of_teams_from_label`)."},
						gen.MentionTargetKindValues()),
					"everyone": OneOf(optional("With `everyone`, the word of the messenger: `channel`, `here`, "+
						"`all` or `everyone`."), gen.MentionTargetInputEveryoneValues()),
					"user_id": optional("With `user`, the User's `public_id`."),
					"group": optional("With `group`, the group's name without `@`, such as the handle of a Slack " +
						"user group."),
					"group_id": optional("With `group` on Slack, the Slack user group's id (`S…`), which Slack " +
						"needs and the other messengers refuse."),
					"team_id": optional("With `team` and `on_call_of_team`, the Muster Team's `public_id`."),
				},
			},
			"events": OneOf(schema.SetAttribute{
				Optional: true, Computed: true, ElementType: types.StringType,
				MarkdownDescription: "The Loud events the entry applies to: " + strings.Join(events, ", ") +
					". Left out, all of them.",
				Default: setdefault.StaticValue(types.SetValueMust(types.StringType, values)),
			}, gen.MentionEventValues()),
		}},
		Default: listdefault.StaticValue(types.ListValueMust(mentionEntryType, []attr.Value{})),
	}
}

func buttonsAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Computed: true,
		MarkdownDescription: "The button set of the Destination's Root messages. Left out, `organization`: the " +
			"Organization's button set, which `muster_organization` sets, with its later changes.",
		Attributes: map[string]schema.Attribute{
			"source": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`organization`, the " +
				"Organization's button set, or `own`, the buttons of `items`."}, gen.DestinationButtonSetSourceValues()),
			"items": schema.ListNestedAttribute{
				Optional: true,
				MarkdownDescription: "With `own`, the buttons that show, in order. Muster ignores them with " +
					"`organization`, and the state keeps the configured ones; after an import the state has none, so " +
					"such a configuration plans one update.",
				NestedObject: schema.NestedAttributeObject{Attributes: buttonItemAttributes()},
			},
		},
		Default: objectdefault.StaticValue(types.ObjectValueMust(destinationButtonsType.AttrTypes,
			map[string]attr.Value{
				"source": types.StringValue(string(gen.DestinationButtonSetSourceOrganization)),
				"items":  types.ListNull(buttonItemType),
			})),
	}
}

// buttonItemAttributes are the attributes of a button of a button set, a Destination's or the Organization's.
func buttonItemAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"button": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`acknowledge`, `resolve`, " +
			"`snooze` or `snooze_preset`."}, gen.ButtonSetItemButtonValues()),
		"snooze_seconds": schema.Int64Attribute{Optional: true, MarkdownDescription: "With `snooze`, the Snooze " +
			"duration in seconds."},
		"preset": OneOf(schema.StringAttribute{Optional: true, MarkdownDescription: "With `snooze_preset`, the " +
			"Snooze preset: `tomorrow` or `week_start`."}, gen.SnoozePresetValues()),
	}
}

// mentionEntriesInput is the Mention entries of a request body, in order; an entry without events applies to all.
func mentionEntriesInput(ctx context.Context, l types.List, diags *diag.Diagnostics) []gen.MentionEntryInput {
	entries, _ := asList[mentionEntryModel](ctx, l, diags)
	out := make([]gen.MentionEntryInput, 0, len(entries))
	for _, e := range entries {
		t, _ := asObject[mentionTargetModel](ctx, e.Target, diags)
		in := gen.MentionEntryInput{Target: gen.MentionTargetInput{Kind: gen.MentionTargetKind(t.Kind.ValueString()),
			Everyone: pointerOf[gen.MentionTargetInputEveryone](t.Everyone), UserId: pointerOf[string](t.UserID),
			Group: pointerOf[string](t.Group), GroupId: pointerOf[string](t.GroupID),
			TeamId: pointerOf[string](t.TeamID)}}
		if events, ok := asSet[string](ctx, e.Events, diags); ok {
			list := make([]gen.MentionEvent, len(events))
			for i, ev := range events {
				list[i] = gen.MentionEvent(ev)
			}
			in.Events = &list
		}
		out = append(out, in)
	}
	return out
}

// mentionEntriesState is the Mention entries of a read for the state, without what each mentions now.
func mentionEntriesState(ctx context.Context, entries []gen.MentionEntry, diags *diag.Diagnostics) types.List {
	items := make([]mentionEntryModel, 0, len(entries))
	for _, e := range entries {
		t := mentionTargetModel{Kind: types.StringValue(string(e.Target.Kind)), Everyone: stringOf(e.Target.Everyone),
			UserID: stringOf(e.Target.UserId), Group: stringOf(e.Target.Group), GroupID: stringOf(e.Target.GroupId),
			TeamID: stringOf(e.Target.TeamId)}
		events := make([]string, len(e.Events))
		for i, ev := range e.Events {
			events[i] = string(ev)
		}
		items = append(items, mentionEntryModel{Target: objectOf(ctx, mentionTargetType, t, diags),
			Events: setOf(ctx, events, diags)})
	}
	return listOf(ctx, mentionEntryType, items, diags)
}

// buttonsInput is the button set of a request body: the planned one, or organization.
func buttonsInput(ctx context.Context, o types.Object, diags *diag.Diagnostics) *gen.DestinationButtonSet {
	set := gen.DestinationButtonSet{Source: gen.DestinationButtonSetSourceOrganization}
	b, ok := asObject[destinationButtonsModel](ctx, o, diags)
	if !ok {
		return &set
	}
	if v := pointerOf[gen.DestinationButtonSetSource](b.Source); v != nil {
		set.Source = *v
	}
	if items, ok := asList[buttonItemModel](ctx, b.Items, diags); ok {
		out := make([]gen.ButtonSetItem, 0, len(items))
		for _, it := range items {
			item := gen.ButtonSetItem{Button: gen.ButtonSetItemButton(it.Button.ValueString()),
				Preset: pointerOf[gen.SnoozePreset](it.Preset)}
			if known(it.SnoozeSeconds) {
				item.SnoozeSeconds = new(it.SnoozeSeconds.ValueInt64())
			}
			out = append(out, item)
		}
		set.Items = &out
	}
	return &set
}

// buttonsState is the button set of a read for the state over prior. Muster ignores the items of the set
// organization and reads it without them, so the items of a prior organization stay.
func buttonsState(ctx context.Context, read gen.DestinationButtonSet, prior types.Object,
	diags *diag.Diagnostics) types.Object {
	m := destinationButtonsModel{Source: types.StringValue(string(read.Source)), Items: types.ListNull(buttonItemType)}
	switch {
	case read.Items != nil && read.Source == gen.DestinationButtonSetSourceOwn:
		items := make([]buttonItemModel, 0, len(*read.Items))
		for _, it := range *read.Items {
			item := buttonItemModel{Button: types.StringValue(string(it.Button)), SnoozeSeconds: types.Int64Null(),
				Preset: stringOf(it.Preset)}
			if it.SnoozeSeconds != nil {
				item.SnoozeSeconds = types.Int64Value(*it.SnoozeSeconds)
			}
			items = append(items, item)
		}
		m.Items = listOf(ctx, buttonItemType, items, diags)
	case read.Source == gen.DestinationButtonSetSourceOrganization:
		if p, ok := asObject[destinationButtonsModel](ctx, prior, diags); ok &&
			p.Source.ValueString() == string(gen.DestinationButtonSetSourceOrganization) && !p.Items.IsUnknown() {
			m.Items = p.Items
		}
	}
	return objectOf(ctx, destinationButtonsType, m, diags)
}

// fillMessenger sets the attributes of a messenger's Destination from its read.
func (m *messengerCommon) fillMessenger(ctx context.Context, connectionID, channelID string,
	buttons gen.DestinationButtonSet, diags *diag.Diagnostics) {
	m.ConnectionID = types.StringValue(connectionID)
	m.ChannelID = types.StringValue(channelID)
	m.Buttons = buttonsState(ctx, buttons, m.Buttons, diags)
}

// destinationInputOf marks the variant body managed by Terraform and wraps it in the union body: a union has no
// managed_by of its own, so RequireManagedBy takes the variant, then From<Variant> encodes it.
func destinationInputOf[V any](variant *V, from func(*gen.DestinationInput, V) error,
	diags *diag.Diagnostics) gen.DestinationInput {
	var body gen.DestinationInput
	diags.Append(RequireManagedBy(variant)...)
	if diags.HasError() {
		return body
	}
	if err := from(&body, *variant); err != nil {
		diags.AddError("Cannot encode the Destination", err.Error())
	}
	return body
}

// destinationResource is the resource of one Destination type; M is its model, P the model's pointer.
type destinationResource[M any, P destinationVariant[M]] struct {
	configuredClient
	kind   destinationKind
	schema *schema.Schema
}

var (
	_ resource.ResourceWithConfigure      = (*destinationResource[mattermostDestinationModel, *mattermostDestinationModel])(nil)
	_ resource.ResourceWithImportState    = (*destinationResource[mattermostDestinationModel, *mattermostDestinationModel])(nil)
	_ resource.ResourceWithValidateConfig = (*destinationResource[mattermostDestinationModel, *mattermostDestinationModel])(nil)
	_ resource.ResourceWithModifyPlan     = (*destinationResource[mattermostDestinationModel, *mattermostDestinationModel])(nil)
)

func (r *destinationResource[M, P]) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + string(r.kind.Type) + "_destination"
}

func (r *destinationResource[M, P]) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = *r.schema
}

func (r *destinationResource[M, P]) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse) {
	if r.kind.Validate != nil {
		r.kind.Validate(ctx, req, resp)
	}
}

// ModifyPlan plans the named Secrets of an outgoing webhook; the other types plan as the framework does.
func (r *destinationResource[M, P]) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse) {
	var m M
	if req.Plan.Raw.IsNull() || secretsOf[M, P](&m) == nil {
		return
	}
	planSecretNames(ctx, req, resp)
}

func (r *destinationResource[M, P]) object(name types.String) Object {
	return Object{Kind: r.kind.Title + " Destination", Name: name.ValueString(), Schema: r.schema}
}

func (r *destinationResource[M, P]) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var m M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	c := change{config: req.Config, plan: req.Plan}
	body := r.body(ctx, &m, c, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateDestinationWithResponse(ctx, body)
	var created *gen.DestinationCreated
	var etag string
	if err == nil {
		created, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201,
			func(*gen.DestinationCreated) *string { return nil })
	}
	if err != nil {
		resp.Diagnostics.Append(r.object(P(&m).common().Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	r.apply(ctx, &m, created.Destination, etag, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if s := secretsOf[M, P](&m); s != nil {
		s.SigningSecret = nullableStringOf(created.SigningSecret)
		r.writeSecrets(ctx, &m, s, c, nil, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *destinationResource[M, P]) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m M
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	common := P(&m).common()
	name := common.Name
	if !known(name) {
		name = common.ID
	}
	dest, etag, err := r.get(ctx, common.ID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		resp.Diagnostics.Append(r.object(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	r.apply(ctx, &m, *dest, etag, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if s := secretsOf[M, P](&m); s != nil {
		names, ok := listSecretNames(ctx, r.client, r.object(common.Name), common.ID.ValueString(),
			&resp.Diagnostics)
		if !ok {
			return
		}
		s.refreshed(ctx, names, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *destinationResource[M, P]) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var m, prior M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	c := change{config: req.Config, plan: req.Plan, state: &req.State}
	state := P(&prior).common()
	s := secretsOf[M, P](&m)
	if s == nil || !onlySecretsChange(ctx, req.Plan, req.State, &resp.Diagnostics) {
		body := r.body(ctx, &m, c, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		answer, err := r.client.UpdateDestinationWithResponse(ctx, state.ID.ValueString(),
			&gen.UpdateDestinationParams{IfMatch: state.ETag.ValueString()}, body)
		var dest *gen.Destination
		var etag string
		if err == nil {
			dest, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, destinationETag)
		}
		if err != nil {
			resp.Diagnostics.Append(r.object(state.Name).ErrorDiagnostics(ctx, "update", err)...)
			return
		}
		r.apply(ctx, &m, *dest, etag, false, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
	} else {
		P(&m).common().ID, P(&m).common().ETag = state.ID, state.ETag
	}
	if s != nil {
		before := secretsOf[M, P](&prior)
		s.SigningSecret = before.SigningSecret
		r.writeSecrets(ctx, &m, s, c, before, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *destinationResource[M, P]) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var m M
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	common := P(&m).common()
	etag := common.ETag.ValueString()
	answer, err := r.client.DeleteDestinationWithResponse(ctx, common.ID.ValueString(),
		&gen.DeleteDestinationParams{IfMatch: &etag})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(r.object(common.Name).ErrorDiagnostics(ctx, "delete", err)...)
	}
}

func (r *destinationResource[M, P]) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}

func (r *destinationResource[M, P]) get(ctx context.Context, id string) (*gen.Destination, string, error) {
	answer, err := r.client.GetDestinationWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, destinationETag)
}

// body is the request body of the planned model m.
func (r *destinationResource[M, P]) body(ctx context.Context, m *M, c change, diags *diag.Diagnostics) gen.DestinationInput {
	common := P(m).common()
	shared := destinationShared{Name: common.Name.ValueString(), Limiter: r.kind.Limiter,
		MentionEntries: mentionEntriesInput(ctx, common.MentionEntries, diags)}
	if l, ok := asObject[limiterModel](ctx, common.Limiter, diags); ok {
		shared.Limiter = gen.Limiter{Limit: int(l.Limit.ValueInt64()), PerSeconds: int(l.PerSeconds.ValueInt64())}
	}
	if known(common.OwningTeamID) {
		shared.OwningTeamID.Set(common.OwningTeamID.ValueString())
	} else {
		shared.OwningTeamID.SetNull()
	}
	if diags.HasError() {
		return gen.DestinationInput{}
	}
	return P(m).input(ctx, shared, c, diags)
}

// apply writes the read dest with its etag into the model m, the plan of a write or the prior state of a refresh. A
// Destination of another type is an error that names its type.
func (r *destinationResource[M, P]) apply(ctx context.Context, m *M, dest gen.Destination, etag string, refresh bool,
	diags *diag.Diagnostics) {
	common := P(m).common()
	kind, err := dest.Discriminator()
	if err != nil || kind != string(r.kind.Type) {
		diags.AddError(fmt.Sprintf("Destination %s is not %s", common.ID.ValueString(), r.kind.noun()),
			fmt.Sprintf("Muster answered a Destination of the type %q. A Destination's type never changes: manage "+
				"it with muster_%s_destination.", kind, kind))
		return
	}
	read := P(m).fill(ctx, dest, refresh, diags)
	if diags.HasError() {
		return
	}
	if etag == "" && read.ETag != nil {
		etag = *read.ETag
	}
	common.ID = types.StringValue(read.ID)
	common.ETag = types.StringValue(etag)
	common.Name = types.StringValue(read.Name)
	common.MentionEntries = mentionEntriesState(ctx, read.MentionEntries, diags)
	common.OwningTeamID = nullableStringOf(read.OwningTeamID)
	common.Limiter = objectOf(ctx, limiterType, limiterModel{Limit: types.Int64Value(int64(read.Limiter.Limit)),
		PerSeconds: types.Int64Value(int64(read.Limiter.PerSeconds))}, diags)
}

// writeSecrets writes the named Secrets of the planned model m after the write of the Destination, and reads the
// Destination again when they changed it: a Secret's write gives the Destination a new ETag. The etag of m, the
// ETag of the create or update just before or, when only the Secrets change, of the state, is the one the Secrets
// must have. prior is nil on create. When a write fails, the Secrets keep their prior values in the state, so that
// the next apply sends them again.
func (r *destinationResource[M, P]) writeSecrets(ctx context.Context, m *M, s *namedSecretsModel, c change,
	prior *namedSecretsModel, diags *diag.Diagnostics) {
	common := P(m).common()
	id := common.ID.ValueString()
	object := r.object(common.Name)
	var failed diag.Diagnostics
	wrote := syncSecrets(ctx, r.client, object, id, common.ETag.ValueString(), s, c, prior, &failed)
	if wrote {
		dest, etag, err := r.get(ctx, id)
		if err != nil {
			failed.Append(object.ErrorDiagnostics(ctx, "read", err)...)
		} else {
			r.apply(ctx, m, *dest, etag, false, &failed)
		}
	}
	if names, ok := listSecretNames(ctx, r.client, object, id, &failed); ok {
		s.SecretNames = setOf(ctx, names, &failed)
	}
	if failed.HasError() {
		s.keepPrior(prior)
	}
	s.SecretsWO = types.MapNull(types.StringType)
	diags.Append(failed...)
}

// onlySecretsChange reports whether an update changes nothing but the named Secrets of an outgoing webhook, which
// their own operations write: the Destination itself is then not written. The id and the Signing secret never
// change on update.
func onlySecretsChange(ctx context.Context, plan tfsdk.Plan, state tfsdk.State, diags *diag.Diagnostics) bool {
	for _, name := range []string{"id", "etag", "secrets", "secrets_wo", "secrets_wo_version", "secret_names",
		"signing_secret"} {
		p := path.Root(name)
		t, d := plan.Schema.TypeAtPath(ctx, p)
		diags.Append(d...)
		if d.HasError() {
			return false
		}
		null, err := t.ValueFromTerraform(ctx, nullValue(ctx, t))
		if err != nil {
			diags.AddError("Provider bug: no null value", err.Error())
			return false
		}
		diags.Append(plan.SetAttribute(ctx, p, null)...)
		diags.Append(state.SetAttribute(ctx, p, null)...)
	}
	return !diags.HasError() && plan.Raw.Equal(state.Raw)
}

func nullValue(ctx context.Context, t attr.Type) tftypes.Value {
	return tftypes.NewValue(t.TerraformType(ctx), nil)
}

// destinationETag is the etag of a Destination as read, for an answer without the header.
func destinationETag(d *gen.Destination) *string {
	raw, err := d.MarshalJSON()
	if err != nil {
		return nil
	}
	var v struct {
		ETag *string `json:"etag"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v.ETag
}
