// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

var (
	_ resource.ResourceWithConfigure      = (*oidcSettingsResource)(nil)
	_ resource.ResourceWithImportState    = (*oidcSettingsResource)(nil)
	_ resource.ResourceWithValidateConfig = (*oidcSettingsResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*oidcSettingsResource)(nil)
)

// oidcSettingsResource is muster_oidc_settings: the OIDC settings with the Role mapping, which exist once.
type oidcSettingsResource struct {
	configuredClient
}

func newOidcSettingsResource() resource.Resource {
	return &oidcSettingsResource{}
}

type oidcSettingsModel struct {
	ETag                  types.String `tfsdk:"etag"`
	Enabled               types.Bool   `tfsdk:"enabled"`
	DisplayName           types.String `tfsdk:"display_name"`
	IssuerURL             types.String `tfsdk:"issuer_url"`
	ClientID              types.String `tfsdk:"client_id"`
	ClientSecret          types.String `tfsdk:"client_secret"`
	ClientSecretWO        types.String `tfsdk:"client_secret_wo"`
	ClientSecretWOVersion types.Int64  `tfsdk:"client_secret_wo_version"`
	ClientSecretExpiresOn types.String `tfsdk:"client_secret_expires_on"`
	Scopes                types.List   `tfsdk:"scopes"`
	GroupsClaim           types.String `tfsdk:"groups_claim"`
	GroupMappings         types.List   `tfsdk:"group_mappings"`
	UnmatchedRole         types.String `tfsdk:"unmatched_role"`
	SyncRole              types.Bool   `tfsdk:"sync_role"`
	SkipTOTPWithIDPMFA    types.Bool   `tfsdk:"skip_totp_with_idp_mfa"`
	Proxy                 types.Object `tfsdk:"proxy"`
}

type groupMappingModel struct {
	Claim types.String `tfsdk:"claim"`
	Group types.String `tfsdk:"group"`
	Role  types.String `tfsdk:"role"`
}

type proxyModel struct {
	Enabled           types.Bool   `tfsdk:"enabled"`
	Type              types.String `tfsdk:"type"`
	Address           types.String `tfsdk:"address"`
	Username          types.String `tfsdk:"username"`
	Password          types.String `tfsdk:"password"`
	PasswordWO        types.String `tfsdk:"password_wo"`
	PasswordWOVersion types.Int64  `tfsdk:"password_wo_version"`
}

// proxyAttribute is the proxy of an outbound client with its password. It is not computed, since terraform-plugin-
// framework refuses a computed object with a write-only attribute: left out, it keeps Muster's proxy and is not read
// into the state.
func proxyAttribute(description string) schema.SingleNestedAttribute {
	kept := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: description + keptNote,
			PlanModifiers: []planmodifier.String{priorInObject{}}}
	}
	attributes := map[string]schema.Attribute{
		"enabled": schema.BoolAttribute{Optional: true, Computed: true,
			MarkdownDescription: "Whether the requests go through the proxy." + keptNote,
			PlanModifiers:       []planmodifier.Bool{priorInObject{}}},
		"type":     OneOf(kept("The proxy's type: `http`, `https` or `socks5`."), gen.ProxyTypeValues()),
		"address":  kept("The proxy's `host:port`, which the Outbound address policy checks."),
		"username": kept("The proxy's username."),
	}
	maps.Copy(attributes, SecretAttributes("password", "The proxy's password, a Secret."))
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: description + " Left out, the proxy keeps its settings in Muster and is not read into " +
			"the state; set, the attributes it leaves out keep their values in Muster.",
		Attributes: attributes,
	}
}

// priorInObject is UseStateForUnknown for an attribute of a nested object that is not computed, such as a proxy: it
// keeps the prior value only when the prior state has the object. An object that the state did not have, left out
// or imported, has null attributes there although Muster has values, which are known only after apply.
type priorInObject struct{}

func (priorInObject) Description(context.Context) string {
	return "keeps the prior value while the prior state has the object"
}

