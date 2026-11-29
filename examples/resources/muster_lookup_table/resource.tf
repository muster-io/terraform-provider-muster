# The Lookup table that the built-in Link rule "Explore" reads: the Grafana and its data source of each environment.
resource "muster_lookup_table" "grafana" {
  name        = "grafana"
  description = "Grafana by environment"
  columns     = ["address", "datasource_uid"]

  entries = [
    { key = "prod", values = { address = "https://grafana.example.org", datasource_uid = "prometheus-prod" } },
    { key = "stage", values = { address = "https://grafana-stage.example.org", datasource_uid = "prometheus-stage" } },
  ]
}
