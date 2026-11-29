// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	helperresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/muster-io/terraform-provider-muster/internal/acctest"
	"github.com/muster-io/terraform-provider-muster/internal/client"
	"github.com/muster-io/terraform-provider-muster/internal/client/gen"
	"github.com/muster-io/terraform-provider-muster/internal/provider"
)

func TestTeamMemberResource_lifecycle(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_team_member", f)
	team := f.putTeam(teamConfig)
	alice, bob := f.addUser("alice", "", "active"), f.addUser("bob", "", "active")
	cfg := map[string]any{"team_id": team, "user_id": alice}
	state, diags := h.create(cfg)
	mustOK(t, diags)
	if w := f.lastWrite(http.MethodPost); jsonText(t, w.body) != fmt.Sprintf(`{"user_id":%q}`, alice) {
		t.Fatalf("add %+v", w)
	}
	if got := f.sources(team, alice); got != "by_hand" {
		t.Fatalf("alice %s", got)
	}
	refreshed, diags := h.read(state)
	mustOK(t, diags)
	if !refreshed.Raw.Equal(state.Raw) {
		t.Fatalf("refreshed %v", refreshed.Raw)
	}

	// A User already added by hand is taken over as is.
	writes := f.writeCount()
	_, diags = h.create(cfg)
	mustOK(t, diags)
	if f.writeCount() != writes+1 || f.sources(team, alice) != "by_hand" {
		t.Fatalf("the second addition changed alice: %s", f.sources(team, alice))
	}

	// Removed by hand in Muster: the refresh removes the resource, and the next apply adds the User again.
	f.setSources(team, alice, "idp")
	gone, diags := h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("a User in the Team only through the identity provider kept the resource")
	}
	state, diags = h.create(cfg)
	mustOK(t, diags)
	if got := f.sources(team, alice); got != "by_hand+idp" {
		t.Fatalf("alice %s", got)
	}
	updated, diags := h.update(state, cfg)
	mustOK(t, diags)
	if !updated.Raw.Equal(state.Raw) {
		t.Fatalf("updated %v", updated.Raw)
	}

	// The destroy takes away only the addition by hand: the identity provider keeps alice in, and bob is untouched.
	f.setSources(team, bob, "idp")
	mustOK(t, h.delete(state))
	if f.sources(team, alice) != "idp" || f.sources(team, bob) != "idp" {
		t.Fatalf("alice %s, bob %s", f.sources(team, alice), f.sources(team, bob))
	}
	mustOK(t, h.delete(state))
	gone, diags = h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("a User without the addition by hand kept the resource")
	}

	// A Team gone removes the resource.
	f.remove(team)
	gone, diags = h.read(state)
	mustOK(t, diags)
	if !gone.Raw.IsNull() {
		t.Fatal("the member of a deleted Team stayed in the state")
	}
}

func TestTeamMemberResource_errors(t *testing.T) {
	f := newFakeTeams(t)
	h := fakeHarness(t, "muster_team_member", f)
	team := f.putTeam(teamConfig)
	_, diags := h.create(map[string]any{"team_id": team, "user_id": "SR00000000NONE"})
	errorAt(t, diags, path.Root("user_id"), "invalid_format")
	alice := f.addUser("alice", "", "active")
	state, diags := h.create(map[string]any{"team_id": team, "user_id": alice})
	mustOK(t, diags)
	f.failNext(http.MethodGet, "/teams/", http.StatusForbidden, "forbidden", "")
	_, diags = h.read(state)
	hasError(t, diags, fmt.Sprintf(`Cannot read Team member "%s of %s"`, alice, team))
	f.failNext(http.MethodDelete, "/teams/", http.StatusForbidden, "forbidden", "")
	hasError(t, h.delete(state), "Muster answered 403")

	// Imported by <team id>/<user id>; another form is refused.
	imported, diags := h.importAndRead(team + "/" + alice)
	mustOK(t, diags)
	if !imported.Raw.Equal(state.Raw) {
		t.Fatalf("imported %v, created %v", imported.Raw, state.Raw)
	}
	for _, id := range []string{team, team + "/", "/" + alice, team + "/" + alice + "/x"} {
		_, diags = h.importAndRead(id)
		hasError(t, diags, "is not <team id>/<user id>")
	}
}

// The acceptance tests, against muster dev and its fake OIDC server.

// fakeOIDC is the fake identity provider of muster dev, which the demo OIDC settings sign in through.
const fakeOIDC = "http://127.0.0.1:18090"

