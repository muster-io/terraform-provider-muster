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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// connectionCommon is the part of the model that every Connection resource shares.
type connectionCommon struct {
	ID                types.String `tfsdk:"id"`
	ETag              types.String `tfsdk:"etag"`
	Name              types.String `tfsdk:"name"`
	Limiter           types.Object `tfsdk:"limiter"`
	Proxy             types.Object `tfsdk:"proxy"`
	BotToken          types.String `tfsdk:"bot_token"`
	BotTokenWO        types.String `tfsdk:"bot_token_wo"`
	BotTokenWOVersion types.Int64  `tfsdk:"bot_token_wo_version"`
}

type limiterModel struct {
	Limit      types.Int64 `tfsdk:"limit"`
	PerSeconds types.Int64 `tfsdk:"per_seconds"`
}

var limiterType = basetypes.ObjectType{AttrTypes: map[string]attr.Type{
	"limit": types.Int64Type, "per_seconds": types.Int64Type,
}}

// connectionShared is what the request body of every Connection type carries beside the type's own fields.
type connectionShared struct {
	Name     string
	Limiter  gen.Limiter
	Proxy    gen.ProxyConfigInput
	BotToken *string
}

// connectionRead is what the read of every Connection type carries beside the type's own fields.
type connectionRead struct {
	ID          string
	Name        string
	ETag        *string
	Limiter     gen.Limiter
	Proxy       gen.ProxyConfig
	BotTokenSet bool
}

// connectionVariant is the model of the resource of one Connection type, with what the type adds to the lifecycle
// that the Connection resources share.
type connectionVariant[M any] interface {
	*M
	common() *connectionCommon
	// address is the address that Muster sends the bot token to, such as the server URL; null for a type without
	// one.
	address() types.String
	// input is the request body of the planned model, with the shared fields.
	input(ctx context.Context, shared connectionShared, c change, diags *diag.Diagnostics) gen.ConnectionInput
	// fill sets the type's own attributes from the read, its Secrets kept from the model, which a refresh that reads
	// one unset clears, and returns the shared fields of the read.
	fill(read gen.Connection, refresh bool, diags *diag.Diagnostics) connectionRead
}

// connectionKind describes the resource of one Connection type.
type connectionKind struct {
	// Type is the Connection type, which names the resource muster_<type>_connection.
	Type gen.ConnectionType
	// Title is the type as people read it, such as "Mattermost".
	Title string
	// Limiter is Muster's default limiter of the type, which a configuration that leaves limiter out takes.
	Limiter gen.Limiter
	// Secrets are the Secrets of the type beside bot_token and the proxy's password, with their descriptions.
	Secrets map[string]string
	// Validate checks the configuration of the type, beside the write-only attributes; nil checks nothing more.
	Validate func(ctx context.Context, config tfsdk.Config, diags *diag.Diagnostics)
}

// connectionSchema is the schema of a Connection resource: the shared attributes, the type's own ones and the pairs
// of its Secrets.
func connectionSchema(k connectionKind, description string, own map[string]schema.Attribute) schema.Schema {
	attributes := map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, MarkdownDescription: "The Connection's `public_id`.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"etag": ETagAttribute(),
		"name": schema.StringAttribute{Required: true, MarkdownDescription: "The Connection's name, unique in " +
			"the Organization."},
		"limiter": limiterAttribute(k.Limiter),
		"proxy":   connectionProxyAttribute(),
	}
	maps.Copy(attributes, SecretAttributes("bot_token", "The bot token, a Secret."))
	for name, d := range k.Secrets {
		maps.Copy(attributes, SecretAttributes(name, d))
	}
	maps.Copy(attributes, own)
	return schema.Schema{
		MarkdownDescription: description + " Each Secret is set in one of two ways: the sensitive attribute, which " +
			"the state keeps, or the write-only one with its version, which needs Terraform 1.11 or OpenTofu 1.11 " +
			"or later; a Secret changed outside Terraform shows no difference, and a sensitive one that Muster " +
			"reports unset is set again by the next apply. An optional attribute that the configuration leaves out " +
			"takes the default it states, so that a change made elsewhere is undone by the next apply. The " +
			"Connection's health, check results, callback address and the state Muster computes are not " +
			"attributes. Imported by its `public_id`; the id of a Connection of another type fails the import.",
		Attributes: attributes,
	}
}

