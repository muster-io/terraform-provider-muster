# terraform-provider-muster

The Terraform and OpenTofu provider of [Muster](https://github.com/muster-io/muster), the self-hosted alert grouping
and on-call service that sits after Alertmanager: it keeps Muster's configuration as code, through Muster's API.

## Installation

The provider is published in the Terraform Registry and in the OpenTofu Registry as `muster-io/muster`:

```terraform
terraform {
  required_providers {
    muster = {
      source  = "muster-io/muster"
      version = "~> 0.1"
    }
  }
}

provider "muster" {}
```

`terraform init` installs it from the Terraform Registry, `tofu init` from the OpenTofu Registry; each verifies the
signature of the release (see [Verifying releases](#verifying-releases)).

## Documentation

The documentation is on the provider's page in the
[Terraform Registry](https://registry.terraform.io/providers/muster-io/muster/latest/docs) and in the
[OpenTofu Registry](https://search.opentofu.org/provider/muster-io/muster/latest), made from [`docs/`](docs/index.md):
a page for every resource and data source, with an example and its import, and the guides:

- [Getting started](docs/guides/getting-started.md): the Service account with the Admin Role and its token,
  `MUSTER_ENDPOINT` and `MUSTER_TOKEN`, and the first `terraform apply` of an Integration and its token.
- [Secrets](docs/guides/secrets.md): the two ways of setting every Secret, the CLI versions they need, and every Secret
  and value shown once, by resource.
- [Managed by](docs/guides/managed-by.md): what Muster's web UI does with the `managed_by` mark, and how the objects
  that exist once are adopted and forgotten.
- [Compatibility](docs/guides/compatibility.md): the versions of Muster, Terraform and OpenTofu that each release works
  with.

[`examples/complete/main.tf`](examples/complete/main.tf) uses every resource and data source in one configuration.

## Configuration

| Attribute | Environment variable | Meaning |
|---|---|---|
| `endpoint` | `MUSTER_ENDPOINT` | Muster's public URL, such as `https://muster.example.org`, without `/api/v1` |
| `token` | `MUSTER_TOKEN` | the token of a Service account with the Admin Role; sensitive |

A value in the provider block wins over the environment. In Muster, an Admin creates a Service account with the Admin
Role, such as `terraform`, and a token for it; the pipeline that runs Terraform sets the token in `MUSTER_TOKEN`.

When it is configured, the provider reads Muster's System status, which only the Admin Role may read: a refused token
stops with an error that names `MUSTER_TOKEN` or `token`, and a token without the Admin Role with "The token needs the
Admin Role".

## Versions

- **Muster** 0.2.0 or newer. An older release stops the provider with "Muster 0.1.4 is older than 0.2.0, the oldest
  version this provider works with". Only a plain release version `X.Y.Z` (an optional leading `v` aside) is compared;
  any other version — a development build such as `0.0.0-dev`, a pre-release, or a build with a suffix such as
  `0.2.1-5-gabc1234` — passes with a warning that it cannot be compared.
- **Terraform** 1.11 or newer, or **OpenTofu** 1.11 or newer, the first with write-only attributes, which the Secrets'
  `*_wo` attributes need. The sensitive attributes of Secrets also work on older CLIs; on Terraform 1.10 and OpenTofu
  1.10 the tests check that `*_wo` is refused and that the sensitive form applies.

Each release's notes name the Muster versions it works with; [Compatibility](docs/guides/compatibility.md) lists them
for every release.

## Verifying releases

Every release on GitHub has one zip per platform, `terraform-provider-muster_<version>_manifest.json` for the
Registries, `terraform-provider-muster_<version>_SHA256SUMS` with the checksums of the zips and the manifest, and
`terraform-provider-muster_<version>_SHA256SUMS.sig`, a detached signature of `SHA256SUMS` made with the project's RSA
key of 4096 bits, "Muster Authors". `terraform init` and `tofu init` check the signature with the public key that the
Registries hold. To check a release by hand, save the public key below as `muster-authors.asc`, then:

```shell
gpg --import muster-authors.asc
gh release download v0.1.0 --repo muster-io/terraform-provider-muster --pattern '*SHA256SUMS*'
gpg --verify terraform-provider-muster_0.1.0_SHA256SUMS.sig terraform-provider-muster_0.1.0_SHA256SUMS
# gpg: Good signature from "Muster Authors …"
sha256sum --check --ignore-missing terraform-provider-muster_0.1.0_SHA256SUMS
# terraform-provider-muster_0.1.0_linux_amd64.zip: OK, for each zip downloaded next to it
```

The key ID that `gpg --verify` names is the one `terraform init` and `tofu init` report, such as
`- Installed muster-io/muster v0.1.0 (self-signed, key ID …)`.

The project's key:

- **User ID**: `Muster Authors`, RSA 4096, created 2026-11-30, no expiry
- **Long key ID**: `A1F0A2C1A315EB67`
- **Fingerprint**: `8DF9 EDD8 536C 2C09 3744 D0F9 A1F0 A2C1 A315 EB67`

```text
-----BEGIN PGP PUBLIC KEY BLOCK-----

mQINBGsNR3kBEADjqb/O8oGhWwiAbn5AurAcqymQ70Q3lZbmPWU8coIGYsuruDtA
M7ZzakFzdHnKEII52QUzDZ33tC5g6e30XlJZlynVpk1bL2jH7FI6Zan0KeN8z0N+
Hq0t4bZ1u6FTLai7wep790nK+Y+zK/BmNNqVl57J+/qBXZjYH5hu65VCr96PT8Sv
RHvFj74NGX5fr6EnB/kiCH47Xs9R6LfCbIt8AcYxfcDVIG2nq1aDFWP8WS3/4aVb
RVa2kuhEd3y/UKcyxY2g7jObHWauCAEe8X2a6zxaAv6ydq51aqhbKr5k+hsDfFHe
1E2b/A9Os1G3+FhIeR9AtF+wq56pFSt6MwrqP0F4LRALrx1Ei+IpO1DijG6bDpIv
yym+//jlAQsV9fMN03wqet49QNwBL6MZ5Ow8vxXjJq93sWr4S8yttrZVJVltHrrd
kSu/LOkRwxzva8ZbMLLkH7i8ngEJa7mYHgitTOnKLY8WqOKio0nswqQLMRXayz/j
Ab+Fa4byZm1ZPlEzsdjPKymUHIESOwCWzI/6ZNsHKd1PG+jA8q2YO4vWF7cBjvsO
88ASf9Jf9hCKaRydeJ7fe7Xb288KRsupR29W9p+OqYk09H8sANOgaaFE+lxxNFn6
319kdu1nh79yabJ8e9LolKdj55H/Il53KnHEdrRykBzUMvcOVJ9Zg8qDNQARAQAB
tA5NdXN0ZXIgQXV0aG9yc4kCbQQTAQgAVxYhBI357dhTbCwJN0TQ+aHwosGjFetn
BQJrDUd5GxSAAAAAAAQADm1hbnUyLDIuNSsxLjEyLDAsMwIbAwULCQgHAgIiAgYV
CgkICwIEFgIDAQIeBwIXgAAKCRCh8KLBoxXrZwVxD/0eklfNNwh3hw7bqXul+Uje
Y9NLsY/SMhJLy4/yG61FeHG0wS44iGlzH/YYaQ1CvPkow5MFDBx7bROct+AbLsYn
3uqJoNJ8dQelaNfNSA6YFTvwyCaxnTr+r4BZH3w9K7ODTtjrxgrtn6nSS4/0zQ1E
NiP8buElRI9vCOpo8L70thCXE7SQluLNqYcGYsVQLr/BfQxMvN2dcjg5WJrsOHqP
wHgHzWijuY7iu+se/C01qChlkWfu4s2M2M0/+WTtuaQS0f9B9LIUo2iqT6LYGAK5
7aQU95F8e2755J8dCU0GHCZNtKpdluk0OoKCmflup5zBNEsNfNKCsofpVKutv6e1
HGrSq/s+kdntGGIRUryk+SSN60VRqIoCoXWQgLKni9KMRZZhEEMvgY1jmcaU6rBa
vac2jPgZTdq63dPeqeAQNpEpt/hUR4LWZpAYJSbCgnrsWulD+caxBRy5vDHrBBwU
ip9/TZwt/cK8x9KZv5/u9+ePYo+HXogqnIPdfDIiylT5bHYDpnKTyH0ivK/VIWvV
GdUurE/Uv9znjwLItX3O39AQYak6gX+bqUAUiW9Q7Ni57VQo+GwbkyITAOoY1M02
TyaRd5nct8eX6uaoMS0+nbutjo1iX6wbmLwakN3oUnlyNKSkWm4sFMnFXD2CXuhi
bExwLh8/6Itqf5aiMGy46Q==
=hHMj
-----END PGP PUBLIC KEY BLOCK-----
```

## Development

[`AGENTS.md`](AGENTS.md) and [`CONTRIBUTING.md`](CONTRIBUTING.md) describe the repository, the Makefile and how a
change is made. In short: `make ci` runs the checks of a pull request, and on Linux with Docker

```sh
eval "$(test/muster-dev.sh up)"   # muster dev from Muster's image, with PostgreSQL and two Service accounts
make testacc
test/muster-dev.sh down
```

runs the acceptance tests. After a release, `test/registry-install.sh <version>` installs it from both Registries with
`terraform init` and `tofu init` in empty directories and checks that each reports it as signed; `KEY_ID` makes it
check the key ID too.

## Licence

MIT, without a Contributor License Agreement: see [`LICENSE`](LICENSE). Muster itself is under the AGPL; this provider
contains none of its code, only a copy of its API specification, from which the client is generated.
