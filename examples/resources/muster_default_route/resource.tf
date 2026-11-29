# The Default route takes every Alert that no other Route takes: here to a catch-all channel and to the Teams from the
# Team label. Every attribute left out keeps its value in Muster.
resource "muster_default_route" "this" {
  destination_entries = [{ destination_id = muster_mattermost_destination.unrouted.id }]
  deliver_to_teams    = true

  policy = {
    reminders = { enabled = false }
  }
}
