// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"maps"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// namedSecretsModel is the part of the model of an outgoing webhook with its named Secrets and its Signing secret.
type namedSecretsModel struct {
	Secrets          types.Map    `tfsdk:"secrets"`
	SecretsWO        types.Map    `tfsdk:"secrets_wo"`
	SecretsWOVersion types.Int64  `tfsdk:"secrets_wo_version"`
	SecretNames      types.Set    `tfsdk:"secret_names"`
	SigningSecret    types.String `tfsdk:"signing_secret"`
}

// secretHolder is the model of a Destination type with named Secrets: the outgoing webhook.
type secretHolder interface {
	namedSecrets() *namedSecretsModel
}

// secretsOf is the named Secrets of the model m, nil for a type without them.
func secretsOf[M any, P destinationVariant[M]](m *M) *namedSecretsModel {
	if h, ok := any(P(m)).(secretHolder); ok {
		return h.namedSecrets()
	}
	return nil
}

type webhookDestinationModel struct {
	destinationCommon
	namedSecretsModel
	Mode     types.String `tfsdk:"mode"`
	Events   types.Object `tfsdk:"events"`
	Template types.Object `tfsdk:"template"`
	Proxy    types.Object `tfsdk:"proxy"`
}

type webhookEventsModel struct {
	URL     types.String `tfsdk:"url"`
	Headers types.List   `tfsdk:"headers"`
}

type webhookTemplateModel struct {
	Create        types.Object `tfsdk:"create"`
	Update        types.Object `tfsdk:"update"`
	OpenThread    types.Object `tfsdk:"open_thread"`
	ReplyInThread types.Object `tfsdk:"reply_in_thread"`
}

type requestTemplateModel struct {
	Method  types.String `tfsdk:"method"`
	URL     types.String `tfsdk:"url"`
	Headers types.List   `tfsdk:"headers"`
	Body    types.String `tfsdk:"body"`
	Extract types.List   `tfsdk:"extract"`
}

type headerModel struct {
	Name  types.String `tfsdk:"name"`
	Value types.String `tfsdk:"value"`
}

type extractionRuleModel struct {
	Name types.String `tfsdk:"name"`
	Path types.String `tfsdk:"path"`
}

var (
	headerType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"name": types.StringType, "value": types.StringType,
	}}
	extractionRuleType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"name": types.StringType, "path": types.StringType,
	}}
	requestTemplateType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"method": types.StringType, "url": types.StringType, "headers": types.ListType{ElemType: headerType},
		"body": types.StringType, "extract": types.ListType{ElemType: extractionRuleType},
	}}
	webhookEventsType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"url": types.StringType, "headers": types.ListType{ElemType: headerType},
	}}
	webhookTemplateType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
		"create": requestTemplateType, "update": requestTemplateType, "open_thread": requestTemplateType,
		"reply_in_thread": requestTemplateType,
	}}
)

var webhookDestinationKind = destinationKind{Type: gen.DestinationTypeWebhook, Title: "outgoing webhook",
	Limiter: gen.Limiter{Limit: 5, PerSeconds: 1}, LimiterNote: "Muster's default for an outgoing webhook",
	Mentions: "An outgoing webhook takes every target and sends its Mentions as data.",
	Validate: validateWebhookDestination}

