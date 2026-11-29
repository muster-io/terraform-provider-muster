---
page_title: "Secrets"
description: |-
  The two ways of setting a Secret, a sensitive attribute or a write-only one with Terraform 1.11 or OpenTofu 1.11, what an older CLI answers, and every Secret and every value that Muster shows once, by resource.
---

# Secrets

A Secret is a setting that Muster stores encrypted and never shows again once it is saved, such as a bot token, a
proxy's password or a named Secret of an outgoing webhook. Muster's API never returns a Secret's value: it answers only
whether it is set and when it changed. Every Secret of the provider can be set in one of two ways, and a configuration
sets at most one of them for each Secret; setting both fails validation with "Set … or …, not both".

## The sensitive attribute: `<name>`

```terraform
resource "muster_telegram_connection" "bot" {
  name      = "Telegram"
  bot_token = var.telegram_bot_token
}

variable "telegram_bot_token" {
  type      = string
  sensitive = true
}
```

- The value is stored in the state and hidden in plans and outputs. A state holds it in plain text: keep the state in
  a backend that encrypts it and limits who may read it.
- A new value in the configuration shows as a change in the plan, and the apply sends it.
- A Secret that Muster reports as not set, because it was cleared in the web UI or through the API, shows as a change
  in the next plan, and the apply sets it again.
- It works on every Terraform and OpenTofu version the provider supports.

## The write-only attribute: `<name>_wo` with `<name>_wo_version`

```terraform
resource "muster_mattermost_connection" "chat" {
  name                 = "Mattermost"
  server_url           = "https://mattermost.example.org"
  bot_token_wo         = var.mattermost_bot_token
  bot_token_wo_version = 1
}

variable "mattermost_bot_token" {
  type      = string
  sensitive = true
  ephemeral = true
}
```

- The value is never stored in the plan or the state. It may come from an ephemeral variable, as above, or from an
  ephemeral resource that reads a secret store.
- Since Terraform keeps nothing to compare it with, the provider sends it when it creates the object and whenever
  `<name>_wo_version` changes. After a rotation, change the version, for example from `1` to `2`, and apply; an apply
  that leaves the version as it is sends nothing, even when the value changed.
- It needs Terraform 1.11 or OpenTofu 1.11 or later, the first versions with write-only attributes.

### On an older CLI

Terraform 1.10, OpenTofu 1.10 and older have no write-only attributes. On them, a configuration that sets a `*_wo`
attribute fails validation, before anything is sent:

```text
Error: Write-only attribute needs Terraform 1.11 or OpenTofu 1.11

bot_token_wo is write-only, which needs Terraform 1.11 or OpenTofu 1.11 or later. Upgrade the CLI, or set the Secret
with bot_token, which is stored in the state.
```

The sensitive attributes keep working there. On Terraform 1.10 and OpenTofu 1.10 the tests check that `*_wo` is
refused and that the sensitive form applies, for the Mattermost Connection, the outgoing webhook Destination and the
OIDC settings; older CLIs are not tested: see
[Compatibility](https://registry.terraform.io/providers/muster-io/muster/latest/docs/guides/compatibility).

## Changes made outside Terraform

Since the API never returns a Secret's value, a change of it outside Terraform, in the web UI or through the API,
cannot be seen: it shows no difference in the plan, whichever way the configuration sets it. With the sensitive
attribute, only a Secret that Muster reports as not set is noticed, and the next apply sets it again. To put the
configuration's value back after any other change, change the value (sensitive attribute) or raise the version
(write-only attribute) and apply.

Switching a Secret from one way to the other sends it once: remove `<name>` and set `<name>_wo` with a version, or the
reverse. A Secret that the configuration sets neither way is left as Muster has it, unless the attribute's
documentation says otherwise, as for the named Secrets of `muster_webhook_destination`, whose names the resource keeps
in step with the configuration.

## Import

An import cannot read a Secret, so the state has none after it: the first apply after an import sends every Secret that
the configuration sets, either way.

## Values that Muster shows once

Some values are made by Muster and given to the provider only once, when it creates the object: the value of an
Integration token with its snippets, and the first Signing secret of an outgoing webhook Destination. They are
sensitive attributes that the provider stores in the state when it creates the object, so the same apply can hand them
to the rest of the configuration. They are null after an import. A new Integration token is made by replacing the
resource; the Signing secret is rotated in the web UI or through the API, not by the resource.

## Every Secret, by resource

| Resource | Secret | Sensitive attribute | Write-only attribute and its version |
|---|---|---|---|
| `muster_organization` | the URL that the Outgoing heartbeat calls | `outgoing_heartbeat.url` | `outgoing_heartbeat.url_wo`, `outgoing_heartbeat.url_wo_version` |
| `muster_organization` | the password of the Outgoing heartbeat's proxy | `outgoing_heartbeat.proxy.password` | `outgoing_heartbeat.proxy.password_wo`, `outgoing_heartbeat.proxy.password_wo_version` |
| `muster_oidc_settings` | the client secret | `client_secret` | `client_secret_wo`, `client_secret_wo_version` |
| `muster_oidc_settings` | the proxy's password | `proxy.password` | `proxy.password_wo`, `proxy.password_wo_version` |
| `muster_mattermost_connection` | the bot token | `bot_token` | `bot_token_wo`, `bot_token_wo_version` |
| `muster_mattermost_connection` | the proxy's password | `proxy.password` | `proxy.password_wo`, `proxy.password_wo_version` |
| `muster_telegram_connection` | the bot token | `bot_token` | `bot_token_wo`, `bot_token_wo_version` |
| `muster_telegram_connection` | the proxy's password | `proxy.password` | `proxy.password_wo`, `proxy.password_wo_version` |
| `muster_bridge_connection` | the bot token | `bot_token` | `bot_token_wo`, `bot_token_wo_version` |
| `muster_bridge_connection` | the push secret | `push_secret` | `push_secret_wo`, `push_secret_wo_version` |
| `muster_bridge_connection` | the proxy's password | `proxy.password` | `proxy.password_wo`, `proxy.password_wo_version` |
| `muster_slack_connection` | the bot token | `bot_token` | `bot_token_wo`, `bot_token_wo_version` |
| `muster_slack_connection` | the app-level token | `app_token` | `app_token_wo`, `app_token_wo_version` |
| `muster_slack_connection` | the Slack signing secret | `slack_signing_secret` | `slack_signing_secret_wo`, `slack_signing_secret_wo_version` |
| `muster_slack_connection` | the proxy's password | `proxy.password` | `proxy.password_wo`, `proxy.password_wo_version` |
| `muster_webhook_destination` | the named Secrets, a map from name to value | `secrets` | `secrets_wo`, `secrets_wo_version` |
| `muster_webhook_destination` | the proxy's password | `proxy.password` | `proxy.password_wo`, `proxy.password_wo_version` |

## Every value shown once, by resource

| Resource | Attribute | Value |
|---|---|---|
| `muster_integration_token` | `value` | the Integration token, which ingestion and the Heartbeat of its Integration take |
| `muster_integration_token` | `alertmanager_snippet` | Alertmanager's receiver and route for the Integration, in YAML, with the token |
| `muster_integration_token` | `heartbeat_snippet` | the always-firing rule, route and receiver of the Heartbeat, in YAML, with the token; null while the Heartbeat is off |
| `muster_webhook_destination` | `signing_secret` | the Signing secret that Muster generated when it created the Destination, with which it signs every request |
