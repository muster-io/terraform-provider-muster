# The main Schedule of the Team "payments": alice and bob take a week each, handed over on Mondays at 10:00, and carol
# covers the working hours of weekdays from a layer above. The people must be in the Team when a save adds them, so
# the Schedule comes after their additions.
data "muster_user" "alice" {
  login = "alice"
}

data "muster_user" "bob" {
  login = "bob"
}

data "muster_user" "carol" {
  email = "carol@example.org"
}

resource "muster_team_member" "people" {
  for_each = {
    alice = data.muster_user.alice.id
    bob   = data.muster_user.bob.id
    carol = data.muster_user.carol.id
  }
  team_id = muster_team.payments.id
  user_id = each.value
}

resource "muster_schedule" "payments" {
  team_id    = muster_team.payments.id
  name       = "Payments on-call"
  time_zone  = "Europe/Berlin"
  main       = true
  depends_on = [muster_team_member.people]

  rotation_layers = [
    {
      name          = "Weekly"
      user_ids      = [data.muster_user.alice.id, data.muster_user.bob.id]
      shift_length  = "week"
      handover_day  = "monday"
      handover_time = "10:00"
      start_date    = "2026-11-23"
    },
    {
      name          = "Working hours"
      user_ids      = [data.muster_user.carol.id]
      shift_length  = "day"
      handover_time = "09:00"
      start_date    = "2026-11-23"
      limits = {
        days  = ["monday", "tuesday", "wednesday", "thursday", "friday"]
        start = "09:00"
        end   = "18:00"
      }
    },
  ]
}