var webhookDestinationSchema = destinationSchema(webhookDestinationKind, "An outgoing webhook Destination: "+
	"Muster sends the events of the Alert Groups of its Routes as JSON to a URL (the mode `events`), sends the "+
	"requests of its request templates (the mode `template`), or both (the Destination operations, "+
	"`listDestinationSecrets`, `setDestinationSecret` and `deleteDestinationSecret`). Its named Secrets, which its "+
	"templates read as `{{ .Secrets.<name> }}`, are set in one of two ways: `secrets`, which the state keeps, or "+
	"`secrets_wo` with `secrets_wo_version`, which needs Terraform 1.11 or OpenTofu 1.11 or later. The resource is "+
	"authoritative over their names: a Secret that Muster has and the configuration does not is deleted by the "+
	"next apply, and `secret_names` shows the difference in the plan; a value changed outside Terraform shows "+
	"none. The Signing secret that Muster generates on create is `signing_secret`; its rotation is not part of "+
	"the resource: rotate it in the web UI or with `generateSigningSecret` and `retirePreviousSigningSecret`.",
	map[string]schema.Attribute{
		"mode": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "`events`, the events as JSON " +
			"to `events.url`; `template`, the requests of `template`; or `both`."}, gen.WebhookDestinationInputModeValues()),
		"events": schema.SingleNestedAttribute{
			Optional: true,
			MarkdownDescription: "The request of the mode `events`, which `events` and `both` need. Muster drops it " +
				"in the mode `template`, and the state keeps the configured one; after an import the state has none, " +
				"so such a configuration plans one update.",
			Attributes: map[string]schema.Attribute{
				"url": schema.StringAttribute{Required: true, MarkdownDescription: "The URL, a Go template that " +
					"may read the named Secrets."},
				"headers": headersAttribute(),
			},
		},
		"template": schema.SingleNestedAttribute{
			Optional: true,
			MarkdownDescription: "The request templates of the mode `template`, which `template` and `both` " +
				"need; each runs on a dry run when the Destination is saved, and one that fails it is refused at " +
				"its attribute with its line and column. Muster drops them in the mode `events`, and the state " +
				"keeps the configured ones; after an import the state has none, so such a configuration plans one " +
				"update.",
			Attributes: map[string]schema.Attribute{
				"create": requestTemplateAttribute(true, "The request that creates the Alert Group's message."),
				"update": requestTemplateAttribute(true, "The request that updates it."),
				"open_thread": requestTemplateAttribute(false, "The request that runs once before the first "+
					"Thread reply. Left out, none."),
				"reply_in_thread": requestTemplateAttribute(false, "The request of the events whose messenger "+
					"form is a Thread reply. Left out, none."),
			},
		},
		"proxy": destinationProxyAttribute(),
		"secrets": schema.MapAttribute{
			Optional: true, Sensitive: true, ElementType: types.StringType,
			MarkdownDescription: "The named Secrets by name, each a letter or an underscore followed by letters, " +
				"digits and underscores. Stored in the state and hidden in plans; a Secret that Muster no longer " +
				"has is set again by the next apply. Conflicts with `secrets_wo`.",
		},
		"secrets_wo": schema.MapAttribute{
			Optional: true, Sensitive: true, WriteOnly: true, ElementType: types.StringType,
			MarkdownDescription: "The named Secrets by name. Write-only: never stored in the plan or the state; " +
				"needs Terraform 1.11 or OpenTofu 1.11 or later. Sent on create and whenever `secrets_wo_version` " +
				"changes; a name that Muster does not have is sent whatever the version. Conflicts with `secrets`.",
		},
		"secrets_wo_version": schema.Int64Attribute{Optional: true, MarkdownDescription: "Change it to send " +
			"`secrets_wo` again."},
		"secret_names": schema.SetAttribute{
			Computed: true, ElementType: types.StringType,
			MarkdownDescription: "The names of the named Secrets that Muster has: after an apply, the names of " +
				"`secrets` or `secrets_wo`.",
		},
		"signing_secret": schema.StringAttribute{
			Computed: true, Sensitive: true,
			MarkdownDescription: "The Signing secret that Muster generated when it created the Destination, with " +
				"which it signs every request. Muster shows it once: the state keeps it, and it is null after an " +
				"import.",
			PlanModifiers: []planmodifier.String{keepPriorString{}},
		},
	})

func headersAttribute() schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Optional: true, Computed: true,
		MarkdownDescription: "The request's headers, in order. Defaults to none.",
		NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{Required: true, MarkdownDescription: "The header's name."},
			"value": schema.StringAttribute{Required: true, MarkdownDescription: "The header's value, a Go " +
				"template; a credential belongs in a named Secret, read as `{{ .Secrets.<name> }}`."},
		}},
		Default: listdefault.StaticValue(types.ListValueMust(headerType, []attr.Value{})),
	}
}

