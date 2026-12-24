# The whole configuration of a Muster installation in one file: every resource and data source of the provider. It
# runs against `muster dev`, whose fake messengers listen on 127.0.0.1 and accept the published test tokens below;
# with MUSTER_ENDPOINT and MUSTER_TOKEN set (a Service account token with the Admin Role):
#
#   terraform init && terraform apply
#
# In an installation of your own, the addresses are those of your messengers and the tokens come from a secret store.

terraform {
  required_providers {
    muster = {
      source = "muster-io/muster"
    }
  }
}

# The endpoint and the token come from MUSTER_ENDPOINT and MUSTER_TOKEN.
provider "muster" {}

# Routes made outside this configuration, such as in the web UI, which the Route order keeps after its own: a Route
# missing from the order makes the apply fail with an error that names it.
variable "other_route_ids" {
  type    = list(string)
  default = []
}

# The published bot tokens of the second bots of muster dev's fake servers.
variable "mattermost_bot_token" {
  type      = string
  sensitive = true
  default   = "muster-dev-mattermost-token-b"
}

variable "telegram_bot_token" {
  type      = string
  sensitive = true
  default   = "234567:dev-telegram-token-b"
}

variable "bridge_bot_token" {
  type      = string
  sensitive = true
  default   = "muster-dev-bridge-token-b"
}

variable "slack_bot_token" {
  type      = string
  sensitive = true
  default   = "xoxb-muster-dev-slack-token-b"
}

variable "slack_app_token" {
  type      = string
  sensitive = true
  default   = "xapp-muster-dev-slack-token-b"
}

# The objects that exist once: the provider adopts them and writes only what the configuration sets, and a destroy
# leaves them with their settings, clearing only their managed_by mark.

resource "muster_organization" "this" {
  name = "Example Org"

  # The default Notification rules of every User whose rules are "As in the Organization".
  notification_rules = {
    normal    = [{ kind = "mention" }]
    important = [{ kind = "mention" }, { kind = "wait", wait_seconds = 300 }, { kind = "mention" }]
  }
}

resource "muster_outbound_policy" "this" {
  # Left out, the policy and the allowed networks keep their values, which allow muster dev's fakes on loopback.
  denied = ["*.untrusted.example.org"]
}

resource "muster_oidc_settings" "this" {
  display_name = "Example Org SSO"
  group_mappings = [
    { group = "muster-admins", role = "admin" },
    { group = "oncall", role = "responder" },
  ]
}

# Alertmanager sends to an Integration with its token; the snippet is the receiver for alertmanager.yml.

resource "muster_integration" "alertmanager" {
  name          = "alertmanager-prod"
  description   = "The Alertmanager pair of production"
  static_labels = { env = "prod" }
}

resource "muster_integration_token" "alertmanager" {
  integration_id = muster_integration.alertmanager.id
  name           = "prod"
}

output "alertmanager_receiver" {
  value     = muster_integration_token.alertmanager.alertmanager_snippet
  sensitive = true
}

# One Connection of each type. The Mattermost bot token is write-only, never stored in the state (Terraform 1.11 or
# OpenTofu 1.11 or later); the other tokens are sensitive attributes, which the state keeps.

resource "muster_mattermost_connection" "chat" {
  name                 = "Mattermost"
  server_url           = "http://127.0.0.1:18066"
  bot_token_wo         = var.mattermost_bot_token
  bot_token_wo_version = 1
}

resource "muster_telegram_connection" "bot" {
  name             = "Telegram"
  bot_api_base_url = "http://127.0.0.1:18081"
  bot_token        = var.telegram_bot_token
}

resource "muster_bridge_connection" "bridge" {
  name      = "Zulip bridge"
  base_url  = "http://127.0.0.1:18094"
  bot_token = var.bridge_bot_token
}

resource "muster_slack_connection" "workspace" {
  name      = "Slack"
  bot_token = var.slack_bot_token
  app_token = var.slack_app_token
}

# A Notification gateway that Terraform does not manage, found by its name.
data "muster_connection" "gateway" {
  name = "Example Gateway"
}

# The people of the Teams are Users of Muster, found by their login or email.
data "muster_user" "admin" {
  email = "admin@example.org"
}

# Two Teams with their people, Destinations and Escalation chains.

resource "muster_team" "payments" {
  name        = "Payments"
  slug        = "payments"
  description = "Checkout and billing"
}

resource "muster_team" "search" {
  name     = "Search"
  slug     = "search"
  matchers = [{ label = "service", op = "=~", value = "search-.*" }]
}

resource "muster_team_member" "payments_admin" {
  team_id = muster_team.payments.id
  user_id = data.muster_user.admin.id
}

resource "muster_team_member" "search_admin" {
  team_id = muster_team.search.id
  user_id = data.muster_user.admin.id
}

# A Team found by its slug, such as one that another configuration manages; here the Team above.
data "muster_team" "search" {
  slug = muster_team.search.slug
}

resource "muster_schedule" "payments" {
  team_id    = muster_team.payments.id
  name       = "Primary"
  time_zone  = "Europe/Berlin"
  depends_on = [muster_team_member.payments_admin]
  rotation_layers = [{
    name          = "Weekly"
    user_ids      = [data.muster_user.admin.id]
    shift_length  = "week"
    handover_time = "10:00"
    handover_day  = "monday"
    start_date    = "2026-11-23"
  }]
}

resource "muster_mattermost_destination" "payments" {
  name           = "payments-critical"
  connection_id  = muster_mattermost_connection.chat.id
  team_id        = "team-dev"
  channel_id     = "ch-alerts"
  owning_team_id = muster_team.payments.id

  # The entry that Muster adds when the Destination becomes one of the Team's: written here, it is no change.
  mention_entries = [{ target = { kind = "team", team_id = muster_team.payments.id } }]
}

