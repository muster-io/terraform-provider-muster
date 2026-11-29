# A Link rule: one link to a cluster's dashboard per value of the label cluster, read from a Lookup table.
resource "muster_lookup_table" "dashboards" {
  name    = "dashboards"
  columns = ["uid"]
  entries = [{ key = "eu-1", values = { uid = "k8s-eu-1" } }]
}

resource "muster_link_rule" "dashboard" {
  name         = "Dashboard"
  matchers     = [{ label = "team", op = "=", value = "payments" }]
  scope        = { type = "label_value", label = "cluster" }
  url_template = "https://grafana.example.org/d/{{ lookup \"${muster_lookup_table.dashboards.name}\" .Value \"uid\" }}"
}

# The built-in rule "Explore" exists in every Organization: import it to change it. Destroying it leaves it in Muster
# and only clears its managed_by mark.
import {
  to = muster_link_rule.explore
  id = "KR4R7T2M9K3PQA"
}

resource "muster_link_rule" "explore" {
  name         = "Explore"
  scope        = { type = "alert_group" }
  url_template = "https://grafana.example.org/explore?env={{ .Labels.environment }}"
}
