---
page_title: "Compatibility"
description: |-
  The versions of Muster, Terraform and OpenTofu that each release of the provider works with.
---

# Compatibility

The provider has its own versions, `0.x`, independent of Muster's. Each release's notes name the Muster versions it
works with.

| Provider | Muster | Terraform | OpenTofu |
|---|---|---|---|
| 0.1.x | 0.2.0 and every later release | 1.11 or later | 1.11 or later |

## Muster

Provider 0.1.x works with Muster 0.2.0, the first release that keeps the `managed_by` mark, and every later release.
There is no upper bound: Muster's 0.2.x releases only add to the API, and a field that a newer Muster adds and the
provider does not know is never sent, so an update keeps the value that Muster stores.

When it is configured, the provider reads Muster's version from the System status:

- a release older than 0.2.0 stops it with "Muster 0.1.4 is older than 0.2.0, the oldest version this provider works
  with", naming the version that Muster reports;
- a version that is not a plain release `X.Y.Z`, such as a development build `0.0.0-dev`, a pre-release, or a build
  with a suffix such as `0.2.1-5-gabc1234`, cannot be compared: the provider goes on with a warning.

### Message profiles

The general minimum remains 0.2.0. The Message profile resource, built-in lookup and presentation attributes
need a server with an active Message profile API. The provider reads upgrade status with `system-status:read`.
An older API, an unfinished upgrade and a denied request produce separate diagnostics. Leave the new attributes
out when managing earlier installations. The complete example uses Message profiles.

Read [Upgrading Muster](https://registry.terraform.io/providers/muster-io/muster/latest/docs/guides/upgrading-muster)
before adopting existing settings or changing a profile assignment.

## Terraform and OpenTofu

The provider is `muster-io/muster` in the Terraform Registry and in the OpenTofu Registry, so the same
`source = "muster-io/muster"` installs it with `terraform init` and with `tofu init`.

- **Tested.** The acceptance tests create, update, import, change behind Terraform's back and destroy every resource
  and data source on Terraform 1.11 and OpenTofu 1.11, the lowest supported versions, and on the newest Terraform and
  OpenTofu, against `muster dev` of the Muster version the provider is built against; every day the newest of each
  also runs against Muster's development build.
- **Older CLIs.** Terraform 1.10, OpenTofu 1.10 and older have no write-only attributes: a configuration that sets a
  `*_wo` attribute fails validation with an error that names 1.11. On Terraform 1.10 and OpenTofu 1.10 the tests check
  that `*_wo` is refused and that the sensitive form applies, for the Mattermost Connection, the outgoing webhook
  Destination and the OIDC settings; the rest of the provider is not tested on them, nor anything on older versions:
  see [Secrets](https://registry.terraform.io/providers/muster-io/muster/latest/docs/guides/secrets).
