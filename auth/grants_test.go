package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/pkg/storage"
)

// grantAdmin is the administrator the config of grantServer names.
const grantAdmin = "admin@example.com"

// grantAccess is the access the grant tests' servers are configured with.
func grantAccess() AccessConfig {
	return AccessConfig{
		Admins:  Grants{{Emails: []string{grantAdmin}}},
		Viewers: Grants{{Domains: []string{"example.com"}, Paths: []string{"/docs/"}}},
	}
}

func grantServer(t *testing.T, strg storage.Storage, secret string, issuer *authtest.Issuer) (*Authenticator, *httptest.Server) {
	t.Helper()
	return realmServerOn(t, strg, func(c *Config) {
		c.Secret = authtest.Ref(t, secret)
		c.Access = grantAccess()
		idp := testOIDCProvider(c, "idp", issuer)
		idp.GroupsClaim = "groups"
		c.Providers = []ProviderConfig{idp, testOIDCProvider(c, "plain", issuer), {Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}}
	})
}

func editorOf(paths ...string) func(emails ...string) NewGrantRequest {
	return func(emails ...string) NewGrantRequest {
		return NewGrantRequest{Role: "editor", Grant: Grant{Emails: emails, Paths: paths}}
	}
}

func TestGrantStore(t *testing.T) {
	strg := newStorage(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		// replicas that listen for nobody: a goroutine waiting on a socket
		// keeps the bubble's clock from moving
		replica := func() *Authenticator {
			return startServer(t, strg, Config{
				ExternalURL: "https://realm.example",
				Access:      grantAccess(),
				Providers:   []ProviderConfig{{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}},
			})
		}
		a := replica()
		grants := a.Grants()

		added, err := grants.Add(ctx, NewGrantRequest{Role: "editor", Grant: Grant{
			Emails: []string{"dev@other.io"}, Groups: []string{"gh:Example-Org/Release"}, Paths: []string{"prod", "/staging/"},
		}}, grantAdmin)
		if err != nil {
			t.Fatal(err)
		}
		want := StoredGrant{ID: added.ID, Role: "editor", Grant: Grant{
			Emails: []string{"dev@other.io"}, Groups: []string{"gh:example-org/release"}, Paths: []string{"/prod/", "/staging/"},
		}, CreatedAt: added.CreatedAt, CreatedBy: grantAdmin}
		if len(added.ID) != 16 || added.CreatedAt.IsZero() || !reflect.DeepEqual(added, want) {
			t.Fatalf("Add = %+v, want %+v, with an ID and a time", added, want)
		}
		// the next grant is newer, so that List's order is the order they were added
		time.Sleep(time.Second)
		// "/" covers every chamber, as it does in the config
		everywhere, err := grants.Add(ctx, NewGrantRequest{Role: "viewer", Grant: Grant{Domains: []string{"partner.io"}, Paths: []string{"/prod/", "/"}}}, grantAdmin)
		if err != nil || everywhere.Paths != nil {
			t.Fatalf("Add with \"/\" = %+v, %v, want no paths", everywhere, err)
		}

		page := logOf(t, a)
		if got := kinds(page); len(got) < 2 || !slices.Equal(got[:2], []string{"grantAdded", "grantAdded"}) {
			t.Fatalf("log = %q, want two grantAdded entries first", got)
		}
		if e := page.Entries[1]; e.Grant == nil || !reflect.DeepEqual(*e.Grant, added) || e.Actor != grantAdmin {
			t.Errorf("grantAdded entry = %+v (grant %+v), want %+v by %s", e, e.Grant, added, grantAdmin)
		}

		// another replica lists them, oldest first, then the config's grants
		other := replica()
		list, err := other.Grants().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wantList := []ListedGrant{
			{Source: GrantStored, ID: added.ID, Role: "editor", Grant: added.Grant, CreatedAt: added.CreatedAt, CreatedBy: grantAdmin},
			{Source: GrantStored, ID: everywhere.ID, Role: "viewer", Grant: everywhere.Grant, CreatedAt: everywhere.CreatedAt, CreatedBy: grantAdmin},
			{Source: GrantFromConfig, Role: "admin", Grant: Grant{Emails: []string{grantAdmin}}},
			{Source: GrantFromConfig, Role: "viewer", Grant: Grant{Domains: []string{"example.com"}, Paths: []string{"/docs/"}}},
		}
		if !reflect.DeepEqual(list, wantList) {
			t.Errorf("List =\n%+v\nwant\n%+v", list, wantList)
		}

		if err := other.Grants().Remove(ctx, added.ID, grantAdmin); err != nil {
			t.Fatal(err)
		}
		if e := logOf(t, a).Entries[0]; e.Kind != EntryGrantRemoved || e.Grant == nil || e.Grant.ID != added.ID || e.Actor != grantAdmin {
			t.Errorf("newest entry = %+v, want grantRemoved of %s by %s", e, added.ID, grantAdmin)
		}
		if list, err := grants.List(ctx); err != nil || len(list) != 3 || list[0].ID != everywhere.ID {
			t.Errorf("List after a removal = %+v, %v, want the other stored grant first", list, err)
		}
		var nf *storage.NotFoundError
		if err := grants.Remove(ctx, added.ID, grantAdmin); !errors.As(err, &nf) {
			t.Errorf("Remove of a removed grant = %v, want not found", err)
		}
	})
}

