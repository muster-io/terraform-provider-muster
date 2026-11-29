# alice is in the Team by hand; the people of its identity provider entries and those added in the web UI stay as
# they are.
data "muster_user" "alice" {
  login = "alice"
}

resource "muster_team_member" "alice" {
  team_id = muster_team.payments.id
  user_id = data.muster_user.alice.id
}
