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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/oapi-codegen/nullable"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// routeSettings are the attributes of a Route that muster_route and muster_default_route share; muster_route adds
// its name, its Matchers and its profile.
type routeSettings struct {
	ManagedBy          types.String `tfsdk:"managed_by"`
	Review             types.String `tfsdk:"profile_change_id"`
	MessageProfile     types.Object `tfsdk:"message_profile"`
	ID                 types.String `tfsdk:"id"`
	ETag               types.String `tfsdk:"etag"`
	Description        types.String `tfsdk:"description"`
	MinimumSeverity    types.String `tfsdk:"minimum_severity"`
	GroupKey           types.List   `tfsdk:"group_key"`
	DestinationEntries types.Set    `tfsdk:"destination_entries"`
	ChainEntries       types.Set    `tfsdk:"chain_entries"`
	DeliverToTeams     types.Bool   `tfsdk:"deliver_to_teams"`
	RunTeamChains      types.Bool   `tfsdk:"run_team_chains"`
	OwningTeamID       types.String `tfsdk:"owning_team_id"`
	OwnMessageLabels   types.Bool   `tfsdk:"own_message_labels"`
	MessageLabels      types.List   `tfsdk:"message_labels"`
	Policy             types.Object `tfsdk:"policy"`
}

type routeDestinationEntryModel struct {
	DestinationID     types.String `tfsdk:"destination_id"`
	SeverityCondition types.String `tfsdk:"severity_condition"`
}

type routeChainEntryModel struct {
	ChainID           types.String `tfsdk:"chain_id"`
	SeverityCondition types.String `tfsdk:"severity_condition"`
}

type routePolicyModel struct {
	ReopenWindowSeconds         types.Int64  `tfsdk:"reopen_window_seconds"`
	GracePeriodSeconds          types.Int64  `tfsdk:"grace_period_seconds"`
	UrgentRiseRemovesAck        types.Bool   `tfsdk:"urgent_rise_removes_ack"`
	SnoozeDurationsSeconds      types.List   `tfsdk:"snooze_durations_seconds"`
	ThreadBatchingWindowSeconds types.Int64  `tfsdk:"thread_batching_window_seconds"`
	StormThreshold              types.Int64  `tfsdk:"storm_threshold"`
	Language                    types.String `tfsdk:"language"`
	Templates                   types.Object `tfsdk:"templates"`
	AckTimeout                  types.Object `tfsdk:"ack_timeout"`
	Reminders                   types.Object `tfsdk:"reminders"`
	AutoUnacknowledge           types.Bool   `tfsdk:"auto_unacknowledge"`
}

type routeTemplatesModel struct {
	RootMessage      types.String `tfsdk:"root_message"`
	Line             types.String `tfsdk:"line"`
	AckTimeoutNotice types.String `tfsdk:"ack_timeout_notice"`
}

type ackTimeoutModel struct {
	Enabled              types.Bool  `tfsdk:"enabled"`
	FirstIntervalSeconds types.Int64 `tfsdk:"first_interval_seconds"`
}

type remindersModel struct {
	Enabled              types.Bool  `tfsdk:"enabled"`
	FirstIntervalSeconds types.Int64 `tfsdk:"first_interval_seconds"`
	CapSeconds           types.Int64 `tfsdk:"cap_seconds"`
}

var (
	routeDestinationEntryType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"destination_id": types.StringType, "severity_condition": types.StringType,
	}}
	routeChainEntryType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"chain_id": types.StringType, "severity_condition": types.StringType,
	}}
	routeTemplatesType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"root_message": types.StringType, "line": types.StringType, "ack_timeout_notice": types.StringType,
	}}
	ackTimeoutType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"enabled": types.BoolType, "first_interval_seconds": types.Int64Type,
	}}
	remindersType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"enabled": types.BoolType, "first_interval_seconds": types.Int64Type, "cap_seconds": types.Int64Type,
	}}
	routePolicyType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"reopen_window_seconds": types.Int64Type, "grace_period_seconds": types.Int64Type,
		"urgent_rise_removes_ack": types.BoolType, "snooze_durations_seconds": types.ListType{ElemType: types.Int64Type},
		"thread_batching_window_seconds": types.Int64Type, "storm_threshold": types.Int64Type,
		"language": types.StringType, "templates": routeTemplatesType, "ack_timeout": ackTimeoutType,
		"reminders": remindersType, "auto_unacknowledge": types.BoolType,
	}}
)

