# An outgoing webhook Destination in the mode template: Muster sends its own requests, which read the named Secrets.
resource "muster_webhook_destination" "tickets" {
  name = "tickets"
  mode = "template"

  template = {
    create = {
      method  = "POST"
      url     = "https://tickets.example.org/api/{{ .Secrets.project }}/issues"
      headers = [{ name = "Authorization", value = "Bearer {{ .Secrets.api_key }}" }]
      body    = "{\"title\":\"Alert Group\"}"
      extract = [{ name = "id", path = "$.id" }]
    }
    update = {
      method  = "PUT"
      url     = "https://tickets.example.org/api/{{ .Secrets.project }}/issues/{{ .Response.id }}"
      headers = [{ name = "Authorization", value = "Bearer {{ .Secrets.api_key }}" }]
      body    = "{\"state\":\"updated\"}"
    }
  }

  # The named Secrets from a secret store, kept out of the state; raise the version after a rotation. With Terraform
  # or OpenTofu older than 1.11, set secrets instead, which the state keeps. A Secret that Muster has and this map does
  # not name is deleted by the next apply.
  secrets_wo = {
    api_key = var.tickets_api_key
    project = "payments"
  }
  secrets_wo_version = 1
}

# The Signing secret that Muster generated, with which the tracker checks the requests; rotate it in the web UI.
output "tickets_signing_secret" {
  value     = muster_webhook_destination.tickets.signing_secret
  sensitive = true
}

variable "tickets_api_key" {
  type      = string
  sensitive = true
  ephemeral = true
}