func requestTemplateAttribute(required bool, description string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Required: required, Optional: !required, MarkdownDescription: description,
		Attributes: map[string]schema.Attribute{
			"method": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "The HTTP method: `GET`, " +
				"`POST`, `PUT`, `PATCH` or `DELETE`."}, gen.RequestTemplateMethodValues()),
			"url":     schema.StringAttribute{Required: true, MarkdownDescription: "The URL, a Go template."},
			"headers": headersAttribute(),
			"body": schema.StringAttribute{Optional: true, MarkdownDescription: "The body, a Go template. Left " +
				"out, none."},
			"extract": schema.ListNestedAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "The values taken from the answer, which later requests read as " +
					"`{{ .Response.<name> }}`; only `create` and `open_thread` extract. Defaults to none.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"name": schema.StringAttribute{Required: true, MarkdownDescription: "The value's name."},
					"path": schema.StringAttribute{Required: true, MarkdownDescription: "The JSONPath into the " +
						"answer, such as `$.data.id`."},
				}},
				Default: listdefault.StaticValue(types.ListValueMust(extractionRuleType, []attr.Value{})),
			},
		},
	}
}

// destinationProxyAttribute is the proxy of an outgoing webhook, as that of a Connection.
func destinationProxyAttribute() schema.SingleNestedAttribute {
	a := connectionProxyAttribute()
	a.MarkdownDescription = "The proxy of the Destination's requests. Left out, the Destination has none: the " +
		"proxy is disabled, without a username and a password, and a proxy enabled elsewhere shows as a change " +
		"that the next apply undoes."
	return a
}

// keepPriorString keeps the prior value of an attribute that only a create sets, null included, such as a value
// that Muster shows once.
type keepPriorString struct{}

func (keepPriorString) Description(context.Context) string {
	return "keeps the value of the prior state"
}

func (m keepPriorString) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (keepPriorString) PlanModifyString(_ context.Context, req planmodifier.StringRequest,
	resp *planmodifier.StringResponse) {
	if req.State.Raw.IsNull() {
		return
	}
	resp.PlanValue = req.StateValue
}

func validateWebhookDestination(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse) {
	ValidateWriteOnly(ctx, req, resp, path.Root("secrets_wo"), path.Root("proxy").AtName("password_wo"))
	var sensitive, writeOnly types.Map
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secrets"), &sensitive)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secrets_wo"), &writeOnly)...)
	if !sensitive.IsNull() && !writeOnly.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("secrets"), "Conflicting Secret attributes",
			"Set secrets or secrets_wo, not both.")
	}
}

func newWebhookDestinationResource() resource.Resource {
	return &destinationResource[webhookDestinationModel, *webhookDestinationModel]{
		kind: webhookDestinationKind, schema: &webhookDestinationSchema}
}

func (m *webhookDestinationModel) common() *destinationCommon {
	return &m.destinationCommon
}

func (m *webhookDestinationModel) namedSecrets() *namedSecretsModel {
	return &m.namedSecretsModel
}

func (m *webhookDestinationModel) input(ctx context.Context, s destinationShared, c change,
	diags *diag.Diagnostics) gen.DestinationInput {
	in := gen.WebhookDestinationInput{Type: gen.WebhookDestinationInputTypeWebhook, Name: s.Name,
		Mode: gen.WebhookDestinationInputMode(m.Mode.ValueString()), MentionEntries: &s.MentionEntries,
		OwningTeamId: s.OwningTeamID, Limiter: s.Limiter, Proxy: connectionProxyInput(ctx, m.Proxy, c, diags)}
	if e, ok := asObject[webhookEventsModel](ctx, m.Events, diags); ok {
		in.Events = &gen.WebhookEventsConfig{Url: e.URL.ValueString(), Headers: headersInput(ctx, e.Headers, diags)}
	}
	if t, ok := asObject[webhookTemplateModel](ctx, m.Template, diags); ok {
		tc := gen.WebhookTemplateConfig{OpenThread: requestInput(ctx, t.OpenThread, diags),
			ReplyInThread: requestInput(ctx, t.ReplyInThread, diags)}
		if r := requestInput(ctx, t.Create, diags); r != nil {
			tc.Create = *r
		}
		if r := requestInput(ctx, t.Update, diags); r != nil {
			tc.Update = *r
		}
		in.Template = &tc
	}
	return destinationInputOf(&in, (*gen.DestinationInput).FromWebhookDestinationInput, diags)
}

