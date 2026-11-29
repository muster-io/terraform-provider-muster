---
page_title: "Getting started"
description: |-
  Create a Service account with the Admin Role and its token, configure the provider with MUSTER_ENDPOINT and MUSTER_TOKEN, and apply a first Integration with its Integration token.
---

# Getting started

This guide connects the provider to a Muster installation and applies a first configuration: an Integration, the input
through which an Alertmanager sends alerts to Muster, with its Integration token. It needs Muster 0.2.0 or newer and
Terraform 1.11 or newer, or OpenTofu 1.11 or newer: see
[Compatibility](https://registry.terraform.io/providers/muster-io/muster/latest/docs/guides/compatibility).

## 1. Create a Service account and its token

The provider acts through Muster's API with the token of a Service account that has the Admin Role. A Service account
is an identity for automation: it cannot sign in to the web UI and acts only through its tokens, with its Role. The
Admin Role is needed because the provider writes the configuration of the whole Organization, and because it reads
Muster's System status, which only Admins may read, to check the token and Muster's version.

1. Sign in to Muster's web UI as an Admin and open **Access**, then **Service accounts**.
2. Create the Service account `terraform` with the Role **Admin**.
3. On its page, create a token, such as `ci`. Muster shows its value, which starts with `mstr_sat_`, once: put it into
   the secret store of the pipeline that runs Terraform or OpenTofu.

An Admin can do the same through the API, with `createServiceAccount` and `createServiceAccountToken`, here with a
Personal access token of their own in `ADMIN_TOKEN`:

```shell
curl -fsS -X POST "$MUSTER_ENDPOINT/api/v1/service-accounts" \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "terraform", "role": "admin"}'
# {"id": "<service account id>", "name": "terraform", "role": "admin", ...}

curl -fsS -X POST "$MUSTER_ENDPOINT/api/v1/service-accounts/<service account id>/tokens" \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "ci"}'
# {"token": {...}, "value": "mstr_sat_..."}
```

## 2. Configure the provider

The provider is `muster-io/muster` in the Terraform Registry and in the OpenTofu Registry:

```terraform
terraform {
  required_providers {
    muster = {
      source  = "muster-io/muster"
      version = "~> 0.1"
    }
  }
}

# The endpoint and the token come from MUSTER_ENDPOINT and MUSTER_TOKEN.
provider "muster" {}
```

The pipeline sets Muster's public URL, without `/api/v1`, and the token in the environment:

```shell
export MUSTER_ENDPOINT=https://muster.example.org
export MUSTER_TOKEN=mstr_sat_...
```

The provider's `endpoint` and `token` take the same values, and a value in the provider block wins over the
environment. `terraform init`, or `tofu init`, installs the provider.

When a plan first needs the provider, it reads Muster's System status, so the first plan already tells whether the
setup is right:

- a token that Muster refuses stops with an error that names `MUSTER_TOKEN` or `token`;
- a token of a Service account without the Admin Role stops with "The token needs the Admin Role";
- a Muster older than 0.2.0 stops with "Muster 0.1.4 is older than 0.2.0, the oldest version this provider works
  with", with the version that Muster reports.

## 3. Apply an Integration and its token

An Integration takes the alerts of one source, such as the Alertmanager of one cluster, and its Integration token is
the secret that this source sends them with. From the
[complete example](https://github.com/muster-io/terraform-provider-muster/blob/master/examples/complete/main.tf):

```terraform
resource "muster_integration" "alertmanager" {
  name          = "alertmanager-prod"
  description   = "The Alertmanager pair of production"
  static_labels = { env = "prod" }
}

resource "muster_integration_token" "alertmanager" {
  integration_id = muster_integration.alertmanager.id
  name           = "prod"
}

output "alertmanager_receiver" {
  value     = muster_integration_token.alertmanager.alertmanager_snippet
  sensitive = true
}
```

```shell
terraform init
terraform apply
# Plan: 2 to add, 0 to change, 0 to destroy.
terraform output -raw alertmanager_receiver
```

Muster gives the token's `value` and its `alertmanager_snippet`, the receiver and route for Alertmanager's
configuration with the token in it, only once, when it creates the token. The provider keeps them in the state as
sensitive values, so the same apply can write them where Alertmanager reads them, such as a file or a secret of the
cluster. After an import they are null: replace the token to get a new value. The
[Secrets](https://registry.terraform.io/providers/muster-io/muster/latest/docs/guides/secrets) guide lists every value
that Muster shows once.

## Next steps

- The [complete example](https://github.com/muster-io/terraform-provider-muster/blob/master/examples/complete/main.tf)
  uses every resource and data source of the provider: Connections, Destinations, Teams with their Schedules,
  Escalation chains, Routes, the Default route and the Route order.
- [Secrets](https://registry.terraform.io/providers/muster-io/muster/latest/docs/guides/secrets): the two ways of
  setting a bot token or a password, one of which keeps it out of the state.
- [Managed by](https://registry.terraform.io/providers/muster-io/muster/latest/docs/guides/managed-by): what Muster's
  web UI shows on the objects that the provider manages, and how the objects that exist once are adopted.
- An installation that grew in the web UI is taken over with `import` blocks, each with the `public_id` of its object:
  every resource's page says how it is imported, and the next plan shows nothing to change.
