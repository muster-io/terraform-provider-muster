// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

type bridgeConnectionModel struct {
	connectionCommon
	BaseURL             types.String `tfsdk:"base_url"`
	EventDelivery       types.String `tfsdk:"event_delivery"`
	PushSecret          types.String `tfsdk:"push_secret"`
	PushSecretWO        types.String `tfsdk:"push_secret_wo"`
	PushSecretWOVersion types.Int64  `tfsdk:"push_secret_wo_version"`
}

var bridgeConnectionKind = connectionKind{Type: "bridge", Title: "Bridge",
	Limiter: gen.Limiter{Limit: 10, PerSeconds: 1},
	Secrets: map[string]string{"push_secret": "The push secret, a Secret in the Standard Webhooks form " +
		"`whsec_<base64 of the key>`, which signs the events the bridge posts in `push` event delivery: set only " +
		"with `event_delivery` `push`, which needs it; a save in `poll` clears it."},
	Validate: validatePushSecret}

// validatePushSecret refuses a push secret without the event delivery push: Muster refuses one in poll, and clears
// the stored one at every save in poll.
func validatePushSecret(ctx context.Context, config tfsdk.Config, diags *diag.Diagnostics) {
	var delivery, secret, writeOnly types.String
	diags.Append(config.GetAttribute(ctx, path.Root("event_delivery"), &delivery)...)
	diags.Append(config.GetAttribute(ctx, path.Root("push_secret"), &secret)...)
	diags.Append(config.GetAttribute(ctx, path.Root("push_secret_wo"), &writeOnly)...)
	if diags.HasError() || delivery.IsUnknown() || delivery.ValueString() == string(gen.BridgeEventDeliveryPush) {
		return
	}
	for name, v := range map[string]types.String{"push_secret": secret, "push_secret_wo": writeOnly} {
		if known(v) {
			diags.AddAttributeError(path.Root(name), "A push secret needs event_delivery push",
				fmt.Sprintf("%s is set while event_delivery is %q: Muster takes a push secret only with "+
					"event_delivery = \"push\", and event_delivery left out is poll. Set event_delivery to push, or "+
					"remove %s.", name, orDefault(delivery, string(gen.BridgeEventDeliveryPoll)), name))
		}
	}
}

func orDefault(v types.String, def string) string {
	if known(v) {
		return v.ValueString()
	}
	return def
}

var bridgeConnectionSchema = connectionSchema(bridgeConnectionKind, "A Bridge Connection: a bot of a bridge "+
	"that speaks Muster's Bridge protocol for another messenger, or a Notification gateway (the Connection "+
	"operations). Its `info` and roles, which a Connection check reads, are not attributes; the data source "+
	"`muster_connection` answers the roles.",
	map[string]schema.Attribute{
		"base_url": schema.StringAttribute{Required: true, MarkdownDescription: "The bridge's URL, with a path " +
			"prefix if it has one." + newAddressNote},
		"event_delivery": OneOf(schema.StringAttribute{Optional: true, Computed: true,
			Default: stringdefault.StaticString(string(gen.BridgeEventDeliveryPoll)),
			MarkdownDescription: "How the Connection receives events: `poll`, Muster polls the bridge, or `push`, " +
				"the bridge posts them to the Connection's callback address signed with the push secret. Defaults " +
				"to `poll`."}, gen.BridgeEventDeliveryValues()),
	})

func newBridgeConnectionResource() resource.Resource {
	return &connectionResource[bridgeConnectionModel, *bridgeConnectionModel]{
		kind: bridgeConnectionKind, schema: &bridgeConnectionSchema}
}

func (m *bridgeConnectionModel) common() *connectionCommon {
	return &m.connectionCommon
}

func (m *bridgeConnectionModel) address() types.String {
	return m.BaseURL
}

func (m *bridgeConnectionModel) input(ctx context.Context, s connectionShared, c change,
	diags *diag.Diagnostics) gen.ConnectionInput {
	in := gen.BridgeConnectionInput{Type: "bridge", Name: s.Name, Limiter: s.Limiter, Proxy: s.Proxy,
		BotToken: s.BotToken, BaseUrl: m.BaseURL.ValueString(), EventDelivery: gen.BridgeEventDeliveryPoll}
	if v := pointerOf[gen.BridgeEventDelivery](m.EventDelivery); v != nil {
		in.EventDelivery = *v
	}
	if secret, send := c.secret(ctx, path.Empty(), "push_secret", diags); send {
		in.PushSecret = &secret
	}
	return connectionInputOf(&in, (*gen.ConnectionInput).FromBridgeConnectionInput, diags)
}

func (m *bridgeConnectionModel) fill(read gen.Connection, refresh bool, diags *diag.Diagnostics) connectionRead {
	c, err := read.AsBridgeConnection()
	if err != nil {
		diags.AddError("Cannot read the Bridge Connection", err.Error())
		return connectionRead{}
	}
	m.BaseURL = urlOf(c.BaseUrl, m.BaseURL)
	m.EventDelivery = types.StringValue(string(c.EventDelivery))
	m.PushSecret = keptSecret(m.PushSecret, c.PushSecretStatus.Set, refresh)
	m.PushSecretWO = types.StringNull()
	return connectionRead{ID: c.Id, Name: c.Name, ETag: c.Etag, Limiter: c.Limiter, Proxy: c.Proxy,
		BotTokenSet: c.BotTokenStatus.Set}
}