// profileInformational is the default of the Route profiles of listRouteProfiles, which only the provider knows a
// Route by.
const profileInformational = string(gen.Informational)

const profileNote = " Left out, the value of the `profile`."

// routeAttributes are the attributes of routeSettings. With kept, each is optional and computed and keeps Muster's
// value when the configuration leaves it out, as on an object that exists once (muster_default_route); otherwise
// each takes the default it states, and the Group key and the policy those of the profile (muster_route).
func routeAttributes(kept bool) map[string]schema.Attribute {
	str := func(description, defaultValue, defaultText string) schema.StringAttribute {
		if kept {
			return keptString(description)
		}
		return schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(defaultValue),
			MarkdownDescription: description + " Defaults to " + defaultText + "."}
	}
	boolean := func(description string, defaultValue bool) schema.Attribute {
		if kept {
			return keptBool(description)
		}
		return schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(defaultValue),
			MarkdownDescription: fmt.Sprintf("%s Defaults to `%t`.", description, defaultValue)}
	}
	entries := func(description, idAttribute, noun string, entryType basetypes.ObjectType) schema.Attribute {
		a := schema.SetNestedAttribute{Optional: true, Computed: true,
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				idAttribute: schema.StringAttribute{Required: true, MarkdownDescription: fmt.Sprintf("The "+
					"`public_id` of the %s.", noun)},
				"severity_condition": OneOf(schema.StringAttribute{Optional: true, Computed: true,
					Default: stringdefault.StaticString(conditionAny),
					MarkdownDescription: "The Severity levels of the Alert Groups it applies to: `any`, only " +
						"`critical`, or `below_critical`. Defaults to `any`."}, gen.SeverityConditionValues()),
			}}}
		description += " A set: Muster keeps them in the order of their ids."
		if kept {
			a.MarkdownDescription = description + keptNote
			a.PlanModifiers = []planmodifier.Set{setplanmodifier.UseStateForUnknown()}
			return a
		}
		a.MarkdownDescription = description + " Defaults to none."
		a.Default = setdefault.StaticValue(types.SetValueMust(entryType, []attr.Value{}))
		return a
	}
	groupKey := schema.ListAttribute{Optional: true, Computed: true, ElementType: types.StringType,
		MarkdownDescription: "The Group key: the label names whose values split the Route's Alerts into Alert " +
			"Groups, in order; a missing label counts as an empty value."}
	owningTeam := schema.StringAttribute{Optional: true, MarkdownDescription: "The `public_id` of the Team that " +
		"owns the Route, which only organizes and filters and never adds delivery. Left out, none."}
	messageLabels := schema.ListAttribute{Optional: true, ElementType: types.StringType,
		MarkdownDescription: "With `own_message_labels`, the label names of the line of key labels of the Route's " +
			"Root messages (\"Labels in the message\"), in order. Without it, Muster computes the list from the " +
			"Group key and the Organization's settings, and the attribute is null."}
	policy := schema.SingleNestedAttribute{Optional: true, Computed: true, Attributes: routePolicyAttributes(kept),
		MarkdownDescription: "The policy of the Route's Alert Groups and messages. The fields it leaves out take " +
			"the values of the `profile`, as the web UI fills a new Route's form from a profile."}
	if kept {
		groupKey = keptStringList(groupKey.MarkdownDescription)
		owningTeam = keptString("The `public_id` of the Team that owns the Route, which only organizes and " +
			"filters and never adds delivery. Since null keeps the owner, the provider cannot clear it: clear it " +
			"in the web UI or through the API.")
		messageLabels = keptStringList(messageLabels.MarkdownDescription)
		policy = keptObject("The policy of the Route's Alert Groups and messages, each field of which keeps its "+
			"value in Muster when the configuration leaves it out.", routePolicyAttributes(kept))
	} else {
		groupKey.MarkdownDescription += " Left out, the Group key of the `profile`."
	}
	return map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Route's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag":              ETagAttribute(),
		"managed_by":        managedAttribute(),
		"profile_change_id": reviewAttribute(),
		"message_profile":   messageProfileAssignmentAttribute(),
		"description":       str("The description.", "", "empty"),
		"minimum_severity": OneOf(str("The Minimum severity: the lowest Severity level the Route gives its "+
			"Alert Groups, `none`, `warning` or `critical`. A change applies at once to the Route's open Alert "+
			"Groups.", string(gen.MinimumSeverityNone), "`none`"), gen.MinimumSeverityValues()),
		"group_key": groupKey,
		"destination_entries": entries("The Route's Destinations, each once with its Severity condition, checked "+
			"against the Severity level of each Alert Group of the Route.", "destination_id", "Destination",
			routeDestinationEntryType),
		"chain_entries": entries("The Escalation chains of the Route, each once with its Severity condition.",
			"chain_id", "Escalation chain", routeChainEntryType),
		"deliver_to_teams": boolean("\"Also to the Teams from the label\": whether an Alert Group of the Route "+
			"also goes to the Destinations of each of its Teams whose Severity condition its Severity level meets.",
			false),
		"run_team_chains": boolean("\"Run the Teams' Escalation chains\", read with `deliver_to_teams`: whether "+
			"the Escalation chains of the Alert Group's Teams run too.", true),
		"owning_team_id": owningTeam,
		"own_message_labels": boolean("Whether the Route has its own list of \"Labels in the message\", "+
			"`message_labels`, which it then needs.", false),
		"message_labels": messageLabels,
		"policy":         policy,
	}
}

