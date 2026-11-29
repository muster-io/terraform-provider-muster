# The Route of the payments services: every Alert Group goes to the Teams from the Team label, and a critical one also
# to the shared channel and the Team's Escalation chain. The policy fields it leaves out take the values of the
# profile paging, with Ack timeouts and Reminders.
resource "muster_route" "payments" {
  name        = "Payments"
  description = "Checkout and billing"
  matchers = [
    { label = "namespace", op = "=~", value = "checkout|billing" },
    { label = "env", op = "=", value = "prod" },
  ]
  minimum_severity = "warning"
  group_key        = ["alertname", "cluster"]

  destination_entries = [
    { destination_id = muster_slack_destination.incidents.id, severity_condition = "critical" },
  ]
  chain_entries    = [{ chain_id = muster_escalation_chain.payments.id, severity_condition = "critical" }]
  deliver_to_teams = true
  owning_team_id   = muster_team.payments.id

  # The line of key labels of the Root messages; left out, Muster computes it from the Group key.
  own_message_labels = true
  message_labels     = ["namespace", "pod"]

  profile = "paging"
  policy = {
    reopen_window_seconds = 1800
    templates = {
      root_message = "{{ .AlertGroup.Summary }}\n{{ range .Alerts.Firing }}- {{ .Labels.pod }}\n{{ end }}"
    }
  }
}
