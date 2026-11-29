# A Mattermost Destination: the channel that the Connection's bot posts the Alert Groups of its Routes to.
data "muster_connection" "mattermost" {
  name = "Mattermost"
}

resource "muster_mattermost_destination" "alerts" {
  name          = "alerts"
  connection_id = data.muster_connection.mattermost.id
  # The ids of the Mattermost team and channel, as Mattermost names them; the bot is a member of the channel.
  team_id    = "kd3w9xq8ijfm7gsq5bzzz6nyhc"
  channel_id = "a9ryfjpbq7nh8x1ozo3uwqx5ce"

  # Everyone in the channel on an ack timeout, and one User at the start of a Storm. Left out, nobody.
  mention_entries = [
    { target = { kind = "everyone", everyone = "channel" }, events = ["ack_timeout"] },
    { target = { kind = "user", user_id = "SR4R7T2M9K3PQA" }, events = ["storm_started"] },
  ]

  # Left out, the Organization's button set.
  buttons = {
    source = "own"
    items  = [{ button = "acknowledge" }, { button = "resolve" }, { button = "snooze", snooze_seconds = 3600 }]
  }

  # Left out, 5 requests per second.
  limiter = {
    limit       = 5
    per_seconds = 1
  }
}
