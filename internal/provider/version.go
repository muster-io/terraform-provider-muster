// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"

	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
)

// MinimumMusterVersion is the oldest Muster this provider works with: the release that carries managed_by.
const MinimumMusterVersion = "0.2.0"

// Service accounts can read upgrade status. Only interactive sessions can use /me.
func profilesReady(ctx context.Context, c *client.Client, diags *diag.Diagnostics) bool {
	return profileActivation(ctx, c, false, diags)
}

// A Route without visible profile data can use the old owner update only
// when the upgrade endpoint itself is absent. A denied read is ambiguous.
func profileActivation(ctx context.Context, c *client.Client, allowAbsent bool, diags *diag.Diagnostics) bool {
	if diags.HasError() {
		return false
	}
	r, err := c.GetMessageProfileUpgradeStatusWithResponse(ctx)
	if err == nil {
		err = client.CheckResponse(r.HTTPResponse, r.Body)
	}
	if err != nil {
		switch client.StatusOf(err) {
		case http.StatusNotFound, http.StatusNotImplemented:
			if allowAbsent {
				return false
			}
			diags.AddError("Muster does not support Message profiles",
				"Upgrade this server before managing Message profiles. Other configuration still works with Muster 0.2.0 or newer.")
		default:
			diags.Append(Object{Kind: "Message profile upgrade", Name: c.Endpoint}.ErrorDiagnostics(ctx, "read", err)...)
		}
		return false
	}
	if r.JSON200 == nil || r.JSON200.Phase != gen.MessageProfileUpgradeStatusPhaseActive {
		diags.AddError("Message profiles are not active", "Wait for the upgrade to finish, then run a new plan.")
		return false
	}
	return true
}

// The upgrade endpoint checks system-status:read. Only the catalogue
// establishes that this credential can read a newly created profile.
func profileCatalogue(ctx context.Context, c *client.Client, diags *diag.Diagnostics) *gen.MessageProfileList {
	if diags.HasError() {
		return nil
	}
	r, err := c.ListMessageProfilesWithResponse(ctx, &gen.ListMessageProfilesParams{Limit: new(1)})
	if err == nil {
		err = client.CheckResponse(r.HTTPResponse, r.Body)
	}
	if err != nil {
		diags.Append(Object{Kind: "Message profile catalogue", Name: c.Endpoint}.ErrorDiagnostics(ctx, "read", err)...)
		return nil
	}
	if r.JSON200 == nil || r.JSON200.DefaultMessageProfileId == "" {
		diags.AddError("Missing Message profile catalogue", "Check message-profiles:read and run a new plan.")
		return nil
	}
	return r.JSON200
}

var releaseVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// parseRelease returns the numbers of a release version MAJOR.MINOR.PATCH, with an optional leading v; anything else,
// such as a pre-release, a build suffix or the version of a development build, is not a release.
func parseRelease(version string) ([3]int, bool) {
	m := releaseVersion.FindStringSubmatch(strings.TrimSpace(version))
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := range out {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

func olderThan(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// checkVersion compares the version Muster reports with MinimumMusterVersion: an older release is an error, a version
// that is not a release passes with a warning.
func checkVersion(endpoint, reported string) diag.Diagnostics {
	var diags diag.Diagnostics
	minimum, _ := parseRelease(MinimumMusterVersion)
	version, ok := parseRelease(reported)
	if !ok {
		diags.AddWarning("Muster's version cannot be compared",
			fmt.Sprintf("Muster at %s reports the version %q, which is not a release version MAJOR.MINOR.PATCH, as a "+
				"development build reports. The provider works with Muster %s or newer and cannot tell whether this "+
				"build is; it goes on.", endpoint, reported, MinimumMusterVersion))
		return diags
	}
	if olderThan(version, minimum) {
		normalized := strings.TrimPrefix(strings.TrimSpace(reported), "v")
		diags.AddError(
			fmt.Sprintf("Muster %s is older than %s, the oldest version this provider works with", normalized,
				MinimumMusterVersion),
			fmt.Sprintf("Upgrade Muster at %s to %s or newer.", endpoint, MinimumMusterVersion))
	}
	return diags
}