// TestGrantStoreListOrder: List puts the oldest stored grant first, and orders
// those stored at the same moment, as a coarse clock (Windows') stamps grants
// stored back to back, by ID.
func TestGrantStoreListOrder(t *testing.T) {
	strg := newStorage(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		a := startServer(t, strg, Config{})
		add := func(email string) string {
			t.Helper()
			g, err := a.Grants().Add(ctx, editorOf()(email), grantAdmin)
			if err != nil {
				t.Fatal(err)
			}
			return g.ID
		}
		oldest := add("a@other.io")
		time.Sleep(time.Second)
		// no sleep: these share a moment
		tied := []string{add("b@other.io"), add("c@other.io"), add("d@other.io")}
		slices.Sort(tied)
		time.Sleep(time.Second)
		newest := add("e@other.io")

		list, err := a.Grants().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, g := range list {
			got = append(got, g.ID)
		}
		if want := slices.Concat([]string{oldest}, tied, []string{newest}); !slices.Equal(got, want) {
			t.Errorf("List = %q, want %q", got, want)
		}
	})
}

func TestGrantStoreTrims(t *testing.T) {
	a := startServer(t, newStorage(t), Config{})
	g, err := a.Grants().Add(context.Background(), NewGrantRequest{Role: "viewer", Grant: Grant{Emails: []string{" dev@other.io "}, Domains: []string{"partner.io\n"}}}, "admin")
	if err != nil || !slices.Equal(g.Emails, []string{"dev@other.io"}) || !slices.Equal(g.Domains, []string{"partner.io"}) {
		t.Errorf("Add = %+v, %v, want its values trimmed", g, err)
	}
}

// TestGrantStoreListsWhatCounts: a stored grant of a role realm never
// stores gives nothing, and is not listed.
func TestGrantStoreListsWhatCounts(t *testing.T) {
	strg := newStorage(t)
	a := startServer(t, strg, Config{})
	writeEntry(t, strg, Entry{Seq: logOf(t, a).Newest.Seq + 1, Actor: "attacker", Kind: EntryGrantAdded,
		Grant: &StoredGrant{ID: "feedfacefeedface", Role: "admin", Grant: Grant{Emails: []string{"mallory@other.io"}}}}, authtest.Secret)
	if list, err := a.Grants().List(context.Background()); err != nil || len(list) != 0 {
		t.Errorf("List = %+v, %v, want nothing", list, err)
	}
}

