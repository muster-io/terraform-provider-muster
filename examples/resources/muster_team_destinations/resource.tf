# The Team's own channel for its critical Alert Groups, and a shared one for the rest. The Destination names the Team
# as its owner and in a Mention entry, and the Team names the Destination in its list: separate resources, so that
# Terraform orders them without a cycle.
data "muster_connection" "mattermost" {
  name = "Mattermost"
}

resource "muster_team" "payments" {
  name = "Payments"
  slug = "payments"
}

resource "muster_mattermost_destination" "payments_critical" {
  name           = "payments-critical"
  connection_id  = data.muster_connection.mattermost.id
  team_id        = "a1b2c3d4e5f6g7h8i9j0k1l2m3"
  channel_id     = "n4o5p6q7r8s9t0u1v2w3x4y5z6"
  owning_team_id = muster_team.payments.id

  # The entry that Muster adds when the Destination becomes one of the Team's: written here, it is no change.
  mention_entries = [{ target = { kind = "team", team_id = muster_team.payments.id } }]
}

resource "muster_team_destinations" "payments" {
  team_id = muster_team.payments.id
  entries = [
    { destination_id = muster_mattermost_destination.payments_critical.id, severity_condition = "critical" },
    { destination_id = "DS7Q2W4E6R8T0Y", severity_condition = "below_critical" },
  ]
}
