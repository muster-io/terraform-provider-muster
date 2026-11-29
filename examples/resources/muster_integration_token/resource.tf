resource "muster_integration" "alertmanager" {
  name = "alertmanager-prod"
}

# The token of the Integration. Its value and the snippets are given once, when Muster creates the token, so the
# same apply can write them where Alertmanager reads them; a new name replaces the token, and destroying it revokes
# it.
resource "muster_integration_token" "alertmanager" {
  integration_id = muster_integration.alertmanager.id
  name           = "prod"
}

# The receiver and route for Alertmanager's configuration, with the token in it.
resource "local_sensitive_file" "alertmanager_receiver" {
  filename = "${path.module}/muster-receiver.yml"
  content  = muster_integration_token.alertmanager.alertmanager_snippet
}
