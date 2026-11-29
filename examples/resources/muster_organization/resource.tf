# The Organization's settings exist once: creating this resource adopts them, every setting it leaves out keeps its
# value in Muster, and destroying it leaves them in Muster, clearing only the managed_by mark.
resource "muster_organization" "this" {
  name      = "Example Org"
  time_zone = "Europe/Berlin"

  # The default Notification rules, which every User whose rules are "As in the Organization" follows.
  notification_rules = {
    normal    = [{ kind = "mention" }]
    important = [{ kind = "mention" }, { kind = "wait", wait_seconds = 300 }, { kind = "mention" }]
  }

  # The URL of the dead man's switch carries a token: the write-only attribute keeps it out of the state. Raise the
  # version to send a new URL.
  outgoing_heartbeat = {
    url_wo         = var.heartbeat_url
    url_wo_version = 1
  }
}

variable "heartbeat_url" {
  type      = string
  sensitive = true
  ephemeral = true
}
