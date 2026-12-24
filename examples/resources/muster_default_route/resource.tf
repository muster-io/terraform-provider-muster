# The Default route takes every Alert that no other Route takes: here to a catch-all channel and to the Teams from the
# Team label. Every attribute left out keeps its value in Muster.
# In particular, adoption keeps its Message profile. To return to inheritance after
# importing it, add message_profile = { inherit = true } and review the losses.
resource "muster_default_route" "this" {
  destination_entries = [{ destination_id = muster_mattermost_destination.unrouted.id }]
  deliver_to_teams    = true

  policy = {
    reminders = { enabled = false }
  }
}