func routePolicyAttributes(kept bool) map[string]schema.Attribute {
	note := profileNote
	if kept {
		note = ""
	}
	integer := func(description string) schema.Attribute {
		if kept {
			return keptInt64(description)
		}
		return schema.Int64Attribute{Optional: true, Computed: true, MarkdownDescription: description + note}
	}
	boolean := func(description string) schema.Attribute {
		if kept {
			return keptBool(description)
		}
		return schema.BoolAttribute{Optional: true, Computed: true, MarkdownDescription: description + note}
	}
	str := func(description string) schema.StringAttribute {
		if kept {
			return keptString(description)
		}
		return schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: description + note}
	}
	object := func(description string, attributes map[string]schema.Attribute) schema.Attribute {
		if kept {
			return keptObject(description, attributes)
		}
		return schema.SingleNestedAttribute{Optional: true, Computed: true, Attributes: attributes,
			MarkdownDescription: description + " The fields it leaves out take the values of the `profile`."}
	}
	snooze := schema.ListAttribute{Optional: true, Computed: true, ElementType: types.Int64Type,
		MarkdownDescription: "The quick Snooze durations in seconds that messengers and the Snooze dialog offer, " +
			"in order." + note}
	if kept {
		snooze.MarkdownDescription += keptNote
		snooze.PlanModifiers = []planmodifier.List{listplanmodifier.UseStateForUnknown()}
	}
	template := func(description string) schema.Attribute {
		if kept {
			return str(description + " Null is Muster's default, the built-in template; since null keeps the " +
				"template, the provider cannot return to the built-in one: reset it in the web UI or through the API.")
		}
		return str(description + " Null is Muster's default, the built-in template.")
	}
	return map[string]schema.Attribute{
		"reopen_window_seconds": integer("The Reopen window: how long after Muster resolves an Alert Group an " +
			"Alert with the same Group key values reopens it instead of starting a new one."),
		"grace_period_seconds": integer("The Grace period: how long after a person resolves an Alert Group its " +
			"still-firing Alerts are tolerated before a new Alert Group starts."),
		"urgent_rise_removes_ack": boolean("Whether an acknowledged Alert Group whose Severity level rises to " +
			"critical loses its acknowledgement."),
		"snooze_durations_seconds": snooze,
		"thread_batching_window_seconds": integer("The Thread batching window: how long Muster collects new " +
			"thread messages of an Alert Group before sending them as one."),
		"storm_threshold": integer("New Alert Groups per minute above which a Storm starts."),
		"language":        OneOf(str("The language of the Route's messages, `en` or `ru`."), gen.LanguageValues()),
		"templates": object("The message templates, Go templates in Muster's sandbox, dry-run by Muster against "+
			"recent Stored Snapshots; one that fails is refused with its line and column.", map[string]schema.Attribute{
			"root_message": template("The body of the Root message, from the environment and start time to the " +
				"Alerts; its heading, links, notices, footer and buttons always come from Muster."),
			"line":               template("The line of an Alert Group in a list."),
			"ack_timeout_notice": template("The notice of an Ack timeout."),
		}),
		"ack_timeout": object("The Ack timeout: how long a Firing Alert Group may wait for someone to take it "+
			"before Muster calls for attention again, with notices at the first interval, three and seven times it.",
			map[string]schema.Attribute{
				"enabled":                boolean("Whether the Route has an Ack timeout."),
				"first_interval_seconds": integer("The first interval, in seconds."),
			}),
		"reminders": object("The Reminders to the Owner that an acknowledged Alert Group is still open, at "+
			"intervals that double up to a cap.", map[string]schema.Attribute{
			"enabled":                boolean("Whether the Route sends Reminders."),
			"first_interval_seconds": integer("The first interval, in seconds."),
			"cap_seconds":            integer("The cap of the intervals, in seconds, at least the first interval."),
		}),
		"auto_unacknowledge": boolean("Auto-unacknowledge: whether Muster removes an acknowledgement after the " +
			"Owner leaves Reminders unanswered."),
	}
}

