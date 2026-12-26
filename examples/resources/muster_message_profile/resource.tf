# Keep each Message block ID when editing or moving a block.
resource "muster_message_profile" "operations" {
  name = "Operations"
  document = {
    blocks = [
      { id = "MB000000000001", kind = "heading", settings = jsonencode({ show_number = true }) },
      { id = "MB000000000002", kind = "alerts", settings = jsonencode({ format = "b", limit = 5 }) }
    ]
    profile_channels = {
      telegram = {
        changes = [{ id = "MB000000000002", settings = jsonencode({ limit = 2 }) }]
      }
    }
    thread = jsonencode({ limit = 3 })
  }
}
