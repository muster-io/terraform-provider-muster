data "muster_message_profile_builtin" "compact" {
  system_key = "compact"
}

output "compact_id" {
  value = data.muster_message_profile_builtin.compact.id
}
