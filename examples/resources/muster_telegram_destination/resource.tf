# A Telegram Destination: a channel with comments, where the bot posts and replies in its discussion group.
data "muster_connection" "telegram" {
  name = "Telegram"
}

resource "muster_telegram_destination" "alerts" {
  name           = "alerts"
  connection_id  = data.muster_connection.telegram.id
  channel_id     = "@payments_alerts"
  owning_team_id = "TM4R7T2M9K3PQA"

  # Telegram mentions people and the On-call only.
  mention_entries = [
    { target = { kind = "on_call_of_team", team_id = "TM4R7T2M9K3PQA" }, events = ["new_alert_group", "reopen"] },
  ]
}
