# A User by login, by email or by public_id: exactly one of them.
data "muster_user" "alice" {
  login = "alice"
}

data "muster_user" "bob" {
  email = "bob@example.org"
}

data "muster_user" "by_id" {
  id = data.muster_user.alice.id
}

output "alice_role" {
  value = data.muster_user.alice.role # "responder"
}