func headersInput(ctx context.Context, l types.List, diags *diag.Diagnostics) []gen.HeaderTemplate {
	headers, _ := asList[headerModel](ctx, l, diags)
	out := make([]gen.HeaderTemplate, 0, len(headers))
	for _, h := range headers {
		out = append(out, gen.HeaderTemplate{Name: h.Name.ValueString(), Value: h.Value.ValueString()})
	}
	return out
}

// requestInput is the request template of a body, nil when the plan leaves it out.
func requestInput(ctx context.Context, o types.Object, diags *diag.Diagnostics) *gen.RequestTemplate {
	r, ok := asObject[requestTemplateModel](ctx, o, diags)
	if !ok {
		return nil
	}
	out := gen.RequestTemplate{Method: gen.RequestTemplateMethod(r.Method.ValueString()), Url: r.URL.ValueString(),
		Headers: headersInput(ctx, r.Headers, diags)}
	if known(r.Body) {
		out.Body.Set(r.Body.ValueString())
	} else {
		out.Body.SetNull()
	}
	rules, _ := asList[extractionRuleModel](ctx, r.Extract, diags)
	extract := make([]gen.ExtractionRule, 0, len(rules))
	for _, e := range rules {
		extract = append(extract, gen.ExtractionRule{Name: e.Name.ValueString(), Path: e.Path.ValueString()})
	}
	out.Extract = &extract
	return &out
}

func (m *webhookDestinationModel) fill(ctx context.Context, read gen.Destination, refresh bool,
	diags *diag.Diagnostics) destinationRead {
	w, err := read.AsWebhookDestination()
	if err != nil {
		diags.AddError("Cannot read the outgoing webhook Destination", err.Error())
		return destinationRead{}
	}
	m.Mode = types.StringValue(string(w.Mode))
	both := w.Mode == gen.WebhookDestinationModeBoth
	// Muster drops the requests of the other mode, so the configured ones stay in the state.
	switch {
	case w.Events != nil:
		m.Events = objectOf(ctx, webhookEventsType, webhookEventsModel{URL: types.StringValue(w.Events.Url),
			Headers: headersState(ctx, w.Events.Headers, diags)}, diags)
	case both || w.Mode == gen.WebhookDestinationModeEvents || m.Events.IsUnknown():
		m.Events = types.ObjectNull(webhookEventsType.AttrTypes)
	}
	switch {
	case w.Template != nil:
		m.Template = objectOf(ctx, webhookTemplateType, webhookTemplateModel{
			Create: requestState(ctx, &w.Template.Create, diags), Update: requestState(ctx, &w.Template.Update, diags),
			OpenThread:    requestState(ctx, w.Template.OpenThread, diags),
			ReplyInThread: requestState(ctx, w.Template.ReplyInThread, diags)}, diags)
	case both || w.Mode == gen.WebhookDestinationModeTemplate || m.Template.IsUnknown():
		m.Template = types.ObjectNull(webhookTemplateType.AttrTypes)
	}
	m.Proxy = connectionProxyState(ctx, w.Proxy, m.Proxy, refresh, diags)
	return destinationRead{ID: w.Id, Name: w.Name, ETag: w.Etag, MentionEntries: w.MentionEntries,
		OwningTeamID: w.OwningTeamId, Limiter: w.Limiter}
}

func headersState(ctx context.Context, headers []gen.HeaderTemplate, diags *diag.Diagnostics) types.List {
	items := make([]headerModel, 0, len(headers))
	for _, h := range headers {
		items = append(items, headerModel{Name: types.StringValue(h.Name), Value: types.StringValue(h.Value)})
	}
	return listOf(ctx, headerType, items, diags)
}

