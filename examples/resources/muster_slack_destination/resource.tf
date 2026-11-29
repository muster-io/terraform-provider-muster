# A Slack Destination: a channel of the Slack Connection's workspace, with the bot.
data "muster_connection" "slack" {
  name = "Slack"
}

resource "muster_slack_destination" "alerts" {
  name          = "alerts"
  connection_id = data.muster_connection.slack.id
  channel_id    = "C0123ABCDEF"

  mention_entries = [
    { target = { kind = "everyone", everyone = "here" }, events = ["ack_timeout"] },
    # A Slack user group needs its id, and the scope usergroups:read on the Connection.
    { target = { kind = "group", group = "payments-team", group_id = "S0123ABCDEF" } },
  ]
}