// oidcSignIn signs a person in through the fake identity provider of muster dev, as a browser does: it scripts whom
// the fake approves next, starts the sign-in at Muster, follows the authorization URL to the fake and its redirect
// back to Muster's callback with the cookies of the start, and fails unless the sign-in lands on the start page.
// Muster creates the account at the first sign-in; the groups decide the Teams of the identity provider entries.
func oidcSignIn(t *testing.T, login string, groups ...string) {
	t.Helper()
	person, err := json.Marshal(map[string]any{"sub": "tf-acc-" + login, "preferred_username": login, "name": login,
		"email": login + "@example.org", "groups": groups})
	if err != nil {
		t.Fatal(err)
	}
	if a := oidcCall(t, http.MethodPost, fakeOIDC+"/_fake/next-user", person, nil); a.status/100 != 2 {
		t.Fatalf("next-user answered %d", a.status)
	}
	base := strings.TrimSuffix(os.Getenv(provider.EndpointEnv), "/")
	start := oidcCall(t, http.MethodGet, base+"/api/v1/sessions/oidc/start", nil, nil)
	if start.status != http.StatusFound || start.location == "" {
		t.Fatalf("the start of the sign-in answered %d", start.status)
	}
	idp := oidcCall(t, http.MethodGet, start.location, nil, nil)
	callback, err := url.Parse(idp.location)
	if idp.status != http.StatusFound || err != nil {
		t.Fatalf("the fake identity provider answered %d", idp.status)
	}
	done := oidcCall(t, http.MethodGet, base+callback.RequestURI(), nil, start.cookies)
	if done.status != http.StatusFound || done.location != "/" {
		t.Fatalf("%s's sign-in answered %d and ended at %q", login, done.status, done.location)
	}
}

// oidcAnswer is what a sign-in needs of an answer: its status, where it redirects and the cookies it sets.
type oidcAnswer struct {
	status   int
	location string
	cookies  []*http.Cookie
}

// oidcCall sends one request without following a redirect, as a step of a browser's sign-in.
func oidcCall(t *testing.T, method, target string, body []byte, cookies []*http.Cookie) oidcAnswer {
	t.Helper()
	//nolint:gosec // G704: the target is muster dev or its fake identity provider, on fixed loopback addresses
	req, err := http.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value}) //nolint:gosec // G124: a request cookie carries no attributes
	}
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := browser.Do(req) //nolint:gosec // G704: as above, a fixed loopback address of the tests
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return oidcAnswer{status: resp.StatusCode, location: resp.Header.Get("Location"), cookies: resp.Cookies()}
}

// userByLogin is the id of the User with the login, deleted when the test ends.
func userByLogin(t *testing.T, c *client.Client, login string) string {
	t.Helper()
	resp, err := c.ListUsersWithResponse(t.Context(), &gen.ListUsersParams{Q: &login})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	for _, u := range resp.JSON200.Items {
		if u.Login == login {
			t.Cleanup(func() {
				_, _ = c.DeleteUserWithResponse(cleanupContext(), u.Id, &gen.DeleteUserParams{})
			})
			return u.Id
		}
	}
	t.Fatalf("no User %s", login)
	return ""
}

// enableOIDC turns on the OIDC settings of muster dev with the Role responder for everyone, and puts them back when
// the test ends.
func enableOIDC(t *testing.T, c *client.Client) {
	t.Helper()
	keepOidcSettings(t, c)
	changeOidcSettings(t, c, func(in *gen.OidcSettingsInput) {
		in.Enabled = true
		in.UnmatchedRole = gen.OidcUnmatchedRoleResponder
	})
}

// teamUsers are the people of the Team by their login with their sources, such as "alice:by_hand+idp bob:idp", by
// login.
func teamUsers(t *testing.T, c *client.Client, team string, logins map[string]string) string {
	t.Helper()
	resp, err := c.ListTeamUsersWithResponse(cleanupContext(), team)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
	var out []string
	for _, u := range resp.JSON200.Items {
		name := u.User.Id
		if l, ok := logins[u.User.Id]; ok {
			name = l
		}
		sources := make([]string, len(u.Sources))
		for i, s := range u.Sources {
			sources[i] = string(s)
		}
		slices.Sort(sources)
		out = append(out, name+":"+strings.Join(sources, "+"))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func expectTeamUsers(t *testing.T, c *client.Client, team *string, logins map[string]string,
	want string) helperresource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := teamUsers(t, c, *team, logins); got != want {
			return fmt.Errorf("the Team's people are %q, want %q", got, want)
		}
		return nil
	}
}

func addByHand(t *testing.T, c *client.Client, team, user string) {
	t.Helper()
	resp, err := c.AddTeamUserWithResponse(t.Context(), team, gen.TeamUserAdd{UserId: user})
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

func removeByHand(t *testing.T, c *client.Client, team, user string) {
	t.Helper()
	resp, err := c.RemoveTeamUserWithResponse(t.Context(), team, user)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, resp.HTTPResponse, resp.Body)
}

// memberHCL is a muster_team_member of the Team this for the User id.
func memberHCL(key, user string) string {
	return fmt.Sprintf(`
resource "muster_team_member" %q {
  team_id = muster_team.this.id
  user_id = %q
}
`, key, user)
}

