#!/bin/sh
# SPDX-License-Identifier: MIT
# Copyright The Muster Authors

# test/registry-install.sh <version> installs muster-io/muster <version> from the Terraform Registry with terraform init
# and from the OpenTofu Registry with tofu init, each in an empty directory of its own, and checks that each CLI
# installed that version and verified its signature. TERRAFORM and TOFU replace the CLIs, terraform and tofu from PATH.
# KEY_ID, when set, is the project's long key ID or its fingerprint, spaces allowed: its last 16 hex digits, the long
# key ID, must be the key ID that both CLIs report. It passes only once the release is in both Registries. Exits
# non-zero naming each CLI that failed.

set -u

usage() {
	echo "usage: $0 <version>, such as $0 0.1.0" >&2
	exit 2
}

[ $# -eq 1 ] || usage
version=${1#v}
case $version in
'' | *[!0-9A-Za-z.-]*) usage ;;
esac

terraform=${TERRAFORM:-terraform}
tofu=${TOFU:-tofu}
key_id=$(printf '%s' "${KEY_ID:-}" | tr -d ' ' | tr 'a-f' 'A-F')
if [ ${#key_id} -gt 16 ]; then
	key_id=$(printf '%s' "$key_id" | cut -c "$((${#key_id} - 15))-")
fi
escaped=$(printf '%s' "$version" | sed 's/\./\\./g')
keys='[0-9A-Fa-f]+(, [0-9A-Fa-f]+)*'
# The lines of a verified install: Terraform calls a provider of the community self-signed and one of a partner signed
# by a HashiCorp partner; OpenTofu says signed. Both add the key ID; an unsigned install says neither.
terraform_line="^- Installed muster-io/muster v$escaped \\((self-signed|signed by a HashiCorp partner), key ID $keys\\)\$"
tofu_line="^- Installed muster-io/muster v$escaped \\(signed, key ID $keys\\)\$"

work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM

# install <name> <cli> <variable> <line>: runs <cli> init in the empty directory <name> against the CLI's own Registry,
# with no plugin cache or mirror, and prints the line that reports the install.
install() {
	name=$1
	cli=$2
	variable=$3
	line=$4
	if ! command -v "$cli" >/dev/null 2>&1; then
		echo "$name: $cli not found: put it in PATH or set $variable" >&2
		return 1
	fi
	dir=$work/$name
	mkdir "$dir" || return 1
	cat >"$dir/main.tf" <<EOF
terraform {
  required_providers {
    muster = {
      source  = "muster-io/muster"
      version = "$version"
    }
  }
}
EOF
	# Only the Registry: no implied local mirror, whatever the person's CLI configuration says.
	cat >"$work/$name.tfrc" <<EOF
provider_installation {
  direct {}
}
EOF
	output=$(
		cd "$dir" || exit 1
		unset TF_PLUGIN_CACHE_DIR TF_DATA_DIR TF_CLI_ARGS TF_CLI_ARGS_init
		TF_CLI_CONFIG_FILE=$work/$name.tfrc TOFU_CLI_CONFIG_FILE=$work/$name.tfrc TF_IN_AUTOMATION=1 \
			"$cli" init -input=false -no-color 2>&1
	)
	status=$?
	found=$(printf '%s\n' "$output" | grep -E "$line" | head -n 1)
	if [ "$status" -ne 0 ] || [ -z "$found" ]; then
		echo "$name: $cli init did not install muster-io/muster v$version as signed (exit $status):" >&2
		printf '%s\n' "$output" | sed 's/^/    /' >&2
		if printf '%s\n' "$output" | grep -q 'Signature validation was skipped'; then
			echo "$name: the OpenTofu Registry has no signing key for muster-io/muster" >&2
		fi
		return 1
	fi
	if [ -n "$key_id" ]; then
		ids=$(printf '%s\n' "$found" | sed -E 's/.*key ID ([^)]*)\)$/\1/' | tr -d ' ' | tr ',' '\n' | tr 'a-f' 'A-F')
		if ! printf '%s\n' "$ids" | grep -qx -- "$key_id"; then
			echo "$name: signed with another key than the long key ID $key_id of KEY_ID: $found" >&2
			return 1
		fi
	fi
	printf '%-10s %s\n' "$name:" "$found"
}

failed=
install terraform "$terraform" TERRAFORM "$terraform_line" || failed="$failed terraform"
install tofu "$tofu" TOFU "$tofu_line" || failed="$failed tofu"
if [ -n "$failed" ]; then
	echo "failed:$failed" >&2
	exit 1
fi
