# A Telegram Connection: the bot that Telegram Destinations post with, receiving its updates by long polling from
# api.telegram.org, the defaults.
resource "muster_telegram_connection" "bot" {
  name = "Telegram"

  # The bot token from a secret store, kept out of the state; raise the version after a rotation.
  bot_token_wo         = var.telegram_bot_token
  bot_token_wo_version = 1
}

variable "telegram_bot_token" {
  type      = string
  sensitive = true
  ephemeral = true
}