func limiterAttribute(def gen.Limiter) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Computed: true,
		MarkdownDescription: fmt.Sprintf("The rate limit of the Connection's requests: `limit` requests per "+
			"`per_seconds` seconds. Left out, Muster's default for the type: %d per %d s.", def.Limit, def.PerSeconds),
		Attributes: map[string]schema.Attribute{
			"limit": schema.Int64Attribute{Required: true, MarkdownDescription: "The requests per period."},
			"per_seconds": schema.Int64Attribute{Required: true, MarkdownDescription: "The period in " +
				"seconds."},
		},
		Default: objectdefault.StaticValue(types.ObjectValueMust(limiterType.AttrTypes, map[string]attr.Value{
			"limit": types.Int64Value(int64(def.Limit)), "per_seconds": types.Int64Value(int64(def.PerSeconds)),
		})),
	}
}

// connectionProxyAttribute is the proxy of a Connection with its password. It is not computed, since
// terraform-plugin-framework refuses a computed object with a write-only attribute: left out, the Connection has no
// proxy, and a proxy set elsewhere is read into the state, which shows it as a change.
func connectionProxyAttribute() schema.SingleNestedAttribute {
	kept := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Computed: true,
			MarkdownDescription: description + " Left out, it keeps its value in Muster, which is read into the " +
				"state: Muster cannot clear it, and a disabled proxy keeps it for when it is enabled again.",
			PlanModifiers: []planmodifier.String{priorInObject{}}}
	}
	attributes := map[string]schema.Attribute{
		"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false),
			MarkdownDescription: "Whether the requests go through the proxy. Defaults to `false`."},
		"type":    OneOf(kept("The proxy's type: `http`, `https` or `socks5`."), gen.ProxyTypeValues()),
		"address": kept("The proxy's `host:port`, which the Outbound address policy checks."),
		"username": schema.StringAttribute{Optional: true, MarkdownDescription: "The proxy's username. Left out, " +
			"none."},
	}
	maps.Copy(attributes, SecretAttributes("password", "The proxy's password, a Secret. Left out both ways, the "+
		"stored password is kept."))
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: "The proxy of the Connection's requests. Left out, the Connection has none: the " +
			"proxy is disabled, without a username and a password, and a proxy enabled elsewhere shows as a change " +
			"that the next apply undoes.",
		Attributes: attributes,
	}
}

// connectionProxyInput is the proxy of a request body: the planned one, or, when the plan leaves it out, a disabled
// proxy without a username and a password.
func connectionProxyInput(ctx context.Context, planned types.Object, c change, diags *diag.Diagnostics) gen.ProxyConfigInput {
	var in gen.ProxyConfigInput
	p, ok := asObject[proxyModel](ctx, planned, diags)
	if !ok {
		in.Username.SetNull()
		in.Password.SetNull()
		return in
	}
	in.Enabled = known(p.Enabled) && p.Enabled.ValueBool()
	in.Type = pointerOf[gen.ProxyType](p.Type)
	in.Address = pointerOf[string](p.Address)
	if known(p.Username) {
		in.Username.Set(p.Username.ValueString())
	} else {
		in.Username.SetNull()
	}
	if password, send := c.secret(ctx, path.Root("proxy"), "password", diags); send {
		in.Password.Set(password)
	}
	return in
}

// defaultProxy reports whether a proxy as read is what a configuration without one writes: disabled, without a
// username and a password. Its type and address, which a disabled proxy keeps, do not count.
func defaultProxy(p gen.ProxyConfig) bool {
	username := nullableStringOf(p.Username)
	return !p.Enabled && (!known(username) || username.ValueString() == "") && !secretSet(p.PasswordStatus)
}

// connectionProxyState is the proxy of a read for the state: null while prior has none and Muster's is the default,
// and otherwise the proxy as read with the password of prior, which a refresh that reads it unset clears.
func connectionProxyState(ctx context.Context, read gen.ProxyConfig, prior types.Object, refresh bool,
	diags *diag.Diagnostics) types.Object {
	t := connectionProxyType
	p, had := asObject[proxyModel](ctx, prior, diags)
	if !had && defaultProxy(read) {
		return types.ObjectNull(t.AttrTypes)
	}
	m := proxyModel{
		Enabled: types.BoolValue(read.Enabled), Type: stringOf(read.Type), Address: stringOf(read.Address),
		Username: nullableStringOf(read.Username), Password: types.StringNull(), PasswordWO: types.StringNull(),
		PasswordWOVersion: types.Int64Null(),
	}
	if had {
		m.Password = keptSecret(p.Password, secretSet(read.PasswordStatus), refresh)
		m.PasswordWOVersion = p.PasswordWOVersion
		// Muster stores an empty username as none.
		if !known(m.Username) && known(p.Username) && p.Username.ValueString() == "" {
			m.Username = p.Username
		}
	}
	return objectOf(ctx, t, m, diags)
}

var connectionProxyType = connectionProxyAttribute().GetType().(basetypes.ObjectType)

func secretSet(s *gen.SecretStatus) bool {
	return s != nil && s.Set
}

