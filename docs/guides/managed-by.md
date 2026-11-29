---
page_title: "Managed by"
description: |-
  The managed_by mark that the provider writes on every object it manages, what Muster's web UI does with it, that it never blocks a change, and how the objects that exist once are adopted and forgotten.
---

# Managed by

Every create and update that the provider sends sets the object's `managed_by` field to `terraform`, under OpenTofu
too; the value cannot be configured. The mark names the tool that keeps the object as code. Muster keeps it on
Integrations, Routes and the Default route, Teams, Schedules, Escalation chains, Connections, Destinations, Lookup
tables, Link rules, the Organization's settings, the Outbound address policy and the OIDC settings.

## What the web UI does with it

- The object's page shows **Managed by terraform** next to its title.
- Its form shows a warning before anything is saved, such as "This route is managed by terraform. Changes you save
  here are undone by the next run of terraform: change its code instead."
- Its delete dialog adds "terraform creates it again on its next run."
- The Organization's pages show the mark of the Organization's settings; the Outbound address policy page and the OIDC
  settings page show their own.

The texts are in English and in Russian, as the rest of the web UI.

## It never blocks

The mark is only a mark: it changes nothing in how Muster works and never refuses a write, from the web UI or the API.
A person may still save a change to a managed object or delete it; the change is recorded in the Audit log like any
other, and saving from the web UI keeps the mark. Every plan reads the objects first, so the change shows as a
difference in the next plan, and the apply undoes it: a deleted object is created again, and a changed one is put back
as the configuration describes it.

An object that is imported gets the mark at its next apply, since that apply sends an update. A resource that leaves
the state without being destroyed, with `terraform state rm` or a `removed` block, leaves the mark in Muster until an
update through the API sets `managed_by` to null:

```terraform
removed {
  from = muster_route.notices

  lifecycle {
    destroy = false
  }
}
```

## The objects that exist once

The Organization's settings (`muster_organization`), the Outbound address policy (`muster_outbound_policy`), the OIDC
settings (`muster_oidc_settings`) and the Default route (`muster_default_route`) always exist in Muster, so the
provider never creates or deletes them:

- **Adopting.** Creating the resource reads the object and writes the attributes of the configuration onto it. An
  attribute that the configuration leaves out keeps the value that it has in Muster, which is read into the state, so
  a configuration may set only what it cares about. On every other resource an attribute left out takes the default
  that its documentation states.
- **Importing.** Each takes any import id, such as `terraform import muster_organization.this organization`, since
  there is only one of each.
- **Forgetting.** Destroying the resource changes none of the object's settings: it clears the `managed_by` mark and
  removes the resource from the state, with a warning that the object stays in Muster. `terraform destroy` of a whole
  configuration leaves these objects as they were.

From the
[complete example](https://github.com/muster-io/terraform-provider-muster/blob/master/examples/complete/main.tf):

```terraform
resource "muster_organization" "this" {
  name = "Example Org"

  # The default Notification rules of every User whose rules are "As in the Organization".
  notification_rules = {
    normal    = [{ kind = "mention" }]
    important = [{ kind = "mention" }, { kind = "wait", wait_seconds = 300 }, { kind = "mention" }]
  }
}

resource "muster_outbound_policy" "this" {
  # Left out, the policy and the allowed networks keep their values, which allow muster dev's fakes on loopback.
  denied = ["*.untrusted.example.org"]
}
```

```terraform
resource "muster_default_route" "this" {
  destination_entries = [{ destination_id = muster_bridge_destination.notices.id }]
  deliver_to_teams    = true
}
```

### The built-in Link rule

The Link rule "Explore" exists in every Organization and cannot be deleted. It is imported into `muster_link_rule` by
its `public_id`, never created: it keeps its name and scope, and destroying its resource leaves it in Muster and only
clears its mark, as for the objects above. Its `public_id` is in the address of its page in the web UI, and in
`GET /api/v1/link-rules`.

```terraform
import {
  to = muster_link_rule.explore
  id = "<public_id of Explore>"
}
```

The built-in Integration "Muster" cannot be edited and has no resource.

### The Route order

`muster_route_order` holds the order of every Route but the Default route, which is always last. It takes any import
id too, and destroying it forgets the order without moving a Route. The Routes themselves carry the mark.