// validateMessageLabels checks that message_labels is set only with own_message_labels: Muster reads them only then,
// and a Route of its own labels needs them (requireLabels). An attribute that is unknown passes.
func validateMessageLabels(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse, requireLabels bool) {
	var owner types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("owning_team_id"), &owner)...)
	validateOwnerID(owner, &resp.Diagnostics)
	assignment := configuredAssignment(ctx, req.Config, &resp.Diagnostics)
	if fullyKnown(ctx, assignment) {
		assignmentInput(assignment, &resp.Diagnostics)
	}
	var own types.Bool
	var labels types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("own_message_labels"), &own)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("message_labels"), &labels)...)
	if resp.Diagnostics.HasError() || own.IsUnknown() || labels.IsUnknown() {
		return
	}
	switch {
	case !labels.IsNull() && !own.ValueBool():
		resp.Diagnostics.AddAttributeError(path.Root("message_labels"), "message_labels without own_message_labels",
			"Muster reads a Route's message_labels only with own_message_labels = true; without it, Muster computes "+
				"the labels in the message from the Group key.")
	case requireLabels && own.ValueBool() && labels.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("message_labels"), "Missing message_labels",
			"A Route with own_message_labels = true needs its message_labels.")
	}
}

func routeETag(r *gen.Route) *string {
	return r.Etag
}

func getRoute(ctx context.Context, c *client.Client, id string) (*gen.Route, string, error) {
	answer, err := c.GetRouteWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, routeETag)
}

func putRoute(ctx context.Context, c *client.Client, id, etag string, body gen.RouteInput) (*gen.Route, string,
	error) {
	answer, err := c.UpdateRouteWithResponse(ctx, id, &gen.UpdateRouteParams{IfMatch: etag}, body)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, routeETag)
}

// listRoutes reads the Routes in evaluation order, the Default route last, and the ETag of the list.
func listRoutes(ctx context.Context, c *client.Client) (*gen.RouteList, string, error) {
	answer, err := c.ListRoutesWithResponse(ctx, &gen.ListRoutesParams{})
	if err != nil {
		return nil, "", err
	}
	if err := client.CheckResponse(answer.HTTPResponse, answer.Body); err != nil {
		return nil, "", err
	}
	if answer.JSON200 == nil {
		return nil, "", fmt.Errorf("no Routes in the answer %d of Muster", answer.StatusCode())
	}
	return answer.JSON200, client.ETag(answer.HTTPResponse), nil
}

