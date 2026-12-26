# Changelog

## 0.1.0 (2026-12-26)


### Features

* add the provider skeleton with its client, configuration and release pipeline ([#1](https://github.com/muster-io/terraform-provider-muster/issues/1)) ([ef1c2ec](https://github.com/muster-io/terraform-provider-muster/commit/ef1c2ecd9c0eac5a238449f412e43d9d36cb20f7))
* check enumerations at plan time ([#15](https://github.com/muster-io/terraform-provider-muster/issues/15)) ([3dbe697](https://github.com/muster-io/terraform-provider-muster/commit/3dbe69703d928e835a6b46a5200923e20f671a8c))
* manage destinations, lookup tables and link rules ([#7](https://github.com/muster-io/terraform-provider-muster/issues/7)) ([b1aea89](https://github.com/muster-io/terraform-provider-muster/commit/b1aea89b8441d5c5b56d6162aa0719a9ecc113ac))
* manage escalation chains, routes, the default route and the route order ([#9](https://github.com/muster-io/terraform-provider-muster/issues/9)) ([7e67fb0](https://github.com/muster-io/terraform-provider-muster/commit/7e67fb0d1d09dffd5894bbe07dda2c71bb039b94))
* manage integrations, integration tokens and connections ([#3](https://github.com/muster-io/terraform-provider-muster/issues/3)) ([0672fe6](https://github.com/muster-io/terraform-provider-muster/commit/0672fe6d374dca81a4fe7255ad3bc93da461002a))
* manage teams, team members, team destinations and schedules ([#8](https://github.com/muster-io/terraform-provider-muster/issues/8)) ([d8440cc](https://github.com/muster-io/terraform-provider-muster/commit/d8440ccd2ab3247350d5a3266f48f4e5afec8cda))
* manage the organization settings, outbound policy and OIDC settings ([#2](https://github.com/muster-io/terraform-provider-muster/issues/2)) ([ffb9268](https://github.com/muster-io/terraform-provider-muster/commit/ffb926806cfe03c50b71857f16651dd5667696bb))
* **provider:** manage Message profiles and explicit assignments in Terraform and OpenTofu ([#16](https://github.com/muster-io/terraform-provider-muster/issues/16)) ([f145d19](https://github.com/muster-io/terraform-provider-muster/commit/f145d19f33295801b8da98a8fb1fe2f2faaef1a5))


### Bug Fixes

* report an API error on a list element at that element's attribute path ([#13](https://github.com/muster-io/terraform-provider-muster/issues/13)) ([7473887](https://github.com/muster-io/terraform-provider-muster/commit/747388736c4cfad959d7f2f8f64a5fe1d2dc7574))


### Dependencies

* **deps:** update golang.org/x/net to v0.64.0 ([#17](https://github.com/muster-io/terraform-provider-muster/issues/17)) ([1ea66a5](https://github.com/muster-io/terraform-provider-muster/commit/1ea66a549cdb83b2457718a68382da5c439fb8c9))