// TestStoredGrantOnAPathWithWhitespace checks that a grant stored when paths
// could hold whitespace still gives its role on its other paths, and can be
// listed and removed.
func TestStoredGrantOnAPathWithWhitespace(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	a := startServer(t, strg, Config{})
	old := StoredGrant{ID: "feedfacefeedface", Role: "editor", Grant: Grant{Emails: []string{"dev@other.io"}, Paths: []string{"/prod/", "/my app/"}}}
	writeEntry(t, strg, Entry{Seq: logOf(t, a).Newest.Seq + 1, Actor: grantAdmin, Kind: EntryGrantAdded, Grant: &old}, authtest.Secret)

	if list, err := a.Grants().List(ctx); err != nil || len(list) != 1 || list[0].ID != old.ID {
		t.Fatalf("List = %+v, %v, want the grant", list, err)
	}
	if got := roleGrantsOf(map[string]StoredGrant{old.ID: old}); len(got) != 1 || got[0].role != RoleEditor {
		t.Errorf("roleGrantsOf = %+v, want its editor role", got)
	}
	if err := a.Grants().Remove(ctx, old.ID, grantAdmin); err != nil {
		t.Errorf("Remove: %v", err)
	}
}

// TestGrantStoreRefuses refuses what a config would refuse, and what a
// stored grant may not be.
func TestGrantStoreRefuses(t *testing.T) {
	ctx := context.Background()
	private := authtest.Secret
	a, _ := grantServer(t, newStorage(t), private, authtest.NewIssuer(t, ""))
	someone := Grant{Emails: []string{"dev@other.io"}}
	tests := []struct {
		name string
		req  NewGrantRequest
		want string
	}{
		{"the admin role", NewGrantRequest{Role: "admin", Grant: someone}, "admin"},
		{"no role", NewGrantRequest{Grant: someone}, "role"},
		{"a role realm does not have", NewGrantRequest{Role: "owner", Grant: someone}, "role"},
		{"nobody", NewGrantRequest{Role: "viewer", Grant: Grant{Paths: []string{"/prod/"}}}, "names nobody"},
		{"an empty email", NewGrantRequest{Role: "viewer", Grant: Grant{Emails: []string{"dev@other.io", ""}}}, "emails"},
		{"a blank domain", NewGrantRequest{Role: "viewer", Grant: Grant{Domains: []string{" "}}}, "domains"},
		{"an empty organization", NewGrantRequest{Role: "viewer", Grant: Grant{GitHubOrgs: []string{""}}}, "githubOrgs"},
		{"empty paths", NewGrantRequest{Role: "viewer", Grant: Grant{Emails: someone.Emails, Paths: []string{}}}, "paths is empty"},
		{"a path with whitespace", NewGrantRequest{Role: "viewer", Grant: Grant{Emails: someone.Emails, Paths: []string{"/prod/", "/my app/"}}}, "whitespace"},
		{"a group of no provider", NewGrantRequest{Role: "viewer", Grant: Grant{Groups: []string{"okta:release"}}}, "names no provider"},
		{"a group of a provider without groups", NewGrantRequest{Role: "viewer", Grant: Grant{Groups: []string{"plain:release"}}}, "groupsClaim"},
		{"a GitHub group that is not a team", NewGrantRequest{Role: "viewer", Grant: Grant{Groups: []string{"gh:example-org"}}}, "not a GitHub team"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := a.Grants().Add(ctx, tt.req, grantAdmin)
			if !errors.Is(err, ErrInvalidGrant) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Add = %v, want an invalid grant naming %q", err, tt.want)
			}
		})
	}
	if got := kinds(logOf(t, a)); slices.Contains(got, "grantAdded") {
		t.Errorf("log = %q, want no grant added", got)
	}
}