// routeProfile reads the Route profile id from listRouteProfiles.
func routeProfile(ctx context.Context, c *client.Client, id string) (*gen.RouteProfile, error) {
	profiles, err := routeProfiles(ctx, c)
	if err != nil {
		return nil, err
	}
	for i := range profiles {
		if string(profiles[i].Id) == id {
			return &profiles[i], nil
		}
	}
	return nil, fmt.Errorf("no Route profile %q in Muster", id)
}

func routeProfiles(ctx context.Context, c *client.Client) ([]gen.RouteProfile, error) {
	answer, err := c.ListRouteProfilesWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if err := client.CheckResponse(answer.HTTPResponse, answer.Body); err != nil {
		return nil, err
	}
	if answer.JSON200 == nil {
		return nil, fmt.Errorf("no Route profiles in the answer %d of Muster", answer.StatusCode())
	}
	return answer.JSON200.Items, nil
}

// inferProfile is the profile of a Route imported without one: the profile whose Group key and policy fields the
// Route shares most, informational on a tie, so that a configuration that leaves those fields to the profile plans
// without changes.
func inferProfile(r *gen.Route, profiles []gen.RouteProfile) string {
	best, bestScore := profileInformational, -1
	route := profileFields(r.GroupKey, r.Policy)
	for _, p := range profiles {
		score := 0
		for i, v := range profileFields(p.GroupKey, p.Policy) {
			if v == route[i] {
				score++
			}
		}
		if score > bestScore || score == bestScore && string(p.Id) == profileInformational {
			best, bestScore = string(p.Id), score
		}
	}
	return best
}

// profileFields are the values that a profile gives a Route, in a fixed order.
func profileFields(key []string, p gen.RoutePolicy) []string {
	t := p.Templates
	return []string{fmt.Sprint(key), fmt.Sprint(p.ReopenWindowSeconds), fmt.Sprint(p.GracePeriodSeconds),
		fmt.Sprint(p.UrgentRiseRemovesAck), fmt.Sprint(p.SnoozeDurationsSeconds),
		fmt.Sprint(p.ThreadBatchingWindowSeconds), fmt.Sprint(p.StormThreshold), string(p.Language),
		nullableStringOf(t.RootMessage).String(), nullableStringOf(t.Line).String(),
		nullableStringOf(t.AckTimeoutNotice).String(), fmt.Sprint(p.AckTimeout), fmt.Sprint(p.Reminders),
		fmt.Sprint(p.AutoUnacknowledge)}
}

// overlay is the value of the configuration config over def, the profile's: a null attribute takes def's value, an
// unknown one stays unknown, and an object is overlaid attribute by attribute.
func overlay(ctx context.Context, config, def attr.Value) attr.Value {
	if config == nil || config.IsNull() {
		return def
	}
	object, ok := config.(basetypes.ObjectValue)
	defObject, defOK := def.(basetypes.ObjectValue)
	if !ok || !defOK || object.IsUnknown() || !known(defObject) {
		return config
	}
	attrs := make(map[string]attr.Value, len(object.Attributes()))
	for name, v := range object.Attributes() {
		attrs[name] = overlay(ctx, v, defObject.Attributes()[name])
	}
	out, d := types.ObjectValue(object.AttributeTypes(ctx), attrs)
	if d.HasError() {
		return config
	}
	return out
}

// fullyKnown reports whether v and every value inside it is known.
func fullyKnown(ctx context.Context, v attr.Value) bool {
	tv, err := v.ToTerraformValue(ctx)
	return err == nil && tv.IsFullyKnown()
}

// withProfile is s with the Group key and the policy of the configuration config over those of the profile.
func (s routeSettings) withProfile(ctx context.Context, config routeSettings, profile *gen.RouteProfile,
	diags *diag.Diagnostics) routeSettings {
	s.GroupKey = config.GroupKey
	if config.GroupKey.IsNull() {
		s.GroupKey = listOf(ctx, nil, profile.GroupKey, diags)
	}
	s.Policy, _ = overlay(ctx, config.Policy, policyState(ctx, profile.Policy, diags)).(types.Object)
	return s
}

