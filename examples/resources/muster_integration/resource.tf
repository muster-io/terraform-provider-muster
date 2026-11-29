# An Integration for the Alertmanager of production. Every optional attribute left out takes its default, so a change
# made in the web UI is undone by the next apply.
resource "muster_integration" "alertmanager" {
  name        = "alertmanager-prod"
  description = "The Alertmanager HA pair of production"

  # Labels added to every Alert of the Integration; an Alert's own value wins.
  static_labels = {
    env = "prod"
  }

  # Copies of a webhook from the other Alertmanager of the pair within this window are duplicates.
  duplicate_window_seconds = 45

  # Muster expects the always-firing Heartbeat alert and warns when it stops.
  heartbeat = {
    enabled         = true
    timeout_seconds = 300
  }
}

output "ingest_url" {
  value = muster_integration.alertmanager.ingest_url
}