resource "muster_telegram_destination" "search" {
  name           = "search-alerts"
  connection_id  = muster_telegram_connection.bot.id
  channel_id     = "@muster_alerts"
  owning_team_id = muster_team.search.id
}

resource "muster_bridge_destination" "notices" {
  name          = "notices"
  connection_id = muster_bridge_connection.bridge.id
  channel_id    = "ch-alerts"
}

resource "muster_slack_destination" "alerts" {
  name          = "alerts"
  connection_id = muster_slack_connection.workspace.id
  channel_id    = "C0FAKEALERTS"
}

resource "muster_webhook_destination" "events" {
  name   = "incident-events"
  mode   = "events"
  events = { url = "https://hooks.example.org/muster/events" }
}

resource "muster_escalation_chain" "payments" {
  name           = "Payments"
  owning_team_id = muster_team.payments.id
  steps = [
    { kind = "page_on_call", schedule_id = muster_schedule.payments.id },
    { kind = "wait", wait_seconds = 600 },
    { kind = "page_people", user_ids = [data.muster_user.admin.id], importance = "important" },
    { kind = "call", call_target = "people", user_ids = [data.muster_user.admin.id], gateway_id = data.muster_connection.gateway.id },
    { kind = "repeat", repeat_from = 1, repeat_times = 2 },
  ]
}

resource "muster_escalation_chain" "search" {
  name           = "Search"
  owning_team_id = muster_team.search.id
  steps = [
    { kind = "page_team", team_id = data.muster_team.search.id },
    { kind = "webhook", destination_id = muster_webhook_destination.events.id },
  ]
}

# A Team's Destinations and chains are resources of their own, since the Destinations and chains name their owning
# Team: one resource of the Team that named them would make a cycle.

resource "muster_team_destinations" "payments" {
  team_id = muster_team.payments.id
  entries = [{ destination_id = muster_mattermost_destination.payments.id, severity_condition = "critical" }]
}

resource "muster_team_destinations" "search" {
  team_id = muster_team.search.id
  entries = [{ destination_id = muster_telegram_destination.search.id }]
}

resource "muster_team_escalation_chains" "payments" {
  team_id = muster_team.payments.id
  entries = [{ chain_id = muster_escalation_chain.payments.id, severity_condition = "critical" }]
}

resource "muster_team_escalation_chains" "search" {
  team_id = muster_team.search.id
  entries = [{ chain_id = muster_escalation_chain.search.id }]
}

# A Lookup table and a Link rule whose links read it.

resource "muster_lookup_table" "datasources" {
  name    = "datasources"
  columns = ["datasource_uid"]
  entries = [
    { key = "prod", values = { datasource_uid = "prometheus-prod" } },
    { key = "stage", values = { datasource_uid = "prometheus-stage" } },
  ]
}

resource "muster_link_rule" "metrics" {
  name         = "Metrics"
  scope        = { type = "alert_group" }
  url_template = "https://grafana.example.org/explore?ds={{ lookup \"${muster_lookup_table.datasources.name}\" .Labels.env \"datasource_uid\" }}"
}

# Profiles require a server with active Message profiles. Keep the Organization
# in place while reviewing and destroying the custom profile.
data "muster_message_profile_builtin" "compact" {
  system_key = "compact"
}

resource "muster_message_profile" "operations" {
  depends_on = [muster_organization.this]

  name = "Operations"
  document = {
    blocks = [
      { id = "MB000000000001", kind = "heading", settings = jsonencode({ show_number = true }) },
      { id = "MB000000000002", kind = "alerts", settings = jsonencode({ format = "b", limit = 5 }) }
    ]
    profile_channels = {
      telegram = {
        changes = [{ id = "MB000000000002", settings = jsonencode({ limit = 2 }) }]
      }
    }
    thread = jsonencode({ limit = 3 })
  }
}

# Two Routes, the Default route and their order.

resource "muster_route" "payments" {
  name                = "Payments"
  matchers            = [{ label = "team", op = "=", value = "payments" }]
  minimum_severity    = "warning"
  group_key           = ["alertname", "cluster"]
  destination_entries = [{ destination_id = muster_slack_destination.alerts.id, severity_condition = "critical" }]
  chain_entries       = [{ chain_id = muster_escalation_chain.payments.id, severity_condition = "critical" }]
  deliver_to_teams    = true
  owning_team_id      = muster_team.payments.id
  message_profile     = { profile_id = data.muster_message_profile_builtin.compact.id }

  # The policy fields left out take the values of the profile: Ack timeouts and Reminders on.
  profile = "paging"
  policy = {
    reopen_window_seconds = 1800
    templates = {
      root_message = "{{ .AlertGroup.Summary }}\n{{ range .Alerts.Firing }}- {{ .Labels.instance }}\n{{ end }}"
    }
  }
}

resource "muster_route" "notices" {
  name                = "Notices"
  matchers            = [{ label = "severity", op = "=", value = "info" }]
  destination_entries = [{ destination_id = muster_bridge_destination.notices.id }]
  own_message_labels  = true
  message_labels      = ["service", "namespace"]
}

resource "muster_default_route" "this" {
  destination_entries = [{ destination_id = muster_bridge_destination.notices.id }]
  deliver_to_teams    = true
}

resource "muster_route_order" "this" {
  route_ids = concat([muster_route.payments.id, muster_route.notices.id], var.other_route_ids)
}
