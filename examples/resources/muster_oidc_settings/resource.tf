# The OIDC settings exist once: creating this resource adopts them, every setting it leaves out keeps its value in
# Muster, and destroying it leaves them in Muster, clearing only the managed_by mark.
resource "muster_oidc_settings" "this" {
  enabled      = true
  display_name = "Example SSO"
  issuer_url   = "https://sso.example.org/realms/example"
  client_id    = "muster"

  # The client secret from a secret store, kept out of the state; raise the version after a rotation. With
  # Terraform or OpenTofu older than 1.11, set client_secret instead, which the state keeps.
  client_secret_wo         = var.oidc_client_secret
  client_secret_wo_version = 1

  # The Role mapping, in order; an entry without a claim reads groups_claim.
  groups_claim = "groups"
  group_mappings = [
    { group = "sre", role = "admin" },
    { group = "oncall", role = "responder" },
    { claim = "https://gitlab.org/claims/groups/developer", group = "example/platform/*", role = "viewer" },
  ]
  unmatched_role = "none"
}

variable "oidc_client_secret" {
  type      = string
  sensitive = true
  ephemeral = true
}
