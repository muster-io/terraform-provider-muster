# A Bridge Destination: a channel of the messenger of a bridge, named as the messenger names it.
data "muster_connection" "bridge" {
  name = "Zulip bridge"
}

resource "muster_bridge_destination" "alerts" {
  name          = "alerts"
  connection_id = data.muster_connection.bridge.id
  channel_id    = "stream:alerts"

  mention_entries = [
    { target = { kind = "user", user_id = "SR4R7T2M9K3PQA" } },
  ]

  # Left out, 30 requests per minute.
  limiter = {
    limit       = 30
    per_seconds = 60
  }
}
