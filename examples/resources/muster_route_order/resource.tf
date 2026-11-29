# The Routes in evaluation order: every Route but the Default route, which is always last. A Route made in the web UI
# and missing from the list makes the apply fail with an error that names it.
resource "muster_route_order" "this" {
  route_ids = [
    muster_route.payments.id,
    muster_route.search.id,
    muster_route.infrastructure.id,
  ]
}