// routeInputOf is the request body that writes the Route r back as read, without managed_by, which keeps it: the
// deprecated urgent and destination_ids are left out, and the labels in the message only when they are the Route's
// own, since Muster ignores the computed ones.
func routeInputOf(r *gen.Route) gen.RouteInput {
	destinations := nonNil(r.DestinationEntries)
	chains := nonNil(r.ChainEntries)
	in := gen.RouteInput{Name: r.Name, Description: r.Description, Matchers: nonNil(r.Matchers),
		MinimumSeverity: new(r.MinimumSeverity), GroupKey: nonNil(r.GroupKey), DestinationEntries: &destinations,
		ChainEntries: &chains, DeliverToTeams: new(r.DeliverToTeams), RunTeamChains: new(r.RunTeamChains),
		OwnMessageLabels: new(r.OwnMessageLabels), Policy: r.Policy}
	if id := owningTeamOf(r); id != nil {
		in.OwningTeamId.Set(*id)
	} else {
		in.OwningTeamId.SetNull()
	}
	if r.OwnMessageLabels {
		labels := nonNil(r.MessageLabels)
		in.MessageLabels = &labels
	}
	in.Policy.SnoozeDurationsSeconds = nonNil(in.Policy.SnoozeDurationsSeconds)
	return in
}

// owningTeamOf is the public_id of the Team that owns the Route as read, nil for none.
func owningTeamOf(r *gen.Route) *string {
	if r.OwningTeamId.IsSpecified() && !r.OwningTeamId.IsNull() {
		return new(r.OwningTeamId.MustGet())
	}
	if r.OwningTeam.IsSpecified() && !r.OwningTeam.IsNull() {
		return new(r.OwningTeam.MustGet().Id)
	}
	return nil
}

// applyTo writes the known attributes of s onto the request body in; one that is unknown keeps the body's value, the
// read's on the Default route. A null owning_team_id clears the owner.
func (s routeSettings) applyTo(ctx context.Context, in *gen.RouteInput, diags *diag.Diagnostics) {
	validateOwnerID(s.OwningTeamID, diags)
	if v := pointerOf[string](s.Description); v != nil {
		in.Description = v
	}
	if v := pointerOf[gen.MinimumSeverity](s.MinimumSeverity); v != nil {
		in.MinimumSeverity = v
	}
	if key, ok := asList[string](ctx, s.GroupKey, diags); ok {
		in.GroupKey = key
	}
	if entries, ok := asSet[routeDestinationEntryModel](ctx, s.DestinationEntries, diags); ok {
		list := make([]gen.DestinationEntry, 0, len(entries))
		for _, e := range entries {
			list = append(list, gen.DestinationEntry{DestinationId: e.DestinationID.ValueString(),
				SeverityCondition: new(gen.SeverityCondition(conditionOrAny(e.SeverityCondition)))})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].DestinationId < list[j].DestinationId })
		in.DestinationEntries = &list
	}
	if entries, ok := asSet[routeChainEntryModel](ctx, s.ChainEntries, diags); ok {
		list := make([]gen.ChainEntry, 0, len(entries))
		for _, e := range entries {
			list = append(list, gen.ChainEntry{ChainId: e.ChainID.ValueString(),
				SeverityCondition: new(gen.SeverityCondition(conditionOrAny(e.SeverityCondition)))})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ChainId < list[j].ChainId })
		in.ChainEntries = &list
	}
	if known(s.DeliverToTeams) {
		in.DeliverToTeams = new(s.DeliverToTeams.ValueBool())
	}
	if known(s.RunTeamChains) {
		in.RunTeamChains = new(s.RunTeamChains.ValueBool())
	}
	switch {
	case known(s.OwningTeamID):
		in.OwningTeamId.Set(s.OwningTeamID.ValueString())
	case s.OwningTeamID.IsNull():
		in.OwningTeamId.SetNull()
	}
	if known(s.OwnMessageLabels) {
		in.OwnMessageLabels = new(s.OwnMessageLabels.ValueBool())
	}
	if labels, ok := asList[string](ctx, s.MessageLabels, diags); ok {
		in.MessageLabels = &labels
	}
	if p, ok := asObject[routePolicyModel](ctx, s.Policy, diags); ok {
		p.applyTo(ctx, &in.Policy, diags)
	}
}