// keptSecret is the sensitive Secret of prior for the state: null after a refresh that reads it unset, so that the
// next apply sets it again.
func keptSecret(prior types.String, set, refresh bool) types.String {
	if refresh && !set {
		return types.StringNull()
	}
	return prior
}

// urlOf is a URL as read for the state: the prior value when Muster stored it without its trailing slash.
func urlOf(read string, prior types.String) types.String {
	if known(prior) && strings.TrimRight(prior.ValueString(), "/") == strings.TrimRight(read, "/") {
		return prior
	}
	return types.StringValue(read)
}

// connectionInputOf marks the variant body managed by Terraform and wraps it in the union body: a union has no
// managed_by of its own, so RequireManagedBy takes the variant, then From<Variant> encodes it.
func connectionInputOf[V any](variant *V, from func(*gen.ConnectionInput, V) error,
	diags *diag.Diagnostics) gen.ConnectionInput {
	var body gen.ConnectionInput
	diags.Append(RequireManagedBy(variant)...)
	if diags.HasError() {
		return body
	}
	if err := from(&body, *variant); err != nil {
		diags.AddError("Cannot encode the Connection", err.Error())
	}
	return body
}

// connectionResource is the resource of one Connection type; M is its model, P the model's pointer.
type connectionResource[M any, P connectionVariant[M]] struct {
	configuredClient
	kind   connectionKind
	schema *schema.Schema
}

var (
	_ resource.ResourceWithConfigure      = (*connectionResource[mattermostConnectionModel, *mattermostConnectionModel])(nil)
	_ resource.ResourceWithImportState    = (*connectionResource[mattermostConnectionModel, *mattermostConnectionModel])(nil)
	_ resource.ResourceWithValidateConfig = (*connectionResource[mattermostConnectionModel, *mattermostConnectionModel])(nil)
)

func (r *connectionResource[M, P]) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + string(r.kind.Type) + "_connection"
}

func (r *connectionResource[M, P]) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = *r.schema
}

func (r *connectionResource[M, P]) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse) {
	paths := []path.Path{path.Root("bot_token_wo"), path.Root("proxy").AtName("password_wo")}
	for name := range r.kind.Secrets {
		paths = append(paths, path.Root(name+"_wo"))
	}
	ValidateWriteOnly(ctx, req, resp, paths...)
	if r.kind.Validate != nil {
		r.kind.Validate(ctx, req.Config, &resp.Diagnostics)
	}
}

func (r *connectionResource[M, P]) object(name types.String) Object {
	return Object{Kind: r.kind.Title + " Connection", Name: name.ValueString(), Schema: r.schema}
}

func (r *connectionResource[M, P]) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var m M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := r.body(ctx, &m, change{config: req.Config, plan: req.Plan}, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := r.client.CreateConnectionWithResponse(ctx, body)
	var conn *gen.Connection
	var etag string
	if err == nil {
		conn, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON201, connectionETag)
	}
	if err != nil {
		resp.Diagnostics.Append(r.object(P(&m).common().Name).ErrorDiagnostics(ctx, "create", err)...)
		return
	}
	r.store(ctx, &m, *conn, etag, false, &resp.State, &resp.Diagnostics)
}

func (r *connectionResource[M, P]) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m M
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	common := P(&m).common()
	conn, etag, err := r.get(ctx, common.ID.ValueString())
	if RemoveIfNotFound(ctx, err, &resp.State) {
		return
	}
	if err != nil {
		name := common.Name
		if !known(name) {
			name = common.ID
		}
		resp.Diagnostics.Append(r.object(name).ErrorDiagnostics(ctx, "read", err)...)
		return
	}
	r.store(ctx, &m, *conn, etag, true, &resp.State, &resp.Diagnostics)
}

func (r *connectionResource[M, P]) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var m, prior M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	body := r.body(ctx, &m, change{config: req.Config, plan: req.Plan, state: &req.State}, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	state := P(&prior).common()
	answer, err := r.client.UpdateConnectionWithResponse(ctx, state.ID.ValueString(),
		&gen.UpdateConnectionParams{IfMatch: state.ETag.ValueString()}, body)
	var conn *gen.Connection
	var etag string
	if err == nil {
		conn, etag, err = answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, connectionETag)
	}
	if err != nil {
		resp.Diagnostics.Append(r.object(state.Name).ErrorDiagnostics(ctx, "update", err)...)
		return
	}
	r.store(ctx, &m, *conn, etag, false, &resp.State, &resp.Diagnostics)
}

