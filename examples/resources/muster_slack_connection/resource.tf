# A Slack Connection: the bot of a Slack app, which receives button presses through Socket Mode with the app-level
# token, the default event mode, so Slack needs no address of Muster.
resource "muster_slack_connection" "workspace" {
  name = "Slack"

  bot_token_wo         = var.slack_bot_token
  bot_token_wo_version = 1
  app_token_wo         = var.slack_app_token
  app_token_wo_version = 1
}

variable "slack_bot_token" {
  type      = string
  sensitive = true
  ephemeral = true
}

variable "slack_app_token" {
  type      = string
  sensitive = true
  ephemeral = true
}