func requestState(ctx context.Context, r *gen.RequestTemplate, diags *diag.Diagnostics) types.Object {
	if r == nil {
		return types.ObjectNull(requestTemplateType.AttrTypes)
	}
	rules := []extractionRuleModel{}
	if r.Extract != nil {
		for _, e := range *r.Extract {
			rules = append(rules, extractionRuleModel{Name: types.StringValue(e.Name), Path: types.StringValue(e.Path)})
		}
	}
	return objectOf(ctx, requestTemplateType, requestTemplateModel{Method: types.StringValue(string(r.Method)),
		URL: types.StringValue(r.Url), Headers: headersState(ctx, r.Headers, diags), Body: nullableStringOf(r.Body),
		Extract: listOf(ctx, extractionRuleType, rules, diags)}, diags)
}

// planSecretNames plans secret_names as the names of the configured Secrets. A plan that changes them and nothing
// else is an update, whose etag is unknown.
func planSecretNames(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var sensitive, writeOnly types.Map
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secrets"), &sensitive)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("secrets_wo"), &writeOnly)...)
	if resp.Diagnostics.HasError() {
		return
	}
	names := types.SetUnknown(types.StringType)
	switch {
	case sensitive.IsUnknown() || writeOnly.IsUnknown():
	case !sensitive.IsNull():
		names = setOf(ctx, slices.Sorted(maps.Keys(sensitive.Elements())), &resp.Diagnostics)
	case !writeOnly.IsNull():
		names = setOf(ctx, slices.Sorted(maps.Keys(writeOnly.Elements())), &resp.Diagnostics)
	default:
		names = setOf(ctx, nil, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("secret_names"), names)...)
	if req.State.Raw.IsNull() {
		return
	}
	var prior types.Set
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("secret_names"), &prior)...)
	if !names.Equal(prior) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("etag"), types.StringUnknown())...)
	}
}

// configuredSecrets are the named Secrets that a write sends, by name, and whether they are the write-only ones.
func configuredSecrets(ctx context.Context, c change, diags *diag.Diagnostics) (map[string]string, bool) {
	var sensitive, writeOnly types.Map
	diags.Append(c.plan.GetAttribute(ctx, path.Root("secrets"), &sensitive)...)
	diags.Append(c.config.GetAttribute(ctx, path.Root("secrets_wo"), &writeOnly)...)
	out := map[string]string{}
	switch {
	case known(sensitive):
		diags.Append(sensitive.ElementsAs(ctx, &out, false)...)
	case known(writeOnly):
		diags.Append(writeOnly.ElementsAs(ctx, &out, false)...)
		return out, true
	}
	return out, false
}

