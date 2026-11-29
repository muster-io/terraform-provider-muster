# A Bridge Connection: a bridge that speaks Muster's Bridge protocol for another messenger, or a Notification
# gateway. In push event delivery the bridge posts its events to Muster, signed with the push secret.
resource "muster_bridge_connection" "bridge" {
  name           = "Zulip bridge"
  base_url       = "https://bridge.example.org"
  event_delivery = "push"

  bot_token_wo         = var.bridge_token
  bot_token_wo_version = 1

  # whsec_ and the base64 of a key of at least 24 bytes.
  push_secret_wo         = var.bridge_push_secret
  push_secret_wo_version = 1
}

variable "bridge_token" {
  type      = string
  sensitive = true
  ephemeral = true
}

variable "bridge_push_secret" {
  type      = string
  sensitive = true
  ephemeral = true
}
