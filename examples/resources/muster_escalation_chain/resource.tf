# The chain of the Team "payments": Page its On-call, wait 10 minutes, Page the whole Team for a critical Alert Group,
# call the lead through the Notification gateway, and start again from the first step, twice.
data "muster_user" "alice" {
  login = "alice"
}

data "muster_connection" "gateway" {
  name = "Phone gateway"
}

resource "muster_escalation_chain" "payments" {
  name           = "Payments"
  description    = "Checkout and billing"
  owning_team_id = muster_team.payments.id

  steps = [
    { kind = "page_on_call", schedule_id = muster_schedule.payments.id },
    { kind = "wait", wait_seconds = 600 },
    # Without team_id, the chain's owning Team, through its Team mention.
    { kind = "page_team", severity_condition = "critical" },
    {
      kind        = "call"
      call_target = "people"
      user_ids    = [data.muster_user.alice.id]
      gateway_id  = data.muster_connection.gateway.id
    },
    { kind = "repeat", repeat_from = 1, repeat_times = 2 },
  ]
}
