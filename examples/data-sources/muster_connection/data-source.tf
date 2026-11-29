# A Notification gateway that Terraform does not manage, found by its name.
data "muster_connection" "gateway" {
  name = "Phone gateway"
}

# The same Connection by its public_id.
data "muster_connection" "by_id" {
  id = data.muster_connection.gateway.id
}

output "gateway_roles" {
  value = data.muster_connection.gateway.roles # ["gateway"]
}