// TestStoredGrantRoles signs users in with stored grants, which add to the
// config's, and follows them as they are added and removed on another
// replica.
func TestStoredGrantRoles(t *testing.T) {
	ctx := context.Background()
	private := authtest.Secret
	issuer := authtest.NewIssuer(t, "")
	strg := newStorage(t)
	a, srv := grantServer(t, strg, private, issuer)
	other, _ := grantServer(t, strg, private, issuer)

	signIn := func(t *testing.T, email string, groups ...string) (*http.Client, int) {
		t.Helper()
		issuer.SignInAs(email, true)
		if groups != nil {
			issuer.SetClaim("groups", groups)
			defer issuer.SetClaim("groups", nil)
		}
		browser := authtest.Browser(t)
		status, _ := get(t, browser, srv.URL+"/v1/auth/login/idp")
		return browser, status
	}
	whoami := func(t *testing.T, browser *http.Client) string {
		t.Helper()
		_, body := get(t, browser, srv.URL+"/whoami")
		return body
	}
	// what a replica reads when it last read the log longer ago than this
	// replica's requests read it again
	stale := func() { age(a.log, keyRefreshInterval) }

	if _, status := signIn(t, "dev@other.io"); status != http.StatusForbidden {
		t.Fatalf("sign-in before any grant = %d, want %d", status, http.StatusForbidden)
	}
	dev, err := other.Grants().Add(ctx, editorOf("/prod/")("dev@other.io"), grantAdmin)
	if err != nil {
		t.Fatal(err)
	}
	stale()
	devBrowser, status := signIn(t, "dev@other.io")
	if status != http.StatusOK {
		t.Fatalf("sign-in with a stored grant = %d, want %d", status, http.StatusOK)
	}
	if got := whoami(t, devBrowser); got != "dev@other.io none idp [{/prod/ editor}]" {
		t.Errorf("whoami = %q, want an editor of /prod/", got)
	}

	t.Run("they add to the config's grants", func(t *testing.T) {
		if _, err := other.Grants().Add(ctx, NewGrantRequest{Role: "editor", Grant: Grant{Domains: []string{"example.com"}, Paths: []string{"/prod/"}}}, grantAdmin); err != nil {
			t.Fatal(err)
		}
		stale()
		browser, status := signIn(t, "someone@example.com")
		if got := whoami(t, browser); status != http.StatusOK || got != "someone@example.com none idp [{/docs/ viewer} {/prod/ editor}]" {
			t.Errorf("sign-in = %d, whoami = %q, want a viewer of /docs/ and an editor of /prod/", status, got)
		}
	})

	t.Run("a group", func(t *testing.T) {
		if _, err := other.Grants().Add(ctx, NewGrantRequest{Role: "viewer", Grant: Grant{Groups: []string{"idp:release"}}}, grantAdmin); err != nil {
			t.Fatal(err)
		}
		stale()
		browser, status := signIn(t, "member@other.io", "unrelated", "release")
		if got := whoami(t, browser); status != http.StatusOK || got != "member@other.io viewer idp" {
			t.Fatalf("sign-in = %d, whoami = %q, want a viewer", status, got)
		}
		if s := sessionOf(t, a, browser, srv); !slices.Equal(s.Groups, []string{"release"}) {
			t.Errorf("session groups = %q, want the one a stored grant names", s.Groups)
		}
	})

	t.Run("an idle replica waits for the read in progress", func(t *testing.T) {
		// another request is reading a log this replica last read longer
		// ago than stored grants count for
		age(a.log, keyCacheTTL)
		if err := a.log.lock(ctx); err != nil {
			t.Fatal(err)
		}
		got := make(chan string)
		go func() { got <- whoami(t, devBrowser) }()
		select {
		case who := <-got:
			a.log.mu.Release(1)
			t.Fatalf("whoami = %q while the log is being read, want it to wait", who)
		case <-time.After(100 * time.Millisecond):
		}
		a.log.mu.Release(1)
		if who := <-got; who != "dev@other.io none idp [{/prod/ editor}]" {
			t.Errorf("whoami = %q, want an editor of /prod/", who)
		}
	})

	t.Run("removed on another replica", func(t *testing.T) {
		if err := other.Grants().Remove(ctx, dev.ID, grantAdmin); err != nil {
			t.Fatal(err)
		}
		// a replica that read the log less than keyRefreshInterval ago
		// does not read it again
		if got := whoami(t, devBrowser); got != "dev@other.io none idp [{/prod/ editor}]" {
			t.Errorf("whoami just after = %q, want the role as last read", got)
		}
		stale()
		if got := whoami(t, devBrowser); got != "nobody" {
			t.Errorf("whoami once the log is read again = %q, want nobody", got)
		}
	})

	t.Run("an admin grant is ignored", func(t *testing.T) {
		// signed with the server secret's key, which a server never does
		writeEntry(t, strg, Entry{Seq: logOf(t, a).Newest.Seq + 1, Time: dev.CreatedAt, Actor: "attacker", Kind: EntryGrantAdded,
			Grant: &StoredGrant{ID: "feedfacefeedface", Role: "admin", Grant: Grant{Emails: []string{"mallory@other.io"}}}}, private)
		stale()
		if _, status := signIn(t, "mallory@other.io"); status != http.StatusForbidden {
			t.Errorf("sign-in = %d, want %d", status, http.StatusForbidden)
		}
	})

	t.Run("a replica that cannot read the log for long ignores them", func(t *testing.T) {
		member, status := signIn(t, "member@other.io", "release")
		if status != http.StatusOK {
			t.Fatalf("sign-in = %d", status)
		}
		someone, _ := signIn(t, "someone@example.com")
		failing := &failingGets{Storage: strg}
		a.log.strg = failing
		age(a.log, keyRefreshInterval)
		if got := whoami(t, member); got != "member@other.io viewer idp" {
			t.Errorf("whoami of a view younger than keyCacheTTL = %q, want the stored grant", got)
		}
		age(a.log, keyCacheTTL)
		if got := whoami(t, member); got != "nobody" {
			t.Errorf("whoami = %q, want nobody", got)
		}
		if got := whoami(t, someone); got != "someone@example.com none idp [{/docs/ viewer}]" {
			t.Errorf("whoami = %q, want the config's grant alone", got)
		}
		// one failed read, then none until keyRefreshInterval has passed
		if n := failing.gets.Load(); n != 1 {
			t.Errorf("reads of the failing log = %d, want 1", n)
		}
		a.log.strg = strg
	})

	t.Run("a replica with another secret ignores them", func(t *testing.T) {
		// the log fails its checks there, from the first entry
		_, unsignedSrv := grantServer(t, strg, authtest.NewSecret(t), issuer)
		issuer.SignInAs("someone@example.com", true)
		browser := authtest.Browser(t)
		if status, _ := get(t, browser, unsignedSrv.URL+"/v1/auth/login/idp"); status != http.StatusOK {
			t.Fatalf("sign-in = %d", status)
		}
		if _, got := get(t, browser, unsignedSrv.URL+"/whoami"); got != "someone@example.com none idp [{/docs/ viewer}]" {
			t.Errorf("whoami = %q, want only the config's grant", got)
		}
	})
}

