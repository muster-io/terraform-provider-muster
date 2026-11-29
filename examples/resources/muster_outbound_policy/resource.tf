# The Outbound address policy exists once: creating this resource adopts it, and destroying it leaves it in Muster,
# clearing only the managed_by mark.
resource "muster_outbound_policy" "this" {
  policy  = "strict"
  allowed = ["10.20.0.0/16", "chat.example.org"]
  denied  = ["*.untrusted.example.org"]
}
