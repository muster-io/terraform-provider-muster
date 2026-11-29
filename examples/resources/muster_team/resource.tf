# The Team "payments": the Alerts whose Team label is "payments" or whose namespace is checkout or billing, the people
# of the identity provider's groups under teams/payments, and the Mattermost group that mentions the Team.
data "muster_connection" "mattermost" {
  name = "Mattermost"
}

resource "muster_team" "payments" {
  name        = "Payments"
  slug        = "payments"
  description = "Checkout and billing"

  own_working_hours = true
  working_hours = {
    days      = ["monday", "tuesday", "wednesday", "thursday", "friday"]
    start     = "09:00"
    end       = "18:00"
    time_zone = "Europe/Berlin"
  }

  matchers = [{ label = "namespace", op = "=~", value = "checkout|billing" }]

  idp_entries = [
    { group = "teams/payments/*" },
    { claim = "https://gitlab.org/claims/groups/maintainer", group = "example/payments" },
  ]

  team_mentions = [{ connection_id = data.muster_connection.mattermost.id, group = "payments_team" }]
}