// TestAccTeamMember_identityProvider: with alice added by muster_team_member and bob in the Team through its
// identity provider entry, matched at his sign-in through the fake OIDC server, an apply and a destroy of alice's
// resource leave bob in the Team; alice, also matched by the identity provider, stays with the source idp after her
// resource is destroyed; carol, added by hand through the API, is untouched, and a muster_team_member of her takes the
// addition over without a change; removing alice's addition through the API makes the next plan add her again
// (C-33.FR-15, AC-10).
func TestAccTeamMember_identityProvider(t *testing.T) {
	c := accTest(t)
	enableOIDC(t, c)
	suffix := randomString(6)
	group := "tf-acc-teams/payments-" + suffix
	aliceLogin, bobLogin := "tf-acc-alice-"+suffix, "tf-acc-bob-"+suffix
	oidcSignIn(t, aliceLogin, "oncall")
	alice := userByLogin(t, c, aliceLogin)
	carol := createUser(t, c, "tf-acc-carol")
	var team, bob string
	deleteTeamLater(t, c, &team)
	logins := map[string]string{alice: "alice", carol: "carol"}
	slug := "tf-acc-" + suffix
	base := acctest.ProviderConfig + teamHCL("tf-acc "+slug, slug, fmt.Sprintf(`
  idp_entries = [{ group = "tf-acc-teams/payments-%s/*" }]
`, suffix))
	withAlice := base + memberHCL("alice", alice)
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &team),
		Steps: []helperresource.TestStep{
			{
				Config: withAlice,
				Check: helperresource.ComposeTestCheckFunc(captureID(teamResource, &team),
					expectTeamUsers(t, c, &team, logins, "alice:by_hand")),
			},
			{
				// bob and alice sign in with a group under the entry; carol is added by hand in Muster.
				PreConfig: func() {
					oidcSignIn(t, bobLogin, "oncall", group+"/oncall")
					bob = userByLogin(t, c, bobLogin)
					logins[bob] = "bob"
					oidcSignIn(t, aliceLogin, "oncall", group)
					addByHand(t, c, team, carol)
				},
				Config: withAlice,
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				Check: expectTeamUsers(t, c, &team, logins, "alice:by_hand+idp bob:idp carol:by_hand"),
			},
			{
				Config: base,
				Check:  expectTeamUsers(t, c, &team, logins, "alice:idp bob:idp carol:by_hand"),
			},
			{
				Config: withAlice + memberHCL("carol", carol),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("muster_team_member.alice", plancheck.ResourceActionCreate),
					plancheck.ExpectResourceAction("muster_team_member.carol", plancheck.ResourceActionCreate),
				}},
				Check: expectTeamUsers(t, c, &team, logins, "alice:by_hand+idp bob:idp carol:by_hand"),
			},
			{
				PreConfig: func() { removeByHand(t, c, team, alice) },
				Config:    withAlice + memberHCL("carol", carol),
				ConfigPlanChecks: helperresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("muster_team_member.alice", plancheck.ResourceActionCreate),
					plancheck.ExpectResourceAction("muster_team_member.carol", plancheck.ResourceActionNoop),
				}},
				Check: expectTeamUsers(t, c, &team, logins, "alice:by_hand+idp bob:idp carol:by_hand"),
			},
			{
				Config: withAlice,
				Check:  expectTeamUsers(t, c, &team, logins, "alice:by_hand+idp bob:idp"),
			},
		},
	})
}

// TestAccTeamMember_import: imported by <team id>/<user id>, a member plans without changes; an id of another form
// fails the import (C-33.FR-9, AC-7).
func TestAccTeamMember_import(t *testing.T) {
	c := accTest(t)
	user := createUser(t, c, "tf-acc-member")
	slug := "tf-acc-" + randomString(8)
	var team string
	deleteTeamLater(t, c, &team)
	config := acctest.ProviderConfig + teamHCL("tf-acc "+slug, slug, "") + memberHCL("this", user)
	member := "muster_team_member.this"
	id := func(*terraform.State) (string, error) { return team + "/" + user, nil }
	helperresource.Test(t, helperresource.TestCase{
		ProtoV6ProviderFactories: acctest.ProtoV6ProviderFactories,
		CheckDestroy:             teamGone(c, &team),
		Steps: []helperresource.TestStep{
			{Config: config, Check: captureID(teamResource, &team)},
			{Config: config, ResourceName: member, ImportState: true, ImportStateIdFunc: id,
				ImportStateKind: helperresource.ImportBlockWithID},
			{Config: config, ResourceName: member, ImportState: true, ImportStateIdFunc: id, ImportStateVerify: true,
				ImportStateVerifyIdentifierAttribute: "user_id"},
			{Config: config, ResourceName: member, ImportState: true, ImportStateId: user,
				ExpectError: spaced("is not <team id>/<user id>")},
		},
	})
}