func (m priorInObject) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (priorInObject) prior(ctx context.Context, state tfsdk.State, p path.Path, planned attr.Value,
	configured attr.Value, diags *diag.Diagnostics) bool {
	if state.Raw.IsNull() || !planned.IsUnknown() || configured.IsUnknown() {
		return false
	}
	var parent types.Object
	diags.Append(state.GetAttribute(ctx, p.ParentPath(), &parent)...)
	return !diags.HasError() && !parent.IsNull()
}

func (m priorInObject) PlanModifyString(ctx context.Context, req planmodifier.StringRequest,
	resp *planmodifier.StringResponse) {
	if m.prior(ctx, req.State, req.Path, req.PlanValue, req.ConfigValue, &resp.Diagnostics) {
		resp.PlanValue = req.StateValue
	}
}

func (m priorInObject) PlanModifyBool(ctx context.Context, req planmodifier.BoolRequest,
	resp *planmodifier.BoolResponse) {
	if m.prior(ctx, req.State, req.Path, req.PlanValue, req.ConfigValue, &resp.Diagnostics) {
		resp.PlanValue = req.StateValue
	}
}

var oidcSettingsSchema = withSecret(schema.Schema{
	MarkdownDescription: "The OIDC settings with the Role mapping (`getOidcSettings`, `updateOidcSettings`). They " +
		"exist once: creating the resource adopts them and writes the attributes of the configuration onto them, " +
		"each attribute that the configuration leaves out keeping its value in Muster; destroying the resource " +
		"changes none of them and only clears their `managed_by` mark. Any import id imports them. The identity " +
		"provider entries of Teams belong to `muster_team`.",
	Attributes: map[string]schema.Attribute{
		"etag":    ETagAttribute(),
		"enabled": keptBool("Whether people may sign in through OIDC."),
		"display_name": keptString("The name on the button \"Sign in with {display_name}\". Muster defaults it to " +
			"the host of the issuer URL, and an empty value returns to that default."),
		"issuer_url": keptString("The issuer URL of the identity provider."),
		"client_id":  keptString("The client ID at the identity provider."),
		"client_secret_expires_on": keptString("The expiry date of the client secret, `YYYY-MM-DD`; the OIDC " +
			"settings warn ahead of it."),
		"scopes": keptStringList("The scopes requested at sign-in and linking; Muster always adds `openid`, and " +
			"`offline_access` where the identity provider offers it."),
		"groups_claim": keptString("The claim that an entry of the Role mapping reads when it names none."),
		"group_mappings": keptList("The Role mapping, in order. When its entries map a person to several Roles, "+
			"the highest wins.", map[string]schema.Attribute{
			"claim": schema.StringAttribute{Optional: true, MarkdownDescription: "The claim the entry reads, by " +
				"its exact name, from the ID token and then from userinfo. Left out, `groups_claim`."},
			"group": schema.StringAttribute{Required: true, MarkdownDescription: "A value of the claim, matched " +
				"exactly, or a subtree `a/b/*`, which matches `a/b` and every group below it."},
			"role": OneOf(schema.StringAttribute{Required: true, MarkdownDescription: "The Role the entry maps " +
				"to: `admin`, `responder` or `viewer`."}, gen.RoleNameValues()),
		}),
		"unmatched_role": OneOf(keptString("The Role of a person whom no entry matches: `none`, which refuses "+
			"the sign-in, `viewer` or `responder`."), gen.OidcUnmatchedRoleValues()),
		"sync_role": keptBool("Whether the identity provider decides the Role at every sign-in; when false, the " +
			"Role mapping applies only when the user is created."),
		"skip_totp_with_idp_mfa": keptBool("Whether a sign-in with multi-factor authentication at the identity " +
			"provider skips Muster's TOTP."),
		"proxy": proxyAttribute("The proxy of the requests to the identity provider."),
	},
}, "client_secret", "The client secret at the identity provider, a Secret.")

// withSecret adds the attributes of the Secret name at the root of sch.
func withSecret(sch schema.Schema, name, description string) schema.Schema {
	maps.Copy(sch.Attributes, SecretAttributes(name, description))
	return sch
}

