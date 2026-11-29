# A Mattermost Connection: the bot that Mattermost Destinations post with.
resource "muster_mattermost_connection" "chat" {
  name       = "Mattermost"
  server_url = "https://mattermost.example.org"

  # The bot token from a secret store, kept out of the state; raise the version after a rotation. With Terraform or
  # OpenTofu older than 1.11, set bot_token instead, which the state keeps.
  bot_token_wo         = var.mattermost_bot_token
  bot_token_wo_version = 1

  # Left out, Muster's default of 5 requests per second.
  limiter = {
    limit       = 5
    per_seconds = 1
  }

  # Left out, the Connection has no proxy.
  proxy = {
    enabled  = true
    type     = "http"
    address  = "proxy.example.org:3128"
    username = "muster"
    password = var.proxy_password
  }
}

variable "mattermost_bot_token" {
  type      = string
  sensitive = true
  ephemeral = true
}

variable "proxy_password" {
  type      = string
  sensitive = true
}