func conditionOrAny(c types.String) string {
	if known(c) && c.ValueString() != "" {
		return c.ValueString()
	}
	return conditionAny
}

// applyTo writes the known fields of the policy m onto p; a null template is Muster's built-in one.
func (m routePolicyModel) applyTo(ctx context.Context, p *gen.RoutePolicy, diags *diag.Diagnostics) {
	assignInt(m.ReopenWindowSeconds, &p.ReopenWindowSeconds)
	assignInt(m.GracePeriodSeconds, &p.GracePeriodSeconds)
	assignBool(m.UrgentRiseRemovesAck, &p.UrgentRiseRemovesAck)
	if durations, ok := asList[int64](ctx, m.SnoozeDurationsSeconds, diags); ok {
		p.SnoozeDurationsSeconds = make([]int, 0, len(durations))
		for _, d := range durations {
			p.SnoozeDurationsSeconds = append(p.SnoozeDurationsSeconds, int(d))
		}
	}
	assignInt(m.ThreadBatchingWindowSeconds, &p.ThreadBatchingWindowSeconds)
	assignInt(m.StormThreshold, &p.StormThreshold)
	if v := pointerOf[gen.Language](m.Language); v != nil {
		p.Language = *v
	}
	if t, ok := asObject[routeTemplatesModel](ctx, m.Templates, diags); ok {
		for _, pair := range []struct {
			value  types.String
			target *nullable.Nullable[string]
		}{
			{t.RootMessage, &p.Templates.RootMessage}, {t.Line, &p.Templates.Line},
			{t.AckTimeoutNotice, &p.Templates.AckTimeoutNotice},
		} {
			switch {
			case known(pair.value):
				pair.target.Set(pair.value.ValueString())
			case pair.value.IsNull():
				pair.target.SetNull()
			}
		}
	}
	if a, ok := asObject[ackTimeoutModel](ctx, m.AckTimeout, diags); ok {
		assignBool(a.Enabled, &p.AckTimeout.Enabled)
		assignInt(a.FirstIntervalSeconds, &p.AckTimeout.FirstIntervalSeconds)
	}
	if r, ok := asObject[remindersModel](ctx, m.Reminders, diags); ok {
		assignBool(r.Enabled, &p.Reminders.Enabled)
		assignInt(r.FirstIntervalSeconds, &p.Reminders.FirstIntervalSeconds)
		assignInt(r.CapSeconds, &p.Reminders.CapSeconds)
	}
	assignBool(m.AutoUnacknowledge, &p.AutoUnacknowledge)
}