func (r *oidcSettingsResource) Metadata(_ context.Context, req resource.MetadataRequest,
	resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oidc_settings"
}

func (r *oidcSettingsResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = oidcSettingsSchema
}

func (r *oidcSettingsResource) singleton(name types.String) Singleton[gen.OidcSettings, gen.OidcSettingsInput] {
	etagOf := func(s *gen.OidcSettings) *string { return s.Etag }
	return Singleton[gen.OidcSettings, gen.OidcSettingsInput]{
		Object: Object{Kind: "OIDC settings", Name: name.ValueString(), Schema: &oidcSettingsSchema},
		NameOf: func(s *gen.OidcSettings) string { return s.IssuerUrl },
		Get: func(ctx context.Context) (*gen.OidcSettings, string, error) {
			resp, err := r.client.GetOidcSettingsWithResponse(ctx)
			if err != nil {
				return nil, "", err
			}
			return answerOf(resp.HTTPResponse, resp.Body, resp.JSON200, etagOf)
		},
		Put: func(ctx context.Context, etag string, body gen.OidcSettingsInput) (*gen.OidcSettings, string, error) {
			resp, err := r.client.UpdateOidcSettingsWithResponse(ctx, &gen.UpdateOidcSettingsParams{IfMatch: etag},
				body)
			if err != nil {
				return nil, "", err
			}
			return answerOf(resp.HTTPResponse, resp.Body, resp.JSON200, etagOf)
		},
		Input: oidcInputOf,
	}
}

func (r *oidcSettingsResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse) {
	ValidateWriteOnly(ctx, req, resp, path.Root("client_secret_wo"), path.Root("proxy").AtName("password_wo"))
	var expires types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("client_secret_expires_on"), &expires)...)
	if known(expires) {
		if _, err := time.Parse(time.DateOnly, expires.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("client_secret_expires_on"), "Invalid date",
				fmt.Sprintf("%q is not a date YYYY-MM-DD.", expires.ValueString()))
		}
	}
}

func (r *oidcSettingsResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse) {
	KeepPlanUnchanged(ctx, req, resp)
}

func (r *oidcSettingsResource) Create(ctx context.Context, req resource.CreateRequest,
	resp *resource.CreateResponse) {
	var plan oidcSettingsModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	r.write(ctx, plan, change{config: req.Config, plan: req.Plan}, "", &resp.State, &resp.Diagnostics)
}

func (r *oidcSettingsResource) Update(ctx context.Context, req resource.UpdateRequest,
	resp *resource.UpdateResponse) {
	var plan, state oidcSettingsModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	r.write(ctx, plan, change{config: req.Config, plan: req.Plan, state: &req.State}, state.ETag.ValueString(),
		&resp.State, &resp.Diagnostics)
}

func (r *oidcSettingsResource) write(ctx context.Context, plan oidcSettingsModel, c change, etag string,
	state *tfsdk.State, diags *diag.Diagnostics) {
	written, writtenETag, d := r.singleton(plan.IssuerURL).Write(ctx, etag, func(body *gen.OidcSettingsInput) diag.Diagnostics {
		return plan.applyTo(ctx, body, c)
	})
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	m, d := oidcStateOf(ctx, written, writtenETag, plan, false)
	diags.Append(d...)
	diags.Append(state.Set(ctx, m)...)
}

