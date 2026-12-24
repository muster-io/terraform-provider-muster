---
page_title: "Upgrading Muster"
description: |-
  Adopt existing Message profile choices and review changes before applying them.
---

# Upgrading Muster

Keep existing configuration through the server upgrade. Wait until Message profiles are active before adding
presentation attributes. A Service account needs `system-status:read` to check activation, `message-profiles:read`
to read profiles and `routes:read` to see affected Routes. Check the write permissions for the initiating
resource and every affected object, including `organization:write`, `routes:write` and `message-profiles:write`
as appropriate. Explicit Link rule IDs require `link-rules:read`.

## Adopt without changing presentation

Import existing singletons into resource addresses already declared in your configuration. Substitute `tofu`
for `terraform` throughout when using OpenTofu.

```sh
terraform import muster_organization.this default
terraform import muster_default_route.this default
terraform plan -out=adopt.plan
terraform apply adopt.plan
terraform plan
```

Import only reads the server. With both resource bodies empty the first apply sets `managed_by` to `terraform`
where necessary. The next plan should be empty. Creating either resource directly also keeps omitted settings.
When a first adoption would lose settings or pin dependent Routes, import first and make a new plan. The initial
create cannot carry a private confirmation into apply.

Destroying either singleton leaves its settings in Muster and clears the mark. Removing only the state entry
leaves the mark in place. An edit in the web UI keeps the mark. A refresh accepts an omitted choice and a plan
restores an explicitly configured one.

## Choose what to manage

Use `data.muster_message_profile_builtin` with `system_key = "compact"` or `"detailed"` to select a preset.
IDs belong to one installation. Manage custom profiles with `muster_message_profile`. Keep the ID of each
block when moving it, including when a kind occurs several times. Use `jsonencode` for settings and Thread
differences. Explicit equal values, `false` and empty lists remain pinned. Remove a setting from the managed
layer to let the parent supply it again.

Set `default_message_profile_id` on the Organization to a built-in or Organization profile. Omission keeps its
actual choice, status styles and label exclusions. A new Route inherits that choice. The `profile` argument
of a regular Route selects routing policy. The separate `message_profile` argument controls presentation.

```terraform
resource "muster_default_route" "this" {
  message_profile = {
    inherit = true
  }
}
```

Only `inherit = true` explicitly returns to inheritance. Use `profile_id` for an explicit choice. Omitting both
or setting them to null preserves the choice. Omit `route_override` or `route_channels` to keep that layer.
Set either to `{}` to clear it. Changing the assignment resets local presentation, including legacy layout and
label settings. Review the losses before applying, then add local differences in a separate plan.

## Confirm one change

Review the entire before and after report, including Route IDs, local order, Thread settings and saved positions.
A clean inheritor follows a new default. A customized inheritor pins the previous default when compatible.
Set `reset_route_ids` to discard those differences on selected inheritors. When changing a Route owner, choose
a compatible replacement with `message_profile` if required. For a transfer or deletion set `replacements`
for every incompatible Route, choosing `profile_id` or `inherit = true`, and `default_profile_id` when replacing
the Organization default. Apply these choices to the custom profile resource before removing it, so destroy
can read them from state. Separate a transfer, deletion of one block or assignment from unrelated edits.

Save a fresh plan and apply that file once using the same credential. Protect plan files as secrets.
Terraform and OpenTofu can ask the provider to plan an update again before writing it. When that request
contains only the prior state and configuration, the provider checks the analysis again. A changed default
can invalidate the review even when the Route's ETag stays the same. The CLI stops before writing and
reports an inconsistent final plan at `.profile_change_id`, the fingerprint of the reviewed change.

When applying the operation, including a destroy, the provider sends the confirmed request once with its
original ETag. Muster may refuse a stale target (412), changed dependencies (409) or missing access (403).
For either a changed fingerprint or a refusal from Muster, discard the saved plan, check access and choices,
then review a new plan. After success, run another plan to refresh affected resources and align their
configuration with the approved replacements.