// TestGitHubTeamsOfStoredGrants: a GitHub sign-in reads teams when a
// stored grant names one, though no grant in the config does.
func TestGitHubTeamsOfStoredGrants(t *testing.T) {
	ctx := context.Background()
	const emails = `[{"email":"octo@other.io","primary":true,"verified":true}]`
	a, srv := realmServer(t, func(c *Config) {
		c.Access = AccessConfig{Viewers: Grants{{GitHubOrgs: []string{"example-org"}}}}
		c.Providers = []ProviderConfig{{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}}
	})
	signIn := func(gh *httptest.Server) (*http.Client, string) {
		useFakeGitHub(a, "gh", gh)
		browser := authtest.Browser(t)
		if status, _ := get(t, browser, srv.URL+"/v1/auth/login/gh"); status != http.StatusOK {
			t.Fatalf("sign-in = %d", status)
		}
		_, who := get(t, browser, srv.URL+"/whoami")
		return browser, who
	}
	// teams cannot be read from this one: a sign-in that read them would fail
	if _, who := signIn(fakeGitHub(t, emails, `[{"login":"example-org"}]`)); who != "octo@other.io viewer gh" {
		t.Fatalf("whoami = %q, want a viewer", who)
	}
	if _, err := a.Grants().Add(ctx, NewGrantRequest{Role: "editor", Grant: Grant{Groups: []string{"gh:example-org/release"}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	browser, who := signIn(fakeGitHub(t, emails, `[{"login":"example-org"}]`, `[{"slug":"release","name":"Release","organization":{"login":"Example-Org"}}]`))
	if who != "octo@other.io editor gh" {
		t.Errorf("whoami = %q, want an editor", who)
	}
	if s := sessionOf(t, a, browser, srv); !slices.Equal(s.Groups, []string{"example-org/release"}) {
		t.Errorf("session groups = %q, want the team", s.Groups)
	}
}

// TestGrantsInCheckpointsAndRepairs: checkpoints hold the stored grants,
// and a log that failed its checks keeps those of its last good entry,
// through a repair.
func TestGrantsInCheckpointsAndRepairs(t *testing.T) {
	defer func(n uint64) { checkpointEvery = n }(checkpointEvery)
	checkpointEvery = 3
	ctx := context.Background()
	strg := newStorage(t)
	a := startServer(t, strg, Config{})

	var kept []string
	for _, email := range []string{"a@other.io", "b@other.io", "c@other.io"} {
		g, err := a.Grants().Add(ctx, editorOf()(email), "admin")
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, g.ID)
	}
	if err := a.Grants().Remove(ctx, kept[0], "admin"); err != nil {
		t.Fatal(err)
	}
	kept = kept[1:]
	slices.Sort(kept)
	stored := func(t *testing.T, a *Authenticator) []string {
		t.Helper()
		list, err := a.Grants().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, g := range list {
			ids = append(ids, g.ID)
		}
		slices.Sort(ids)
		return ids
	}

	var checkpoint *LoggedEntry
	for _, e := range logOf(t, a).Entries {
		if e.Kind == EntryCheckpoint && e.Reason == CheckpointPeriodic {
			checkpoint = &e
			break
		}
	}
	if checkpoint == nil || len(checkpoint.State.Grants) == 0 {
		t.Fatalf("no periodic checkpoint holds grants: %q", kinds(logOf(t, a)))
	}
	if got := stored(t, startServer(t, strg, Config{})); !slices.Equal(got, kept) {
		t.Errorf("a server started from the checkpoint lists %q, want %q", got, kept)
	}

	// an entry someone without the server secret wrote
	writeEntry(t, strg, Entry{Seq: logOf(t, a).Newest.Seq + 1, Actor: "attacker", Kind: EntryGrantAdded,
		Grant: &StoredGrant{ID: "feedfacefeedface", Role: "editor", Grant: Grant{Emails: []string{"mallory@other.io"}}}}, "")
	refreshed(t, a)
	if _, err := a.Grants().Add(ctx, editorOf()("d@other.io"), "admin"); !errors.Is(err, ErrAccessChangesRefused) {
		t.Errorf("Add while the log fails its checks = %v, want refused", err)
	}
	if got := stored(t, a); !slices.Equal(got, kept) {
		t.Errorf("List while the log fails its checks = %q, want %q", got, kept)
	}
	if _, err := a.AccessLog().Repair(ctx, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := stored(t, a); !slices.Equal(got, kept) {
		t.Errorf("List after the repair = %q, want %q", got, kept)
	}
}