func (r *oidcSettingsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior oidcSettingsModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	read, etag, found, d := r.singleton(prior.IssuerURL).Read(ctx, &resp.State)
	resp.Diagnostics.Append(d...)
	if !found || resp.Diagnostics.HasError() {
		return
	}
	m, d := oidcStateOf(ctx, read, etag, prior, true)
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *oidcSettingsResource) Delete(ctx context.Context, req resource.DeleteRequest,
	resp *resource.DeleteResponse) {
	var state oidcSettingsModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.ready(&resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(r.singleton(state.IssuerURL).Release(ctx, state.ETag.ValueString())...)
}

func (r *oidcSettingsResource) ImportState(ctx context.Context, req resource.ImportStateRequest,
	resp *resource.ImportStateResponse) {
	ImportSingleton(ctx, req, resp)
}

// oidcInputOf is the request body that writes the settings back as read: the Secrets and the expiry date are left
// out, which keeps them.
func oidcInputOf(s *gen.OidcSettings) gen.OidcSettingsInput {
	return gen.OidcSettingsInput{
		Enabled: s.Enabled, DisplayName: s.DisplayName, IssuerUrl: s.IssuerUrl, ClientId: s.ClientId,
		Scopes: s.Scopes, GroupsClaim: s.GroupsClaim, GroupMappings: nonNil(s.GroupMappings),
		UnmatchedRole: s.UnmatchedRole, SyncRole: s.SyncRole, SkipTotpWithIdpMfa: s.SkipTotpWithIdpMfa,
		Proxy: proxyInputOf(s.Proxy),
	}
}

func (m oidcSettingsModel) applyTo(ctx context.Context, in *gen.OidcSettingsInput, c change) diag.Diagnostics {
	var diags diag.Diagnostics
	assignBool(m.Enabled, &in.Enabled)
	if v := pointerOf[string](m.DisplayName); v != nil {
		in.DisplayName = v
	}
	assignString(m.IssuerURL, &in.IssuerUrl)
	assignString(m.ClientID, &in.ClientId)
	if secret, send := c.secret(ctx, path.Empty(), "client_secret", &diags); send {
		in.ClientSecret = &secret
	}
	if known(m.ClientSecretExpiresOn) {
		d, err := time.Parse(time.DateOnly, m.ClientSecretExpiresOn.ValueString())
		if err != nil {
			diags.AddAttributeError(path.Root("client_secret_expires_on"), "Invalid date",
				fmt.Sprintf("%q is not a date YYYY-MM-DD.", m.ClientSecretExpiresOn.ValueString()))
		} else {
			in.ClientSecretExpiresOn.Set(openapi_types.Date{Time: d})
		}
	}
	if scopes, ok := asList[string](ctx, m.Scopes, &diags); ok {
		in.Scopes = &scopes
	}
	assignString(m.GroupsClaim, &in.GroupsClaim)
	if mappings, ok := asList[groupMappingModel](ctx, m.GroupMappings, &diags); ok {
		in.GroupMappings = make([]gen.OidcGroupMapping, 0, len(mappings))
		for _, g := range mappings {
			in.GroupMappings = append(in.GroupMappings, gen.OidcGroupMapping{Claim: pointerOf[string](g.Claim),
				Group: g.Group.ValueString(), Role: gen.RoleName(g.Role.ValueString())})
		}
	}
	if v := pointerOf[gen.OidcUnmatchedRole](m.UnmatchedRole); v != nil {
		in.UnmatchedRole = *v
	}
	assignBool(m.SyncRole, &in.SyncRole)
	assignBool(m.SkipTOTPWithIDPMFA, &in.SkipTotpWithIdpMfa)
	applyProxy(ctx, path.Root("proxy"), m.Proxy, c, &in.Proxy, &diags)
	return diags
}

// oidcStateOf is the state of the settings as read. The Secrets come from prior, the plan or the prior state; a
// refresh that reads a Secret unset clears it, so that the next apply sets it again.
func oidcStateOf(ctx context.Context, read *gen.OidcSettings, etag string, prior oidcSettingsModel,
	refresh bool) (oidcSettingsModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	m := oidcSettingsModel{
		ETag: types.StringValue(etag), Enabled: types.BoolValue(read.Enabled), DisplayName: stringOf(read.DisplayName),
		IssuerURL: types.StringValue(read.IssuerUrl), ClientID: types.StringValue(read.ClientId),
		ClientSecret: prior.ClientSecret, ClientSecretWO: types.StringNull(),
		ClientSecretWOVersion: prior.ClientSecretWOVersion, ClientSecretExpiresOn: dateOf(read.ClientSecretExpiresOn),
		GroupsClaim: types.StringValue(read.GroupsClaim), UnmatchedRole: types.StringValue(string(read.UnmatchedRole)),
		SyncRole: types.BoolValue(read.SyncRole), SkipTOTPWithIDPMFA: types.BoolValue(read.SkipTotpWithIdpMfa),
	}
	// A read leaves out the display name while the default applies, which an empty one asks for.
	if read.DisplayName == nil && known(prior.DisplayName) && prior.DisplayName.ValueString() == "" {
		m.DisplayName = types.StringValue("")
	}
	if refresh && !read.ClientSecretStatus.Set {
		m.ClientSecret = types.StringNull()
	}
	var scopes []string
	if read.Scopes != nil {
		scopes = *read.Scopes
	}
	m.Scopes = listOf(ctx, nil, scopes, &diags)
	mappings := make([]groupMappingModel, 0, len(read.GroupMappings))
	for _, g := range read.GroupMappings {
		mappings = append(mappings, groupMappingModel{Claim: optionalStringOf(g.Claim),
			Group: types.StringValue(g.Group), Role: types.StringValue(string(g.Role))})
	}
	m.GroupMappings = listOf(ctx, nestedType(ctx, oidcSettingsSchema, path.Root("group_mappings")), mappings, &diags)
	m.Proxy = proxyStateOf(ctx, nestedType(ctx, oidcSettingsSchema, path.Root("proxy")), read.Proxy, prior.Proxy,
		refresh, &diags)
	return m, diags
}

// proxyInputOf is the proxy of a request body that keeps the proxy as read, its password included.
func proxyInputOf(p gen.ProxyConfig) gen.ProxyConfigInput {
	in := gen.ProxyConfigInput{Enabled: p.Enabled, Type: p.Type, Address: p.Address}
	if p.Username.IsSpecified() && !p.Username.IsNull() {
		in.Username.Set(p.Username.MustGet())
	}
	return in
}

// applyProxy writes the planned proxy, whose attributes are at base, onto in; a proxy that the plan leaves out keeps
// Muster's.
func applyProxy(ctx context.Context, base path.Path, planned types.Object, c change, in *gen.ProxyConfigInput,
	diags *diag.Diagnostics) {
	p, ok := asObject[proxyModel](ctx, planned, diags)
	if !ok {
		return
	}
	assignBool(p.Enabled, &in.Enabled)
	if v := pointerOf[gen.ProxyType](p.Type); v != nil {
		in.Type = v
	}
	if v := pointerOf[string](p.Address); v != nil {
		in.Address = v
	}
	if known(p.Username) {
		in.Username.Set(p.Username.ValueString())
	}
	if password, send := c.secret(ctx, base, "password", diags); send {
		in.Password.Set(password)
	}
}

// proxyStateOf is the proxy of a read for the state: null while prior has none, and with the password of prior, which
// a refresh that reads it unset clears.
func proxyStateOf(ctx context.Context, t basetypes.ObjectType, read gen.ProxyConfig, prior types.Object,
	refresh bool, diags *diag.Diagnostics) types.Object {
	p, ok := asObject[proxyModel](ctx, prior, diags)
	if !ok {
		return types.ObjectNull(t.AttrTypes)
	}
	m := proxyModel{
		Enabled: types.BoolValue(read.Enabled), Type: stringOf(read.Type), Address: stringOf(read.Address),
		Username: nullableStringOf(read.Username), Password: p.Password, PasswordWO: types.StringNull(),
		PasswordWOVersion: p.PasswordWOVersion,
	}
	if refresh && (read.PasswordStatus == nil || !read.PasswordStatus.Set) {
		m.Password = types.StringNull()
	}
	return objectOf(ctx, t, m, diags)
}

func optionalStringOf(s *string) types.String {
	if s == nil || *s == "" {
		return types.StringNull()
	}
	return types.StringValue(*s)
}

func nullableStringOf(n nullable.Nullable[string]) types.String {
	if !n.IsSpecified() || n.IsNull() {
		return types.StringNull()
	}
	return types.StringValue(n.MustGet())
}

func dateOf(n nullable.Nullable[openapi_types.Date]) types.String {
	if !n.IsSpecified() || n.IsNull() {
		return types.StringNull()
	}
	return types.StringValue(n.MustGet().Format(time.DateOnly))
}
