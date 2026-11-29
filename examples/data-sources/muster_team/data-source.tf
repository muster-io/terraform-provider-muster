# A Team that another configuration, or the web UI, manages, found by its slug.
data "muster_team" "search" {
  slug = "search"
}

# The same Team by its public_id.
data "muster_team" "by_id" {
  id = data.muster_team.search.id
}

output "search_team_name" {
  value = data.muster_team.search.name
}