// syncSecrets makes the named Secrets of the outgoing webhook id those of the change: it sets a Secret that Muster
// does not have, a sensitive one whose value changed and, on create or a new secrets_wo_version, every write-only
// one, and deletes a Secret that the configuration does not name, each write with the ETag of the Secrets as
// If-Match. The Secrets' ETag is the Destination's: one that is not expected, the ETag of the state or of the write
// of the Destination just before, means the Destination changed in Muster since, the error of C-33.FR-8, and nothing
// is written. prior is nil on create. It reports whether it wrote anything.
func syncSecrets(ctx context.Context, cl *client.Client, object Object, id, expected string, s *namedSecretsModel,
	c change, prior *namedSecretsModel, diags *diag.Diagnostics) bool {
	desired, writeOnly := configuredSecrets(ctx, c, diags)
	if diags.HasError() {
		return false
	}
	list, etag, err := listSecrets(ctx, cl, id)
	if err != nil {
		diags.Append(object.ErrorDiagnostics(ctx, "read the Secrets of", err)...)
		return false
	}
	if expected != "" && etag != expected {
		diags.Append(object.PreconditionFailed())
		return false
	}
	current := map[string]bool{}
	for _, it := range list.Items {
		current[it.Name] = it.Set
	}
	priorValues := map[string]string{}
	if prior != nil && known(prior.Secrets) {
		diags.Append(prior.Secrets.ElementsAs(ctx, &priorValues, false)...)
	}
	newVersion := prior == nil || !s.SecretsWOVersion.Equal(prior.SecretsWOVersion)
	wrote := false
	for _, name := range slices.Sorted(maps.Keys(desired)) {
		value := desired[name]
		before, had := priorValues[name]
		send := !current[name]
		if writeOnly {
			send = send || newVersion
		} else {
			send = send || prior == nil || !had || before != value
		}
		if !send {
			continue
		}
		if etag, err = secretsETag(ctx, cl, id, etag); err == nil {
			var answer *gen.SetDestinationSecretResponse
			answer, err = cl.SetDestinationSecretWithResponse(ctx, id, name,
				&gen.SetDestinationSecretParams{IfMatch: &etag}, gen.DestinationSecretInput{Value: &value})
			if err == nil {
				_, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200,
					func(*gen.DestinationSecret) *string { return nil })
			}
		}
		if err != nil {
			diags.Append(object.ErrorDiagnostics(ctx, "set the Secret "+name+" of", err)...)
			return wrote
		}
		wrote = true
	}
	for _, name := range slices.Sorted(maps.Keys(current)) {
		if _, keep := desired[name]; keep {
			continue
		}
		if etag, err = secretsETag(ctx, cl, id, etag); err == nil {
			var answer *gen.DeleteDestinationSecretResponse
			answer, err = cl.DeleteDestinationSecretWithResponse(ctx, id, name,
				&gen.DeleteDestinationSecretParams{IfMatch: &etag})
			if err == nil {
				err = client.CheckResponse(answer.HTTPResponse, answer.Body)
			}
		}
		if err != nil && !NotFound(err) {
			diags.Append(object.ErrorDiagnostics(ctx, "delete the Secret "+name+" of", err)...)
			return wrote
		}
		// The answer of a delete has no ETag: the next write reads the Secrets again.
		etag, wrote = "", true
	}
	return wrote
}

// secretsETag is etag, or, when it is empty, the ETag of the Secrets of id read again.
func secretsETag(ctx context.Context, cl *client.Client, id, etag string) (string, error) {
	if etag != "" {
		return etag, nil
	}
	_, etag, err := listSecrets(ctx, cl, id)
	return etag, err
}

func listSecrets(ctx context.Context, cl *client.Client, id string) (*gen.DestinationSecretList, string, error) {
	answer, err := cl.ListDestinationSecretsWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200,
		func(*gen.DestinationSecretList) *string { return nil })
}

// listSecretNames are the names of the Secrets that Muster has set for the outgoing webhook id.
func listSecretNames(ctx context.Context, cl *client.Client, object Object, id string,
	diags *diag.Diagnostics) ([]string, bool) {
	list, _, err := listSecrets(ctx, cl, id)
	if err != nil {
		diags.Append(object.ErrorDiagnostics(ctx, "read the Secrets of", err)...)
		return nil, false
	}
	names := []string{}
	for _, it := range list.Items {
		if it.Set {
			names = append(names, it.Name)
		}
	}
	return names, true
}

// refreshed sets the Secrets of a refresh from the names that Muster has: a sensitive Secret that Muster no longer
// has leaves the state, so that the next apply sets it again.
func (s *namedSecretsModel) refreshed(ctx context.Context, names []string, diags *diag.Diagnostics) {
	s.SecretNames = setOf(ctx, names, diags)
	s.SecretsWO = types.MapNull(types.StringType)
	if !known(s.Secrets) {
		return
	}
	values := map[string]string{}
	diags.Append(s.Secrets.ElementsAs(ctx, &values, false)...)
	kept := map[string]string{}
	for _, name := range names {
		if v, ok := values[name]; ok {
			kept[name] = v
		}
	}
	m, d := types.MapValueFrom(ctx, types.StringType, kept)
	diags.Append(d...)
	s.Secrets = m
}

// keepPrior puts back the Secrets of prior, nil on create, after a write that failed.
func (s *namedSecretsModel) keepPrior(prior *namedSecretsModel) {
	if prior == nil {
		s.Secrets, s.SecretsWOVersion = types.MapNull(types.StringType), types.Int64Null()
		return
	}
	s.Secrets, s.SecretsWOVersion = prior.Secrets, prior.SecretsWOVersion
}