// routeSettingsOf is the state of the Route r as read, with its etag: the labels in the message only when they are
// the Route's own, since the computed ones follow the Organization's settings.
func routeSettingsOf(ctx context.Context, r *gen.Route, etag string, prior routeSettings, diags *diag.Diagnostics) routeSettings {
	if etag == "" && r.Etag != nil {
		etag = *r.Etag
	}
	description := ""
	if r.Description != nil {
		description = *r.Description
	}
	destinations := make([]routeDestinationEntryModel, 0, len(r.DestinationEntries))
	for _, e := range r.DestinationEntries {
		destinations = append(destinations, routeDestinationEntryModel{DestinationID: types.StringValue(e.DestinationId),
			SeverityCondition: types.StringValue(conditionOf(e.SeverityCondition))})
	}
	chains := make([]routeChainEntryModel, 0, len(r.ChainEntries))
	for _, e := range r.ChainEntries {
		chains = append(chains, routeChainEntryModel{ChainID: types.StringValue(e.ChainId),
			SeverityCondition: types.StringValue(conditionOf(e.SeverityCondition))})
	}
	assignment := r.MessageProfile
	if r.OwnMessageLabels && assignment != nil {
		declared := declaredLayers(ctx, prior.MessageProfile, diags)
		declared.ProfileId = assignment.ProfileId
		assignment = &declared
	}
	s := routeSettings{ManagedBy: nullableStringOf(r.ManagedBy), Review: prior.Review,
		MessageProfile: assignmentState(ctx, assignment, prior.MessageProfile, diags),
		ID:             types.StringValue(r.Id), ETag: types.StringValue(etag),
		Description: types.StringValue(description), MinimumSeverity: types.StringValue(string(r.MinimumSeverity)),
		GroupKey:           listOf(ctx, nil, r.GroupKey, diags),
		DestinationEntries: setOfObjects(ctx, routeDestinationEntryType, destinations, diags),
		ChainEntries:       setOfObjects(ctx, routeChainEntryType, chains, diags),
		DeliverToTeams:     types.BoolValue(r.DeliverToTeams), RunTeamChains: types.BoolValue(r.RunTeamChains),
		OwningTeamID: stringOf(owningTeamOf(r)), OwnMessageLabels: types.BoolValue(r.OwnMessageLabels),
		MessageLabels: types.ListNull(types.StringType), Policy: policyState(ctx, r.Policy, diags)}
	if s.Review.IsUnknown() {
		s.Review = types.StringNull()
	}
	if r.OwnMessageLabels {
		s.MessageLabels = listOf(ctx, nil, r.MessageLabels, diags)
	}
	return s
}

func setOfObjects[T any](ctx context.Context, t basetypes.ObjectType, items []T, diags *diag.Diagnostics) types.Set {
	v, d := types.SetValueFrom(ctx, t, nonNil(items))
	diags.Append(d...)
	return v
}

// policyState is the policy p as the state holds it.
func policyState(ctx context.Context, p gen.RoutePolicy, diags *diag.Diagnostics) types.Object {
	durations := make([]int64, 0, len(p.SnoozeDurationsSeconds))
	for _, d := range p.SnoozeDurationsSeconds {
		durations = append(durations, int64(d))
	}
	snooze, d := types.ListValueFrom(ctx, types.Int64Type, durations)
	diags.Append(d...)
	return objectOf(ctx, routePolicyType, routePolicyModel{
		ReopenWindowSeconds:         types.Int64Value(int64(p.ReopenWindowSeconds)),
		GracePeriodSeconds:          types.Int64Value(int64(p.GracePeriodSeconds)),
		UrgentRiseRemovesAck:        types.BoolValue(p.UrgentRiseRemovesAck),
		SnoozeDurationsSeconds:      snooze,
		ThreadBatchingWindowSeconds: types.Int64Value(int64(p.ThreadBatchingWindowSeconds)),
		StormThreshold:              types.Int64Value(int64(p.StormThreshold)),
		Language:                    types.StringValue(string(p.Language)),
		Templates: objectOf(ctx, routeTemplatesType, routeTemplatesModel{
			RootMessage: nullableStringOf(p.Templates.RootMessage), Line: nullableStringOf(p.Templates.Line),
			AckTimeoutNotice: nullableStringOf(p.Templates.AckTimeoutNotice)}, diags),
		AckTimeout: objectOf(ctx, ackTimeoutType, ackTimeoutModel{Enabled: types.BoolValue(p.AckTimeout.Enabled),
			FirstIntervalSeconds: types.Int64Value(int64(p.AckTimeout.FirstIntervalSeconds))}, diags),
		Reminders: objectOf(ctx, remindersType, remindersModel{Enabled: types.BoolValue(p.Reminders.Enabled),
			FirstIntervalSeconds: types.Int64Value(int64(p.Reminders.FirstIntervalSeconds)),
			CapSeconds:           types.Int64Value(int64(p.Reminders.CapSeconds))}, diags),
		AutoUnacknowledge: types.BoolValue(p.AutoUnacknowledge),
	}, diags)
}
