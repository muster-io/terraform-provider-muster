# The Team's own chain for its critical Alert Groups, and a shared one for the rest. The chain names the Team as its
# owner, and the Team names the chain in its list: separate resources, so that Terraform orders them without a cycle.
resource "muster_team" "payments" {
  name = "Payments"
  slug = "payments"
}

resource "muster_escalation_chain" "payments" {
  name           = "Payments"
  owning_team_id = muster_team.payments.id
  steps          = [{ kind = "page_team" }]
}

resource "muster_team_escalation_chains" "payments" {
  team_id = muster_team.payments.id
  entries = [
    { chain_id = muster_escalation_chain.payments.id, severity_condition = "critical" },
    { chain_id = "EC7Q2W4E6R8T0Y", severity_condition = "below_critical" },
  ]
}