func (r *connectionResource[M, P]) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var m M
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	common := P(&m).common()
	etag := common.ETag.ValueString()
	answer, err := r.client.DeleteConnectionWithResponse(ctx, common.ID.ValueString(),
		&gen.DeleteConnectionParams{IfMatch: &etag})
	if err == nil {
		err = client.CheckResponse(answer.HTTPResponse, answer.Body)
	}
	if err != nil && !NotFound(err) {
		resp.Diagnostics.Append(r.object(common.Name).ErrorDiagnostics(ctx, "delete", err)...)
	}
}

func (r *connectionResource[M, P]) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportByID(ctx, req, resp)
}

func (r *connectionResource[M, P]) get(ctx context.Context, id string) (*gen.Connection, string, error) {
	answer, err := r.client.GetConnectionWithResponse(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return answerOf(answer.HTTPResponse, answer.Body, answer.JSON200, connectionETag)
}

// body is the request body of the planned model m.
func (r *connectionResource[M, P]) body(ctx context.Context, m *M, c change, diags *diag.Diagnostics) gen.ConnectionInput {
	common := P(m).common()
	shared := connectionShared{Name: common.Name.ValueString(), Limiter: r.kind.Limiter,
		Proxy: connectionProxyInput(ctx, common.Proxy, c, diags)}
	if l, ok := asObject[limiterModel](ctx, common.Limiter, diags); ok {
		shared.Limiter = gen.Limiter{Limit: int(l.Limit.ValueInt64()), PerSeconds: int(l.PerSeconds.ValueInt64())}
	}
	token, send := c.secret(ctx, path.Empty(), "bot_token", diags)
	if !send && c.state != nil && !c.state.Raw.IsNull() {
		var prior M
		diags.Append(c.state.Get(ctx, &prior)...)
		if addressChanged(P(m).address(), P(&prior).address()) {
			token, send = configuredSecret(ctx, path.Empty(), "bot_token", c, diags)
		}
	}
	if send {
		shared.BotToken = &token
	}
	if diags.HasError() {
		return gen.ConnectionInput{}
	}
	return P(m).input(ctx, shared, c, diags)
}

// addressChanged reports whether an update changes the address of a Connection: Muster sends a stored bot token only
// to the address it was entered for, so a new address needs the token again. The comparison is exact, since Muster
// compares a Mattermost server URL as sent; it never flaps, because urlOf keeps the prior value in the state while
// Muster's differs from it only by a trailing slash.
func addressChanged(planned, prior types.String) bool {
	return known(planned) && known(prior) && planned.ValueString() != prior.ValueString()
}

// configuredSecret is the Secret name under base that the configuration holds, whatever the version of its
// write-only attribute: the planned sensitive value, or the write-only one; false when it holds neither.
func configuredSecret(ctx context.Context, base path.Path, name string, c change, diags *diag.Diagnostics) (string,
	bool) {
	var planned, writeOnly types.String
	diags.Append(c.plan.GetAttribute(ctx, base.AtName(name), &planned)...)
	diags.Append(c.config.GetAttribute(ctx, base.AtName(name+"_wo"), &writeOnly)...)
	switch {
	case known(planned):
		return planned.ValueString(), true
	case known(writeOnly):
		return writeOnly.ValueString(), true
	}
	return "", false
}

// store writes the read conn with its etag into state over the model m, the plan of a write or the prior state of a
// refresh. A Connection of another type is an error that names its type.
func (r *connectionResource[M, P]) store(ctx context.Context, m *M, conn gen.Connection, etag string, refresh bool,
	state *tfsdk.State, diags *diag.Diagnostics) {
	common := P(m).common()
	kind, err := conn.Discriminator()
	if err != nil || kind != string(r.kind.Type) {
		diags.AddError(fmt.Sprintf("Connection %s is not a %s Connection", common.ID.ValueString(), r.kind.Title),
			fmt.Sprintf("Muster answered a Connection of the type %q. A Connection's type never changes: manage "+
				"it with muster_%s_connection.", kind, kind))
		return
	}
	read := P(m).fill(conn, refresh, diags)
	if diags.HasError() {
		return
	}
	if etag == "" && read.ETag != nil {
		etag = *read.ETag
	}
	common.ID = types.StringValue(read.ID)
	common.ETag = types.StringValue(etag)
	common.Name = types.StringValue(read.Name)
	common.Limiter = objectOf(ctx, limiterType, limiterModel{Limit: types.Int64Value(int64(read.Limiter.Limit)),
		PerSeconds: types.Int64Value(int64(read.Limiter.PerSeconds))}, diags)
	common.Proxy = connectionProxyState(ctx, read.Proxy, common.Proxy, refresh, diags)
	common.BotToken = keptSecret(common.BotToken, read.BotTokenSet, refresh)
	common.BotTokenWO = types.StringNull()
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, m)...)
}

// connectionETag is the etag of a Connection as read, for an answer without the header.
func connectionETag(c *gen.Connection) *string {
	raw, err := c.MarshalJSON()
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
