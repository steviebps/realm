package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/utils"
	"golang.org/x/oauth2"
)

func newStorage(t *testing.T) storage.Storage {
	t.Helper()
	s, err := storage.StorageOptions["bigcache"](map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPrincipalPermissions(t *testing.T) {
	evalKey := &Principal{Kind: KindKey, Access: AccessEvaluate, Path: "/prod/"}
	readKey := &Principal{Kind: KindKey, Access: AccessRead, Path: "/prod/"}
	writeKey := &Principal{Kind: KindKey, Access: AccessWrite, Path: "/prod/"}
	rootKey := &Principal{Kind: KindKey, Access: AccessWrite, Path: "/"}
	rootReadKey := &Principal{Kind: KindKey, Access: AccessRead, Path: ""}
	rootEvalKey := &Principal{Kind: KindKey, Access: AccessEvaluate, Path: "/"}
	viewer := &Principal{Kind: KindUser, Role: RoleViewer}
	editor := &Principal{Kind: KindUser, Role: RoleEditor}
	admin := &Principal{Kind: KindUser, Role: RoleAdmin}
	// a viewer of every chamber who edits /prod/, and a user who may only edit /prod/
	pathEditor := &Principal{Kind: KindUser, Role: RoleViewer, Paths: []PathRole{{Path: "/prod/", Role: RoleEditor}}}
	pathOnly := &Principal{Kind: KindUser, Paths: []PathRole{{Path: "/prod/", Role: RoleEditor}}}
	nested := &Principal{Kind: KindUser, Paths: []PathRole{{Path: "/prod/", Role: RoleViewer}, {Path: "/prod/tenants/", Role: RoleEditor}}}
	var none *Principal

	tests := []struct {
		name            string
		p               *Principal
		path            string
		read, write, ad bool
		eval            bool
	}{
		{"evaluate key in scope", evalKey, "/prod/app/", false, false, false, true},
		{"evaluate key out of scope", evalKey, "/staging/", false, false, false, false},
		{"read key in scope", readKey, "/prod/app/", true, false, false, true},
		{"read key at scope", readKey, "/prod", true, false, false, true},
		{"read key out of scope", readKey, "/staging/", false, false, false, false},
		{"read key prefix lookalike", readKey, "/production/", false, false, false, false},
		{"read key parent", readKey, "/", false, false, false, false},
		{"write key in scope", writeKey, "/prod/app/", true, true, false, true},
		{"write key out of scope", writeKey, "/dev/", false, false, false, false},
		{"root key", rootKey, "/anything/", true, true, false, true},
		{"root read key", rootReadKey, "/anything/", true, false, false, true},
		{"root evaluate key", rootEvalKey, "/anything/", false, false, false, true},
		{"viewer", viewer, "/prod/", true, false, false, true},
		{"editor", editor, "/prod/", true, true, false, true},
		{"admin", admin, "/prod/", true, true, true, true},
		{"path editor in the path", pathEditor, "/prod/app/", true, true, false, true},
		{"path editor at the path", pathEditor, "/prod", true, true, false, true},
		{"path editor outside the path", pathEditor, "/staging/", true, false, false, true},
		{"path editor prefix lookalike", pathEditor, "/production/", true, false, false, true},
		{"path editor parent", pathEditor, "/", true, false, false, true},
		{"path-only user in the path", pathOnly, "/prod/app/", true, true, false, true},
		{"path-only user outside the path", pathOnly, "/staging/", false, false, false, false},
		{"path-only user parent", pathOnly, "/", false, false, false, false},
		{"nested paths, the outer", nested, "/prod/app/", true, false, false, true},
		{"nested paths, the inner", nested, "prod/tenants/acme", true, true, false, true},
		{"anonymous", Anonymous, "/prod/", true, true, true, true},
		{"admin key", adminKeyPrincipal(authtest.AdminKeyID), "/prod/", true, true, true, true},
		{"nil", none, "/prod/", false, false, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.p.CanRead(tt.path); got != tt.read {
				t.Errorf("CanRead = %v, want %v", got, tt.read)
			}
			if got := tt.p.CanWrite(tt.path); got != tt.write {
				t.Errorf("CanWrite = %v, want %v", got, tt.write)
			}
			if got := tt.p.IsAdmin(); got != tt.ad {
				t.Errorf("IsAdmin = %v, want %v", got, tt.ad)
			}
			if got := tt.p.CanEvaluate(tt.path); got != tt.eval {
				t.Errorf("CanEvaluate = %v, want %v", got, tt.eval)
			}
			// the catalog is realm-wide: only root-scoped read keys, and
			// users who may read every chamber, may read it
			wantCatalog := tt.p != nil && tt.p != evalKey && tt.p != readKey && tt.p != writeKey && tt.p != rootEvalKey && tt.p != pathOnly && tt.p != nested
			if got := tt.p.CanReadCatalog(); got != wantCatalog {
				t.Errorf("CanReadCatalog = %v, want %v", got, wantCatalog)
			}
			// the server shares reads for evaluate keys, which never write
			wantEvaluateKey := tt.p == evalKey || tt.p == rootEvalKey
			if got := tt.p.IsEvaluateKey(); got != wantEvaluateKey || (got && tt.write) {
				t.Errorf("IsEvaluateKey = %v, want %v (CanWrite %v)", got, wantEvaluateKey, tt.write)
			}
		})
	}
}

// TestCanLabelCatalog checks who may label values in the attribute catalog:
// administrators, and read and write keys given the catalog capability,
// whatever their path. Labeling never lets a key read the catalog.
func TestCanLabelCatalog(t *testing.T) {
	tests := []struct {
		name        string
		p           *Principal
		label, read bool
	}{
		{"admin", &Principal{Kind: KindUser, Role: RoleAdmin}, true, true},
		{"admin key", adminKeyPrincipal(authtest.AdminKeyID), true, true},
		{"anonymous", Anonymous, true, true},
		{"editor", &Principal{Kind: KindUser, Role: RoleEditor}, false, true},
		{"path editor", &Principal{Kind: KindUser, Paths: []PathRole{{Path: "/prod/", Role: RoleEditor}}}, false, false},
		{"write key", &Principal{Kind: KindKey, Access: AccessWrite, Path: "/"}, false, true},
		{"scoped write key that labels", &Principal{Kind: KindKey, Access: AccessWrite, Path: "/prod/tenants/", Catalog: true}, true, false},
		{"scoped read key that labels", &Principal{Kind: KindKey, Access: AccessRead, Path: "/prod/", Catalog: true}, true, false},
		{"root read key that labels", &Principal{Kind: KindKey, Access: AccessRead, Path: "/", Catalog: true}, true, true},
		// evaluate keys are public, so they never change anything
		{"evaluate key that labels", &Principal{Kind: KindKey, Access: AccessEvaluate, Path: "/", Catalog: true}, false, false},
		{"user with the capability's field", &Principal{Kind: KindUser, Role: RoleViewer, Catalog: true}, false, true},
		{"nil", nil, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.p.CanLabelCatalog(); got != tt.label {
				t.Errorf("CanLabelCatalog = %v, want %v", got, tt.label)
			}
			if got := tt.p.CanReadCatalog(); got != tt.read {
				t.Errorf("CanReadCatalog = %v, want %v", got, tt.read)
			}
		})
	}
}

func TestRolesFor(t *testing.T) {
	cfg := validConfig(t)
	cfg.Providers = []ProviderConfig{
		{Name: "corp", Type: ProviderOIDC, Issuer: "https://idp.example.com", ClientID: "id", ClientSecret: "s", AuthoritativeDomains: []string{"@Example.com"}},
		{Name: "partner", Type: ProviderOIDC, Issuer: "https://idp.partner.io", ClientID: "id", ClientSecret: "s"},
		{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "s"},
	}
	cfg.Access = AccessConfig{
		Admins:  Grants{{Emails: []string{"Owner@Example.com", "lead@partner.io"}}},
		Editors: Grants{{Domains: []string{"example.com", "@partner.io"}}},
		Viewers: Grants{{GitHubOrgs: []string{"Example-Org"}}},
	}
	withRefs(t, &cfg)
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		provider, email string
		orgs            []string
		want            Role
	}{
		{"corp", "owner@example.com", nil, RoleAdmin},
		{"corp", "someone@example.com", nil, RoleEditor},
		{"corp", "someone@EXAMPLE.com", nil, RoleEditor},
		{"corp", "someone@sub.example.com", nil, RoleNone},
		{"corp", "someone@example.com.evil.io", nil, RoleNone},
		{"corp", "", nil, RoleNone},
		// corp is authoritative for example.com: no other provider vouches for it
		{"partner", "owner@example.com", nil, RoleNone},
		{"gh", "owner@example.com", nil, RoleNone},
		{"gh", "someone@example.com", nil, RoleNone},
		{"gh", "someone@example.com", []string{"example-org"}, RoleViewer},
		// nobody claims partner.io, so any provider vouches for it
		{"partner", "lead@partner.io", nil, RoleAdmin},
		{"corp", "lead@partner.io", nil, RoleAdmin},
		{"gh", "someone@partner.io", nil, RoleEditor},
		{"gh", "outsider@other.io", []string{"example-org"}, RoleViewer},
		{"gh", "outsider@other.io", []string{"other-org"}, RoleNone},
		{"corp", "owner@example.com", []string{"example-org"}, RoleAdmin},
	}
	for _, tt := range tests {
		t.Run(tt.provider+"/"+tt.email+"/"+strings.Join(tt.orgs, ","), func(t *testing.T) {
			// none of these grants has paths
			if got, paths := cfg.RolesFor(tt.provider, Identity{Email: tt.email, GitHubOrgs: tt.orgs}); got != tt.want || paths != nil {
				t.Errorf("RolesFor = %v %v, want %v and no paths", got, paths, tt.want)
			}
		})
	}
}

// TestRolesForPaths covers grants with paths: a user's role on a path is the
// highest among the grants that match them and cover it, and RolesFor keeps
// only the paths that raise it, so grants giving every chamber the same role
// return equal results (which the expiry of organization memberships relies
// on, see Authenticate).
func TestRolesForPaths(t *testing.T) {
	cfg := validConfig(t)
	cfg.Providers = []ProviderConfig{
		{Name: "corp", Type: ProviderOIDC, Issuer: "https://idp.example.com", ClientID: "id", ClientSecret: "s", AuthoritativeDomains: []string{"example.com"}},
		{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "s"},
	}
	cfg.Access = AccessConfig{
		Admins: Grants{{Emails: []string{"owner@example.com"}}},
		Editors: Grants{
			{GitHubOrgs: []string{"platform"}},
			{Domains: []string{"example.com"}, Paths: []string{"/prod/tenants/"}},
			{Emails: []string{"compliance@example.com"}, Paths: []string{"prod/regions", "/staging/regions/"}},
			// a path that only repeats what a grant above covers
			{Emails: []string{"lead@example.com"}, Paths: []string{"/prod/tenants/acme/"}},
			// "/" covers every chamber, as a grant without paths does
			{Emails: []string{"ops@example.com"}, Paths: []string{"/"}},
			// duplicates and redundant paths, in no order
			{Emails: []string{"messy@other.io"}, Paths: []string{"b/c", "/a/", "/a/y/"}},
			{Emails: []string{"messy@other.io"}, Paths: []string{"/a//"}},
		},
		Viewers: Grants{
			{Domains: []string{"example.com"}},
			{GitHubOrgs: []string{"support"}, Paths: []string{"/prod/"}},
			{Emails: []string{"lead@example.com"}, Paths: []string{"/prod/"}},
			{Emails: []string{"messy@other.io"}, Paths: []string{"/a/x/", "/"}},
			{Emails: []string{"messy@other.io"}, Paths: []string{"/b/"}},
		},
	}
	withRefs(t, &cfg)
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	editorOn := func(paths ...string) []PathRole {
		var out []PathRole
		for _, p := range paths {
			out = append(out, PathRole{Path: p, Role: RoleEditor})
		}
		return out
	}

	tests := []struct {
		name, provider, email string
		orgs                  []string
		role                  Role
		paths                 []PathRole
	}{
		{"domain viewer, tenants editor", "corp", "someone@example.com", nil, RoleViewer, editorOn("/prod/tenants/")},
		{"paths in canonical form, sorted", "corp", "compliance@example.com", nil, RoleViewer, editorOn("/prod/regions/", "/prod/tenants/", "/staging/regions/")},
		{"a path covered by a higher or equal role is dropped", "corp", "lead@example.com", nil, RoleViewer, editorOn("/prod/tenants/")},
		{"a role on / is a role on every chamber", "corp", "ops@example.com", nil, RoleEditor, nil},
		{"redundant grants reduce to the roles they give", "corp", "messy@other.io", nil, RoleViewer, editorOn("/a/", "/b/c/")},
		{"a role everywhere above the path's", "corp", "owner@example.com", nil, RoleAdmin, nil},
		{"only paths", "gh", "someone@other.io", []string{"support"}, RoleNone, []PathRole{{Path: "/prod/", Role: RoleViewer}}},
		{"an editor everywhere drops viewer and editor paths", "gh", "someone@other.io", []string{"support", "platform"}, RoleEditor, nil},
		// corp is authoritative for example.com: GitHub cannot vouch for it,
		// in grants with paths as in the others
		{"paths follow vouching", "gh", "someone@example.com", nil, RoleNone, nil},
		{"no grant", "corp", "someone@other.io", nil, RoleNone, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			role, paths := cfg.RolesFor(tt.provider, Identity{Email: tt.email, GitHubOrgs: tt.orgs})
			if role != tt.role || !slices.Equal(paths, tt.paths) {
				t.Errorf("RolesFor = %v %v, want %v %v", role, paths, tt.role, tt.paths)
			}
		})
	}
}

// TestRolesForGroups covers group grants: a group matches only the sign-ins
// of the provider it names, by exact value, except that GitHub teams ignore
// case, as GitHub names do.
func TestRolesForGroups(t *testing.T) {
	cfg := validConfig(t)
	cfg.Providers = []ProviderConfig{
		{Name: "okta", Type: ProviderOIDC, Issuer: "https://example.okta.com", ClientID: "id", ClientSecret: "s", GroupsClaim: "groups"},
		{Name: "keycloak", Type: ProviderOIDC, Issuer: "https://sso.example.com", ClientID: "id", ClientSecret: "s", GroupsClaim: "groups"},
		{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "s"},
	}
	cfg.Access = AccessConfig{
		Admins: Grants{{Groups: []string{"okta:realm-admins"}}},
		Editors: Grants{
			{Groups: []string{"okta:release-engineers", "gh:Example-Org/release"}, Paths: []string{"/prod/", "/staging/"}},
			{Groups: []string{"keycloak:/eng/release"}},
		},
		Viewers: Grants{
			{Groups: []string{"okta:developers", "keycloak:developers:all"}},
			{Emails: []string{"lead@example.com"}},
		},
	}
	withRefs(t, &cfg)
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	onPaths := []PathRole{{Path: "/prod/", Role: RoleEditor}, {Path: "/staging/", Role: RoleEditor}}

	tests := []struct {
		name, provider, email string
		groups                []string
		role                  Role
		paths                 []PathRole
	}{
		{"admin by group", "okta", "", []string{"realm-admins"}, RoleAdmin, nil},
		{"editor on paths by group", "okta", "", []string{"release-engineers"}, RoleNone, onPaths},
		{"groups add up", "okta", "", []string{"developers", "release-engineers"}, RoleViewer, onPaths},
		{"groups and email grants add up", "okta", "lead@example.com", []string{"release-engineers"}, RoleViewer, onPaths},
		{"another provider's group of the same name", "keycloak", "", []string{"realm-admins", "release-engineers"}, RoleNone, nil},
		{"case matters", "okta", "", []string{"Realm-Admins"}, RoleNone, nil},
		{"no partial match", "okta", "", []string{"realm-admin", "realm-admins-old"}, RoleNone, nil},
		{"a group is named without its provider", "okta", "", []string{"okta:realm-admins"}, RoleNone, nil},
		{"full paths", "keycloak", "", []string{"/eng/release"}, RoleEditor, nil},
		{"a group with a colon", "keycloak", "", []string{"developers:all"}, RoleViewer, nil},
		{"a GitHub team, in any case", "gh", "", []string{"example-org/release"}, RoleNone, onPaths},
		{"a team of the same name in another organization", "gh", "", []string{"other-org/release"}, RoleNone, nil},
		{"no groups", "okta", "", nil, RoleNone, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			role, paths := cfg.RolesFor(tt.provider, Identity{Email: tt.email, Groups: tt.groups})
			if role != tt.role || !slices.Equal(paths, tt.paths) {
				t.Errorf("RolesFor = %v %v, want %v %v", role, paths, tt.role, tt.paths)
			}
		})
	}
}

func validConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Secret:      authtest.SecretRef(t),
		ExternalURL: "https://realm.example.com",
		Providers:   []ProviderConfig{{Name: "google", Type: ProviderOIDC, Issuer: "https://accounts.google.com", ClientID: "id", ClientSecret: authtest.Ref(t, "secret")}},
	}
}

// TestConfigValidate checks the configs New refuses, and that its errors
// never show a secret.
func TestConfigValidate(t *testing.T) {
	t.Setenv("REALM_TEST_SECRET", authtest.Secret)
	t.Setenv("REALM_TEST_ADMIN_KEY_HASH", authtest.AdminKeyHash)
	other := authtest.NewSecret(t)
	cs := authtest.Ref(t, "s")
	adminOnly := func(c *Config) { *c = Config{Secret: c.Secret, AdminKeyHashes: []string{authtest.AdminKeyHash}} }
	tests := []struct {
		name   string
		modify func(*Config)
		err    string
	}{
		{"valid", func(c *Config) {}, ""},
		{"secret from env", func(c *Config) { c.Secret = "${REALM_TEST_SECRET}" }, ""},
		{"secret from env, unbraced", func(c *Config) { c.Secret = "$REALM_TEST_SECRET" }, ""},
		{"no secret", func(c *Config) { c.Secret = "" }, "auth.secret is required"},
		{"a secret written into the config", func(c *Config) { c.Secret = authtest.Secret }, "auth.secret must be a reference"},
		{"a secret from an unset variable", func(c *Config) { c.Secret = "${REALM_TEST_UNSET}" }, "auth.secret: ${REALM_TEST_UNSET}"},
		{"a secret from a missing file", func(c *Config) { c.Secret = "${file:/nonexistent/realm/secret}" }, "auth.secret: ${file:/nonexistent/realm/secret}"},
		{"a secret that is not one", func(c *Config) { c.Secret = authtest.Ref(t, "correct horse battery staple") }, "auth.secret must be realm_secret_"},
		{"a secret cut short", func(c *Config) { c.Secret = authtest.Ref(t, authtest.Secret[:70]) }, "auth.secret must be realm_secret_"},
		{"a secret with symbols", func(c *Config) { c.Secret = authtest.Ref(t, authtest.Secret[:72]+"+/==") }, "auth.secret must be realm_secret_"},
		{"an admin key as the secret", func(c *Config) { c.Secret = authtest.Ref(t, authtest.AdminKey) }, "auth.secret must be realm_secret_"},
		{"fallback secrets", func(c *Config) { c.FallbackSecrets = []string{authtest.Ref(t, other)} }, ""},
		{"a fallback secret written into the config", func(c *Config) { c.FallbackSecrets = []string{other} }, "auth.fallbackSecrets[0] must be a reference"},
		{"a fallback secret that is the secret", func(c *Config) { c.FallbackSecrets = []string{authtest.SecretRef(t)} }, "auth.fallbackSecrets[0] is auth.secret"},
		{"a fallback secret that is not one", func(c *Config) {
			c.FallbackSecrets = []string{authtest.Ref(t, other), authtest.Ref(t, "short")}
		}, "auth.fallbackSecrets[1] must be realm_secret_"},
		{"admin key hashes", func(c *Config) { c.AdminKeyHashes = []string{authtest.AdminKeyHash} }, ""},
		{"an admin key hash from env", func(c *Config) { c.AdminKeyHashes = []string{"${REALM_TEST_ADMIN_KEY_HASH}"} }, ""},
		{"an admin key hash in capitals", func(c *Config) { c.AdminKeyHashes = []string{"sha256:" + strings.ToUpper(authtest.AdminKeyHash[7:])} }, ""},
		{"an admin key for its hash", func(c *Config) { c.AdminKeyHashes = []string{authtest.AdminKey} }, "auth.adminKeyHashes[0] must be sha256:"},
		{"an admin key hash without its algorithm", func(c *Config) { c.AdminKeyHashes = []string{authtest.AdminKeyHash[7:]} }, "auth.adminKeyHashes[0] must be sha256:"},
		{"an admin key hash cut short", func(c *Config) {
			c.AdminKeyHashes = []string{authtest.AdminKeyHash, authtest.AdminKeyHash[:70]}
		}, "auth.adminKeyHashes[1] must be sha256:"},
		{"an admin key hash from an unset variable", func(c *Config) { c.AdminKeyHashes = []string{"${REALM_TEST_UNSET}"} }, "auth.adminKeyHashes[0]: ${REALM_TEST_UNSET}"},
		{"admin key hashes without providers", adminOnly, ""},
		{"neither providers nor admin key hashes", func(c *Config) { *c = Config{Secret: c.Secret} }, "auth needs at least one sign-in provider (auth.providers) or auth.adminKeyHashes"},
		{"admin key hashes still need a secret", func(c *Config) { adminOnly(c); c.Secret = "" }, "auth.secret is required"},
		{"relative url", func(c *Config) { c.ExternalURL = "/realm" }, "externalURL"},
		{"bad ttl", func(c *Config) { c.SessionTTL = "-1h" }, "sessionTTL"},
		{"no client secret", func(c *Config) { c.Providers[0].ClientSecret = "" }, `auth provider "google" needs a clientId and clientSecret`},
		{"a client secret written into the config", func(c *Config) { c.Providers[0].ClientSecret = "s3cret-literal" }, `auth.providers[0].clientSecret must be a reference`},
		{"a client secret from an unset variable", func(c *Config) { c.Providers[0].ClientSecret = "${REALM_TEST_UNSET}" }, `auth.providers[0].clientSecret: ${REALM_TEST_UNSET}`},
		{"duplicate provider", func(c *Config) { c.Providers = append(c.Providers, c.Providers[0]) }, "duplicate"},
		{"unknown type", func(c *Config) { c.Providers[0].Type = "saml" }, "unknown type"},
		{"oidc without issuer", func(c *Config) { c.Providers[0].Issuer = "" }, "issuer"},
		{"github", func(c *Config) {
			c.Providers[0] = ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs}
		}, ""},
		{"github orgs ttl", func(c *Config) { c.GitHubOrgsTTL = "15m" }, ""},
		{"bad github orgs ttl", func(c *Config) { c.GitHubOrgsTTL = "0s" }, "githubOrgsTTL"},
		{"hosted and authoritative domains", func(c *Config) {
			c.Providers[0].HostedDomains = []string{"example.com"}
			c.Providers[0].AuthoritativeDomains = []string{"@example.com", "example.org"}
		}, ""},
		{"empty hosted domain", func(c *Config) { c.Providers[0].HostedDomains = []string{""} }, "hostedDomains"},
		{"email as authoritative domain", func(c *Config) { c.Providers[0].AuthoritativeDomains = []string{"me@example.com"} }, "authoritativeDomains"},
		{"github cannot be authoritative", func(c *Config) {
			c.Providers[0] = ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs, AuthoritativeDomains: []string{"example.com"}}
		}, "apply only"},
		{"github has no hosted domain", func(c *Config) {
			c.Providers[0] = ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs, HostedDomains: []string{"example.com"}}
		}, "apply only"},
		{"grants with paths", func(c *Config) {
			c.Access.Editors = Grants{{Domains: []string{"example.com"}, Paths: []string{"/prod/tenants/", "staging"}}}
			c.Access.Viewers = Grants{{Domains: []string{"example.com"}}, {GitHubOrgs: []string{"support"}, Paths: []string{"/"}}}
		}, ""},
		{"admin grant with paths", func(c *Config) {
			c.Access.Admins = Grants{{Emails: []string{"owner@example.com"}, Paths: []string{"/prod/"}}}
		}, "auth.access.admins cannot have paths"},
		{"empty paths", func(c *Config) { c.Access.Editors = Grants{{Paths: []string{}}} }, "paths is empty"},
		{"empty path", func(c *Config) { c.Access.Viewers = Grants{{Paths: []string{"/prod/", ""}}} }, "empty path"},
		{"path with parents", func(c *Config) { c.Access.Editors = Grants{{Paths: []string{"/prod/../x/"}}} }, "parents"},
		{"path with whitespace", func(c *Config) { c.Access.Editors = Grants{{Paths: []string{"/prod /"}}} }, "whitespace"},
		{"reserved path", func(c *Config) { c.Access.Editors = Grants{{Paths: []string{"/_realm/keys/"}}} }, "reserved"},
		{"reserved path in disguise", func(c *Config) { c.Access.Viewers = Grants{{Paths: []string{"//./_REALM"}}} }, "reserved"},
		{"errors name the grant", func(c *Config) { c.Access.Editors = Grants{{}, {Paths: []string{}}} }, "auth.access.editors[1]"},
		{"access is checked without providers", func(c *Config) {
			*c = Config{Secret: c.Secret, AdminKeyHashes: []string{authtest.AdminKeyHash}, Access: AccessConfig{Admins: Grants{{Paths: []string{"/x/"}}}}}
		}, "cannot have paths"},
		{"groups ttl", func(c *Config) { c.GroupsTTL = "30m" }, ""},
		{"bad groups ttl", func(c *Config) { c.GroupsTTL = "soon" }, "groupsTTL"},
		{"groups ttl under both names", func(c *Config) { c.GroupsTTL = "30m"; c.GitHubOrgsTTL = "30m" }, "githubOrgsTTL is the old name of auth.groupsTTL"},
		{"groups claim", func(c *Config) { c.Providers[0].GroupsClaim = "groups" }, ""},
		{"URL-shaped groups claim", func(c *Config) { c.Providers[0].GroupsClaim = "https://realm.example.com/groups" }, ""},
		{"github has no groups claim", func(c *Config) {
			c.Providers[0] = ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs, GroupsClaim: "groups"}
		}, "groupsClaim applies only"},
		{"group grants", func(c *Config) {
			c.Providers[0].GroupsClaim = "groups"
			c.Providers = append(c.Providers, ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs})
			c.Access.Admins = Grants{{Groups: []string{"google:realm-admins"}}}
			c.Access.Editors = Grants{{Groups: []string{"google:/eng/release", "gh:Example-Org/release"}, Paths: []string{"/prod/"}}}
		}, ""},
		{"a group without its provider", func(c *Config) {
			c.Providers[0].GroupsClaim = "groups"
			c.Access.Editors = Grants{{Groups: []string{"release"}}}
		}, `"release" is not "<provider name>:<group>"`},
		{"a group without a name", func(c *Config) {
			c.Providers[0].GroupsClaim = "groups"
			c.Access.Editors = Grants{{Groups: []string{"google:"}}}
		}, "is not"},
		{"a group of no provider", func(c *Config) {
			c.Providers[0].GroupsClaim = "groups"
			c.Access.Viewers = Grants{{Domains: []string{"example.com"}}, {Groups: []string{"okta:release"}}}
		}, `auth.access.viewers[1]: groups: "okta:release" names no provider in auth.providers`},
		{"a group of a provider without a groups claim", func(c *Config) {
			c.Access.Editors = Grants{{Groups: []string{"google:release"}}}
		}, `provider "google" has no groupsClaim`},
		{"a GitHub group that is not a team", func(c *Config) {
			c.Providers[0] = ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs}
			c.Access.Editors = Grants{{Groups: []string{"gh:example-org"}}}
		}, "<org>/<team-slug>"},
		{"a GitHub team with too many parts", func(c *Config) {
			c.Providers[0] = ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs}
			c.Access.Editors = Grants{{Groups: []string{"gh:example-org/eng/release"}}}
		}, "<org>/<team-slug>"},
		{"GitHub teams need read:org", func(c *Config) {
			c.Providers[0] = ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs, Scopes: []string{"read:user", "user:email"}}
			c.Access.Editors = Grants{{Groups: []string{"gh:example-org/release"}}}
		}, "needs the read:org scope"},
		{"GitHub teams with read:org among other scopes", func(c *Config) {
			c.Providers[0] = ProviderConfig{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: cs, Scopes: []string{"read:user", "user:email", "read:org"}}
			c.Access.Editors = Grants{{Groups: []string{"gh:example-org/release"}}}
		}, ""},
		{"a provider whose name has a colon", func(c *Config) {
			c.Providers[0].Name = "corp:sso"
			c.Providers[0].GroupsClaim = "groups"
			c.Access.Editors = Grants{{Groups: []string{"corp:sso:eng"}}}
		}, `whose name has a ":"`},
		{"groups are checked without providers", func(c *Config) {
			*c = Config{Secret: c.Secret, AdminKeyHashes: []string{authtest.AdminKeyHash}, Access: AccessConfig{Admins: Grants{{Groups: []string{"okta:realm-admins"}}}}}
		}, "names no provider"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(t)
			tt.modify(&c)
			_, err := New(context.Background(), c, newStorage(t))
			if tt.err == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)) {
				t.Fatalf("error = %v, want one mentioning %q", err, tt.err)
			}
			if err != nil {
				for _, secret := range []string{authtest.Secret, other, "s3cret-literal", "correct horse"} {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("error %q shows a secret", err)
					}
				}
			}
		})
	}
}

// TestGrantsJSON checks that a role takes one grant object, as configs
// written before roles took lists do, or a list of them, and that grants
// refuse unknown fields even though they decode themselves.
func TestGrantsJSON(t *testing.T) {
	tests := []struct {
		name, access string
		want         AccessConfig
		err          string
	}{
		{"one grant per role", `{"admins": {"emails": ["owner@example.com"]}, "viewers": {"domains": ["example.com"]}}`,
			AccessConfig{Admins: Grants{{Emails: []string{"owner@example.com"}}}, Viewers: Grants{{Domains: []string{"example.com"}}}}, ""},
		{"lists", `{"editors": [{"githubOrgs": ["platform"]}, {"domains": ["example.com"], "paths": ["/prod/tenants/"]}], "viewers": []}`,
			AccessConfig{Editors: Grants{{GitHubOrgs: []string{"platform"}}, {Domains: []string{"example.com"}, Paths: []string{"/prod/tenants/"}}}, Viewers: Grants{}}, ""},
		{"null", `{"admins": null}`, AccessConfig{}, ""},
		{"a misspelled field", `{"editors": {"domains": ["example.com"], "path": ["/prod/"]}}`, AccessConfig{}, `unknown field "path"`},
		{"a misspelled field in a list", `{"editors": [{"emails": ["a@example.com"]}, {"domain": ["example.com"]}]}`, AccessConfig{}, `unknown field "domain"`},
		{"not a grant", `{"editors": "example.com"}`, AccessConfig{}, "invalid grant"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// the server reads its config strictly, as utils.ReadInterfaceWith does;
			// the reference is a path, with backslashes on Windows
			secret, err := json.Marshal(authtest.SecretRef(t))
			if err != nil {
				t.Fatal(err)
			}
			var cfg Config
			err = utils.ReadInterfaceWith(strings.NewReader(`{"secret": `+string(secret)+`, "adminKeyHashes": ["`+authtest.AdminKeyHash+`"], "access": `+tt.access+`}`), &cfg)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("error = %v, want one mentioning %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(cfg.Access, tt.want) {
				t.Errorf("access = %+v, want %+v", cfg.Access, tt.want)
			}
			if err := cfg.validate(); err != nil {
				t.Errorf("validate: %v", err)
			}
		})
	}
}

func TestSealer(t *testing.T) {
	s, err := newSealer([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := s.seal("a", session{Email: "x@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var got session
	if err := s.open("a", sealed, &got); err != nil || got.Email != "x@example.com" {
		t.Fatalf("open = %+v, %v", got, err)
	}
	if err := s.open("b", sealed, &got); err == nil {
		t.Error("a value sealed for one purpose opened for another")
	}
	tampered := []byte(sealed)
	tampered[len(tampered)-2] ^= 1
	if err := s.open("a", string(tampered), &got); err == nil {
		t.Error("a tampered value opened")
	}
	other, _ := newSealer([]byte(strings.Repeat("z", 32)))
	if err := other.open("a", sealed, &got); err == nil {
		t.Error("a value opened with a different secret")
	}
}

// keysOn returns the key store of a server over strg.
func keysOn(t *testing.T, strg storage.Storage) *KeyStore {
	t.Helper()
	return startServer(t, strg, Config{}).Keys()
}

func TestKeyStore(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	keys := keysOn(t, strg)

	if _, _, err := keys.Create(ctx, NewKeyRequest{Name: "", Access: AccessRead}, "t"); err == nil {
		t.Error("created a key without a name")
	}
	if _, _, err := keys.Create(ctx, NewKeyRequest{Name: "x", Access: "admin"}, "t"); err == nil {
		t.Error("created a key with unknown access")
	}
	if _, _, err := keys.Create(ctx, NewKeyRequest{Name: "x", Access: AccessRead, Path: "/prod /"}, "t"); err == nil {
		t.Error("a key on a path with whitespace should be refused")
	}
	if _, _, err := keys.Create(ctx, NewKeyRequest{Name: "x", Access: AccessRead, Path: "/_realm/keys"}, "t"); err == nil {
		t.Error("created a key scoped to realm's metadata")
	}

	key, token, err := keys.Create(ctx, NewKeyRequest{Name: "sdk", Access: AccessRead, Path: "prod//."}, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^realm_key_[0-9a-f]{16}_[0-9a-f]{64}$`).MatchString(token) || !strings.Contains(token, "_"+key.ID+"_") ||
		key.Hash != "" || key.Path != "/prod/" || key.CreatedBy != "owner@example.com" {
		t.Fatalf("unexpected key %+v / token %q", key, token)
	}

	// another server process sees the key immediately
	other := keysOn(t, strg)
	got, err := other.Verify(ctx, token)
	if err != nil || got.ID != key.ID || got.Principal().Path != "/prod/" {
		t.Fatalf("Verify = %+v, %v", got, err)
	}

	secret := token[strings.LastIndex(token, "_")+1:]
	for _, bad := range []string{
		"", "realm_key_", "realm_key_" + key.ID, "realm_key_" + key.ID + "_wrong", "other_" + key.ID + "_" + secret, "realm_key_nope_x",
		"realm_" + key.ID + "_" + secret, // the format before realm_key_
		token[:len(token)-1], token + "0", strings.ToUpper(token),
		"realm_key_" + key.ID + "_" + strings.Repeat("0", 64), // well-formed, with the wrong secret
	} {
		if _, err := keys.Verify(ctx, bad); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Verify(%q) = %v, want ErrInvalidKey", bad, err)
		}
	}

	list, err := keys.List(ctx)
	if err != nil || len(list) != 1 || list[0].Hash != "" {
		t.Fatalf("List = %+v, %v", list, err)
	}

	if err := keys.Revoke(ctx, key.ID, "owner@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Verify(ctx, token); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("revoked key still verifies: %v", err)
	}
	// the other process notices once its cache expires
	age(other.log, keyCacheTTL+time.Second)
	if _, err := other.Verify(ctx, token); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("revoked key still verifies in another process: %v", err)
	}
	var nf *storage.NotFoundError
	if err := keys.Revoke(ctx, key.ID, "owner@example.com"); !errors.As(err, &nf) {
		t.Errorf("revoking twice = %v, want NotFoundError", err)
	}
	if key.Catalog || got.Principal().Catalog {
		t.Errorf("a key created without the catalog capability has it: %+v", key)
	}
}

// TestKeyCatalogCapability checks that a key created with the catalog
// capability keeps it, and acts with it, and that evaluate keys, which are
// public, cannot have it.
func TestKeyCatalogCapability(t *testing.T) {
	ctx := context.Background()
	keys := keysOn(t, newStorage(t))

	if _, _, err := keys.Create(ctx, NewKeyRequest{Name: "browser", Access: AccessEvaluate, Path: "/", Catalog: true}, "t"); !errors.Is(err, ErrInvalidKeyRequest) {
		t.Errorf("created an evaluate key with the catalog capability: %v", err)
	}
	for _, access := range []Access{AccessRead, AccessWrite} {
		key, token, err := keys.Create(ctx, NewKeyRequest{Name: "onboarding", Access: access, Path: "/prod/tenants/", Catalog: true}, "t")
		if err != nil {
			t.Fatal(err)
		}
		if !key.Catalog {
			t.Errorf("%s key = %+v, want the catalog capability", access, key)
		}
		got, err := keysOn(t, keys.log.strg).Verify(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		if p := got.Principal(); !p.Catalog {
			t.Errorf("%s key acts as %+v, without the catalog capability", access, p)
		}
	}
}

func TestDelegateKeys(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	keys := keysOn(t, strg)

	tests := []struct {
		name     string
		req      NewKeyRequest
		refused  string // part of the error, when the request is refused
		delegate bool
	}{
		{"a write key may be a delegate key", NewKeyRequest{Name: "settings-api", Access: AccessWrite, Path: "/prod/tenants/", Delegate: true}, "", true},
		{"a write key is not one by default", NewKeyRequest{Name: "ci", Access: AccessWrite}, "", false},
		{"a read key may not be one", NewKeyRequest{Name: "sdk", Access: AccessRead, Delegate: true}, "only write keys may be delegate keys", false},
		{"an evaluate key may not be one", NewKeyRequest{Name: "web", Access: AccessEvaluate, Delegate: true}, "only write keys may be delegate keys", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, token, err := keys.Create(ctx, tt.req, "admin@example.com")
			if tt.refused != "" {
				if !errors.Is(err, ErrInvalidKeyRequest) || !strings.Contains(err.Error(), tt.refused) {
					t.Fatalf("Create = %v, want ErrInvalidKeyRequest saying %q", err, tt.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if key.Delegate != tt.delegate {
				t.Errorf("created key's Delegate = %v, want %v", key.Delegate, tt.delegate)
			}
			// another server process verifies the key with its capability
			got, err := keysOn(t, strg).Verify(ctx, token)
			if err != nil {
				t.Fatal(err)
			}
			if got.Delegate != tt.delegate || got.Principal().Delegate != tt.delegate {
				t.Errorf("verified key's Delegate = %v (principal %v), want %v", got.Delegate, got.Principal().Delegate, tt.delegate)
			}
		})
	}

	// listings name the capability only on the keys that hold it
	list, err := keys.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"delegate":true`); n != 1 || strings.Contains(string(b), `"delegate":false`) {
		t.Errorf("List = %s, want one key with \"delegate\":true and no \"delegate\":false", b)
	}

}

func TestKeyFixedAttributes(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	keys := keysOn(t, strg)

	tooMany := make(map[string]string, 65)
	for i := range 65 {
		tooMany[fmt.Sprintf("a%d", i)] = "v"
	}

	tests := []struct {
		name    string
		req     NewKeyRequest
		refused string
		want    map[string]string
	}{
		{
			name: "evaluate key with fixed attributes",
			req: NewKeyRequest{
				Name:       "tablet-loc-7",
				Access:     AccessEvaluate,
				Path:       "/prod/tenants/t-42/loc-7/",
				Attributes: map[string]string{"tenantId": "t-42", "locationId": "loc-7"},
			},
			want: map[string]string{"tenantId": "t-42", "locationId": "loc-7"},
		},
		{
			name: "evaluate key with empty attribute value",
			req: NewKeyRequest{
				Name:       "blank-plan",
				Access:     AccessEvaluate,
				Attributes: map[string]string{"plan": ""},
			},
			want: map[string]string{"plan": ""},
		},
		{
			name: "evaluate key with empty map stores nil",
			req:  NewKeyRequest{Name: "plain-eval", Access: AccessEvaluate, Attributes: map[string]string{}},
			want: nil,
		},
		{
			name: "read key with empty map is allowed",
			req:  NewKeyRequest{Name: "plain-read", Access: AccessRead, Attributes: map[string]string{}},
			want: nil,
		},
		{
			name:    "read key cannot fix attributes",
			req:     NewKeyRequest{Name: "sdk", Access: AccessRead, Attributes: map[string]string{"tenantId": "t-1"}},
			refused: "only evaluate keys may fix attributes",
		},
		{
			name:    "write key cannot fix attributes",
			req:     NewKeyRequest{Name: "ci", Access: AccessWrite, Attributes: map[string]string{"tenantId": "t-1"}},
			refused: "only evaluate keys may fix attributes",
		},
		{
			name:    "empty attribute name is refused",
			req:     NewKeyRequest{Name: "bad-name", Access: AccessEvaluate, Attributes: map[string]string{"": "t-1"}},
			refused: "attribute names must be between 1 and 128 characters",
		},
		{
			name:    "padded attribute name is refused",
			req:     NewKeyRequest{Name: "padded", Access: AccessEvaluate, Attributes: map[string]string{" tenantId ": "t-1"}},
			refused: "surrounding whitespace",
		},
		{
			name:    "overlong attribute name is refused",
			req:     NewKeyRequest{Name: "long-name", Access: AccessEvaluate, Attributes: map[string]string{strings.Repeat("a", 129): "v"}},
			refused: "attribute names must be between 1 and 128 characters",
		},
		{
			name:    "overlong attribute value is refused",
			req:     NewKeyRequest{Name: "long-val", Access: AccessEvaluate, Attributes: map[string]string{"tenantId": strings.Repeat("x", 257)}},
			refused: "value must be at most 256 characters",
		},
		{
			name:    "too many attributes are refused",
			req:     NewKeyRequest{Name: "many", Access: AccessEvaluate, Attributes: tooMany},
			refused: "at most 64 entries",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, token, err := keys.Create(ctx, tt.req, "admin@example.com")
			if tt.refused != "" {
				if !errors.Is(err, ErrInvalidKeyRequest) || !strings.Contains(err.Error(), tt.refused) {
					t.Fatalf("Create = %v, want ErrInvalidKeyRequest saying %q", err, tt.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(key.Attributes, tt.want) {
				t.Fatalf("created key Attributes = %v, want %v", key.Attributes, tt.want)
			}
			// mutating the returned map must not affect the stored key
			if key.Attributes != nil {
				key.Attributes["tampered"] = "yes"
			}
			got, err := keysOn(t, strg).Verify(ctx, token)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got.Attributes, tt.want) || !maps.Equal(got.Principal().FixedAttributes(), tt.want) {
				t.Errorf("verified Attributes = %v (principal %v), want %v", got.Attributes, got.Principal().FixedAttributes(), tt.want)
			}
		})
	}

	// listings include "attributes" only on keys that have them
	list, err := keys.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"attributes":`); n != 2 {
		t.Errorf("List = %s, want two keys with \"attributes\"", b)
	}
}

func TestPrincipalFixedAttributes(t *testing.T) {
	attrs := map[string]string{"tenantId": "t-42"}
	tests := []struct {
		name string
		p    *Principal
		want map[string]string
	}{
		{"evaluate key with attributes", &Principal{Kind: KindKey, ID: "k1", Access: AccessEvaluate, Path: "/", Attributes: attrs}, attrs},
		{"evaluate key without attributes", &Principal{Kind: KindKey, ID: "k2", Access: AccessEvaluate, Path: "/"}, nil},
		{"read key with attributes is ignored", &Principal{Kind: KindKey, ID: "k3", Access: AccessRead, Path: "/", Attributes: attrs}, nil},
		{"write key with attributes is ignored", &Principal{Kind: KindKey, ID: "k4", Access: AccessWrite, Path: "/", Attributes: attrs}, nil},
		{"anonymous", Anonymous, nil},
		{"nil principal", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.p.FixedAttributes(); !maps.Equal(got, tt.want) {
				t.Errorf("FixedAttributes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCanNameUser(t *testing.T) {
	tests := []struct {
		name string
		p    *Principal
		want bool
	}{
		{"a delegate key", &Principal{Kind: KindKey, ID: "k1", Access: AccessWrite, Path: "/prod/", Delegate: true}, true},
		{"without auth, any caller", &Principal{Kind: KindAnonymous, ID: "sam", Role: RoleAdmin}, true},
		{"a write key without the capability", &Principal{Kind: KindKey, ID: "k2", Access: AccessWrite, Path: "/prod/"}, false},
		// only write keys may be delegate keys, whatever was stored
		{"a read key marked delegate", &Principal{Kind: KindKey, ID: "k3", Access: AccessRead, Path: "/", Delegate: true}, false},
		{"the admin key", adminKeyPrincipal(authtest.AdminKeyID), false},
		{"a signed-in admin", &Principal{Kind: KindUser, ID: "admin@example.com", Role: RoleAdmin}, false},
		{"no caller", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.p.CanNameUser(); got != tt.want {
				t.Errorf("CanNameUser() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseNamedUser(t *testing.T) {
	tests := []struct {
		name string
		user string
		want string // the user recorded, when it is accepted
		err  string // why it is refused, otherwise
	}{
		{"an email", "manager@tenant.example", "manager@tenant.example", ""},
		{"surrounding whitespace is trimmed", "  user-42\t", "user-42", ""},
		{"any script is accepted", "Zoë 山田", "Zoë 山田", ""},
		{"256 characters is the limit", strings.Repeat("é", 256), strings.Repeat("é", 256), ""},
		{"a right-to-left mark is accepted", "\u05d3\u05e0\u05d4\u200f", "\u05d3\u05e0\u05d4\u200f", ""},
		{"blank", "", "", "must not be blank"},
		{"only whitespace", "   ", "", "must not be blank"},
		{"too long", strings.Repeat("a", 257), "", "must be at most 256 characters"},
		{"invalid UTF-8", "user\xff", "", "must be UTF-8"},
		{"a control character", "user\x00name", "", "control characters"},
		{"a new line", "user\nforged log line", "", "control characters"},
		{"a line separator", "user\u2028name", "", "control characters"},
		{"a bidirectional override", "user\u202ename", "", "control characters"},
		{"a bidirectional isolate", "user\u2066name", "", "control characters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseNamedUser(tt.user)
			if tt.err == "" && err != nil || tt.err != "" && (!errors.Is(err, ErrInvalidNamedUser) || !strings.Contains(err.Error(), tt.err)) {
				t.Fatalf("ParseNamedUser(%q) = %q, %v, want an error saying %q", tt.user, got, err, tt.err)
			}
			if got != tt.want {
				t.Errorf("ParseNamedUser(%q) = %q, want %q", tt.user, got, tt.want)
			}
		})
	}
}

// realmServer serves the authenticator's routes plus /whoami, which reports
// the authenticated principal, from an httptest server whose URL is the
// configured external URL.
func realmServer(t *testing.T, configure func(*Config)) (*Authenticator, *httptest.Server) {
	t.Helper()
	return realmServerOn(t, newStorage(t), configure)
}

// realmServerOn is realmServer over strg: a replica of the realms started
// on it.
func realmServerOn(t *testing.T, strg storage.Storage, configure func(*Config)) (*Authenticator, *httptest.Server) {
	t.Helper()
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)

	cfg := Config{ExternalURL: srv.URL}
	configure(&cfg)
	withRefs(t, &cfg)
	a, err := New(context.Background(), cfg, strg)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/auth/", a.Handler())
	mux.HandleFunc("/whoami", func(w http.ResponseWriter, r *http.Request) {
		p, err := a.Authenticate(r)
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusForbidden)
		case p == nil:
			http.Error(w, "nobody", http.StatusUnauthorized)
		default:
			who := p.ID + " " + p.Role.String() + " " + p.Provider
			if len(p.Paths) > 0 {
				who += fmt.Sprint(" ", p.Paths)
			}
			_, _ = io.WriteString(w, who)
		}
	})
	mux.HandleFunc("/ui/", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ui:"+r.URL.Path) })
	handler = mux
	return a, srv
}

// testOIDCProvider configures the OIDC provider name to sign in through iss, and
// registers its callback URL with iss.
func testOIDCProvider(c *Config, name string, iss *authtest.Issuer) ProviderConfig {
	iss.RegisterRedirect(c.ExternalURL + CallbackPath + name)
	return ProviderConfig{Name: name, Type: ProviderOIDC, Issuer: iss.URL, ClientID: authtest.ClientID, ClientSecret: authtest.ClientSecret}
}

func get(t *testing.T, c *http.Client, target string) (int, string) {
	t.Helper()
	res, err := c.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, strings.TrimSpace(string(b))
}

func TestOIDCSignIn(t *testing.T) {
	issuer := authtest.NewIssuer(t, "owner@example.com")
	_, srv := realmServer(t, func(c *Config) {
		c.Access = AccessConfig{
			Admins:  Grants{{Emails: []string{"owner@example.com"}}},
			Editors: Grants{{Emails: []string{"support@partner.io"}, Paths: []string{"/prod/tenants/"}}},
			Viewers: Grants{{Domains: []string{"example.com"}}},
		}
		c.Providers = []ProviderConfig{testOIDCProvider(c, "test", issuer)}
	})

	t.Run("admin signs in and returns where they started", func(t *testing.T) {
		browser := authtest.Browser(t)
		if status, _ := get(t, browser, srv.URL+"/whoami"); status != http.StatusUnauthorized {
			t.Fatalf("before sign-in: %d", status)
		}
		status, body := get(t, browser, srv.URL+"/v1/auth/login/test?returnTo=/ui/chambers/prod/")
		if status != http.StatusOK || body != "ui:/ui/chambers/prod/" {
			t.Fatalf("sign-in ended at %d %q", status, body)
		}
		if status, body := get(t, browser, srv.URL+"/whoami"); status != http.StatusOK || body != "owner@example.com admin test" {
			t.Fatalf("after sign-in: %d %q", status, body)
		}

		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/auth/logout", nil)
		res, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if status, _ := get(t, browser, srv.URL+"/whoami"); status != http.StatusUnauthorized {
			t.Fatalf("after sign-out: %d", status)
		}
	})

	t.Run("returnTo cannot leave the server", func(t *testing.T) {
		issuer.SignInAs("someone@example.com", true)
		for _, target := range []string{
			"//evil.example/",
			"/\t/evil.example/", // browsers drop the tab: //evil.example/
			"/%09/evil.example/",
			"/\\evil.example/", // browsers read \ as /
			"https://evil.example/ui/",
			"/v1/auth/logout",
		} {
			status, body := get(t, authtest.Browser(t), srv.URL+"/v1/auth/login/test?returnTo="+url.QueryEscape(target))
			if status != http.StatusOK || body != "ui:/ui/" {
				t.Errorf("returnTo %q: sign-in ended at %d %q", target, status, body)
			}
		}
	})

	t.Run("users without a role are refused", func(t *testing.T) {
		issuer.SignInAs("stranger@other.io", true)
		browser := authtest.Browser(t)
		if status, body := get(t, browser, srv.URL+"/v1/auth/login/test"); status != http.StatusForbidden || !strings.Contains(body, "stranger@other.io") {
			t.Fatalf("sign-in = %d %q", status, body)
		}
		if status, _ := get(t, browser, srv.URL+"/whoami"); status != http.StatusUnauthorized {
			t.Fatalf("refused user has a session: %d", status)
		}
	})

	t.Run("users with roles only on paths sign in", func(t *testing.T) {
		issuer.SignInAs("support@partner.io", true)
		browser := authtest.Browser(t)
		if status, _ := get(t, browser, srv.URL+"/v1/auth/login/test"); status != http.StatusOK {
			t.Fatalf("sign-in = %d", status)
		}
		if status, body := get(t, browser, srv.URL+"/whoami"); status != http.StatusOK || body != "support@partner.io none test [{/prod/tenants/ editor}]" {
			t.Fatalf("whoami = %d %q", status, body)
		}
	})

	t.Run("unverified emails are refused", func(t *testing.T) {
		issuer.SignInAs("owner@example.com", false)
		if status, _ := get(t, authtest.Browser(t), srv.URL+"/v1/auth/login/test"); status != http.StatusUnauthorized {
			t.Fatalf("sign-in = %d", status)
		}
	})

	t.Run("callbacks without the login cookie are refused", func(t *testing.T) {
		status, _ := get(t, authtest.Browser(t), srv.URL+"/v1/auth/callback/test?code=x&state=y")
		if status != http.StatusBadRequest {
			t.Fatalf("callback = %d", status)
		}
	})

	t.Run("unknown provider", func(t *testing.T) {
		if status, _ := get(t, authtest.Browser(t), srv.URL+"/v1/auth/login/nope"); status != http.StatusNotFound {
			t.Fatalf("login = %d", status)
		}
	})
}

func TestCrossOriginWritesAreRefused(t *testing.T) {
	issuer := authtest.NewIssuer(t, "owner@example.com")
	a, srv := realmServer(t, func(c *Config) {
		c.Access = AccessConfig{Admins: Grants{{Emails: []string{"owner@example.com"}}}}
		c.Providers = []ProviderConfig{testOIDCProvider(c, "test", issuer)}
	})
	browser := authtest.Browser(t)
	get(t, browser, srv.URL+"/v1/auth/login/test")
	u, _ := url.Parse(srv.URL)
	cookies := browser.Jar.Cookies(u)

	tests := []struct {
		name    string
		method  string
		headers map[string]string
		wantErr error
	}{
		{"same-origin write", http.MethodPost, map[string]string{"Origin": srv.URL, "Sec-Fetch-Site": "same-origin"}, nil},
		{"write without browser headers", http.MethodPost, nil, nil},
		{"cross-site write", http.MethodPost, map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, ErrCrossOrigin},
		{"foreign origin write", http.MethodDelete, map[string]string{"Origin": "https://evil.example"}, ErrCrossOrigin},
		{"cross-site read", http.MethodGet, map[string]string{"Sec-Fetch-Site": "cross-site"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, srv.URL+"/v1/chambers/", nil)
			for _, c := range cookies {
				r.AddCookie(c)
			}
			for k, v := range tt.headers {
				r.Header.Set(k, v)
			}
			p, err := a.Authenticate(r)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && (p == nil || p.Role != RoleAdmin) {
				t.Fatalf("principal = %+v", p)
			}
		})
	}
}

// TestSafeReturnTo checks that no returnTo can send a browser to another site
// after sign-in. Browsers drop tabs and line breaks from a URL before parsing
// it, so "/<tab>/evil.example" in a Location header means "//evil.example".
func TestSafeReturnTo(t *testing.T) {
	const fallback = "/ui/"
	tests := []struct {
		target string
		want   string
	}{
		{"/ui/chambers/prod/", "/ui/chambers/prod/"},
		{"/ui/chambers/prod/?tab=history#top", "/ui/chambers/prod/?tab=history#top"},
		{"/ui/a b/", "/ui/a b/"},

		// only the UI is a place to return to
		{"/", fallback},
		{"/a b/", fallback},
		{"/v1/keys", fallback},

		{"", fallback},
		{"ui/", fallback},
		{"https://evil.example/", fallback},
		{"//evil.example/", fallback},
		{`/\evil.example/`, fallback},
		{"/\t/evil.example/", fallback},
		{"/\t\t/evil.example", fallback},
		{"/\n/evil.example", fallback},
		{"/\r/evil.example", fallback},
		{"/\v/evil.example", fallback},
		{"/\x00/evil.example", fallback},
		{"/ui/\x7f", fallback},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q", tt.target), func(t *testing.T) {
			if got := safeReturnTo(tt.target); got != tt.want {
				t.Errorf("safeReturnTo(%q) = %q, want %q", tt.target, got, tt.want)
			}
		})
	}
}

func TestBearerTokens(t *testing.T) {
	adminKey := authtest.AdminKey
	rotated, rotatedHash, err := NewAdminKey()
	if err != nil {
		t.Fatal(err)
	}
	a, _ := realmServer(t, func(c *Config) {
		c.Providers = []ProviderConfig{{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}}
		c.AdminKeyHashes = []string{authtest.AdminKeyHash, rotatedHash}
	})
	// the fingerprint the log's config entry records
	rotatedID := logOf(t, a).Entries[0].Config.AdminKeys[1]
	if rotatedID == authtest.AdminKeyID {
		t.Fatalf("two admin keys have the fingerprint %q", rotatedID)
	}
	key, token, err := a.Keys().Create(context.Background(), NewKeyRequest{Name: "ci", Access: AccessWrite, Path: "/prod/"}, "t")
	if err != nil {
		t.Fatal(err)
	}
	// a stored key named "admin" is not recorded like the admin key
	impostor, impostorToken, err := a.Keys().Create(context.Background(), NewKeyRequest{Name: "admin", Access: AccessWrite, Path: "/prod/"}, "t")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		header  string
		wantErr error
		want    string
	}{
		{"Bearer " + token, nil, "key:ci (" + key.ID + ")"},
		// the authentication scheme is case-insensitive (RFC 7235, section 2.1)
		{"bearer " + token, nil, "key:ci (" + key.ID + ")"},
		{"BEARER " + token, nil, "key:ci (" + key.ID + ")"},
		{"Bearer " + impostorToken, nil, "key:admin (" + impostor.ID + ")"},
		{"Bearer " + adminKey, nil, "key:admin (" + authtest.AdminKeyID + ")"},
		{"bearer " + adminKey, nil, "key:admin (" + authtest.AdminKeyID + ")"},
		// each admin key listed is named by its own fingerprint
		{"Bearer " + rotated, nil, "key:admin (" + rotatedID + ")"},
		{"Bearer", ErrInvalidKey, ""},
		{"Bearer ", ErrInvalidKey, ""},
		{"Bearer " + adminKey + "x", ErrInvalidKey, ""},
		{"Bearer " + adminKey[:len(adminKey)-1] + "C", ErrInvalidKey, ""},
		{"Bearer " + strings.TrimPrefix(adminKey, AdminKeyPrefix), ErrInvalidKey, ""},
		// a key in the old format, which only had to be long
		{"Bearer admin-0123456789abcdef0123456789abcdef", ErrInvalidKey, ""},
		{"Bearer " + authtest.Secret, ErrInvalidKey, ""},
		{"Bearer realm_bogus_token", ErrInvalidKey, ""},
		{"Basic " + token, ErrInvalidKey, ""},
		{"", nil, ""},
	}
	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodPost, "/v1/chambers/prod/", nil)
		// bearer tokens are not subject to cross-origin checks
		r.Header.Set("Origin", "https://elsewhere.example")
		if tt.header != "" {
			r.Header.Set("Authorization", tt.header)
		}
		p, err := a.Authenticate(r)
		if !errors.Is(err, tt.wantErr) {
			t.Errorf("%q: err = %v, want %v", tt.header, err, tt.wantErr)
			continue
		}
		if got := ""; p != nil {
			got = p.Actor()
			if got != tt.want {
				t.Errorf("%q: actor = %q, want %q", tt.header, got, tt.want)
			}
		} else if tt.want != "" {
			t.Errorf("%q: no principal", tt.header)
		}
	}
}

// fakeGitHub serves GitHub's OAuth and user API endpoints. /user/teams
// serves teamPages one page at a time, linking each to the next as GitHub
// does; without teamPages it fails, so a sign-in that reads teams fails too.
func fakeGitHub(t *testing.T, emails, orgs string, teamPages ...string) *httptest.Server {
	t.Helper()
	var challenge string
	mux := http.NewServeMux()
	mux.HandleFunc("/login/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		challenge = q.Get("code_challenge")
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=gh-code&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("code") != "gh-code" || oauth2.S256ChallengeFromVerifier(r.PostForm.Get("code_verifier")) != challenge {
			http.Error(w, `{"error":"bad_verification_code"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"gh-token","token_type":"bearer"}`)
	})
	api := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer gh-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}
	}
	mux.HandleFunc("/user", api(`{"login":"octo","name":""}`))
	mux.HandleFunc("/user/emails", api(emails))
	mux.HandleFunc("/user/orgs", api(orgs))
	mux.HandleFunc("/user/teams", func(w http.ResponseWriter, r *http.Request) {
		if len(teamPages) == 0 {
			http.Error(w, "teams unavailable", http.StatusInternalServerError)
			return
		}
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			if _, err := fmt.Sscan(p, &page); err != nil || page < 1 || page > len(teamPages) {
				http.Error(w, "no such page", http.StatusNotFound)
				return
			}
		}
		if page < len(teamPages) {
			next := fmt.Sprintf("http://%s/user/teams?per_page=100&page=%d", r.Host, page+1)
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next", <http://%s/user/teams?per_page=100&page=%d>; rel="last"`, next, r.Host, len(teamPages)))
		}
		api(teamPages[page-1])(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestGitHubSignIn(t *testing.T) {
	tests := []struct {
		name, emails, orgs string
		wantStatus         int
		want               string
	}{
		{
			name:       "org member",
			emails:     `[{"email":"old@other.io","primary":false,"verified":true},{"email":"octo@other.io","primary":true,"verified":true}]`,
			orgs:       `[{"login":"Example-Org"}]`,
			wantStatus: http.StatusOK,
			want:       "octo@other.io viewer gh",
		},
		{
			name:       "not a member",
			emails:     `[{"email":"octo@other.io","primary":true,"verified":true}]`,
			orgs:       `[]`,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "unverified primary email",
			emails:     `[{"email":"octo@other.io","primary":true,"verified":false}]`,
			orgs:       `[{"login":"example-org"}]`,
			wantStatus: http.StatusUnauthorized,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := fakeGitHub(t, tt.emails, tt.orgs)
			a, srv := realmServer(t, func(c *Config) {
				c.Access = AccessConfig{Viewers: Grants{{GitHubOrgs: []string{"example-org"}}}}
				c.Providers = []ProviderConfig{{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}}
			})
			p := a.providers["gh"].(*githubProvider)
			p.endpoint = oauth2.Endpoint{AuthURL: gh.URL + "/login/oauth/authorize", TokenURL: gh.URL + "/login/oauth/access_token"}
			p.apiURL = gh.URL

			browser := authtest.Browser(t)
			if status, _ := get(t, browser, srv.URL+"/v1/auth/login/gh"); status != tt.wantStatus {
				t.Fatalf("sign-in = %d, want %d", status, tt.wantStatus)
			}
			if tt.want == "" {
				return
			}
			if status, body := get(t, browser, srv.URL+"/whoami"); status != http.StatusOK || body != tt.want {
				t.Fatalf("whoami = %d %q, want %q", status, body, tt.want)
			}
		})
	}
}

// sessionOf returns the session the browser holds for srv.
func sessionOf(t *testing.T, a *Authenticator, browser *http.Client, srv *httptest.Server) session {
	t.Helper()
	u, _ := url.Parse(srv.URL)
	for _, c := range browser.Jar.Cookies(u) {
		if c.Name == a.cookieName(SessionCookie) {
			var s session
			if err := a.sealer.open(SessionCookie, c.Value, &s); err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	t.Fatal("no session cookie")
	return session{}
}

// TestOIDCGroups signs in through a provider whose ID tokens carry groups:
// they grant roles, and the session keeps only those some grant names. When
// the token cannot carry every group, the user has none.
func TestOIDCGroups(t *testing.T) {
	// Auth0, for one, needs a URL-shaped name for custom claims.
	const claim = "https://realm.example.com/groups"
	issuer := authtest.NewIssuer(t, "")
	a, srv := realmServer(t, func(c *Config) {
		c.Access = AccessConfig{
			Admins:  Grants{{Groups: []string{"idp:realm-admins"}}},
			Editors: Grants{{Groups: []string{"idp:release"}, Paths: []string{"/prod/"}}},
			Viewers: Grants{{Emails: []string{"viewer@example.com"}}},
		}
		p := testOIDCProvider(c, "idp", issuer)
		p.GroupsClaim = claim
		c.Providers = []ProviderConfig{p}
	})
	many := []string{"realm-admins"}
	for i := range 300 {
		many = append(many, fmt.Sprintf("team-%03d", i))
	}
	// elsewhere returns claims that say where to find the named claim
	// rather than carrying it (OpenID Connect's distributed claims), as
	// Entra ID does past 200 groups, with the claims in extra.
	elsewhere := func(name string, extra map[string]any) map[string]any {
		claims := map[string]any{
			"_claim_names":   map[string]any{name: "src1"},
			"_claim_sources": map[string]any{"src1": map[string]any{"endpoint": "https://graph.example/v1.0/users/1/getMemberObjects"}},
		}
		maps.Copy(claims, extra)
		return claims
	}

	tests := []struct {
		name, email string
		claims      map[string]any
		wantStatus  int
		// who /whoami says is signed in, and the groups their session keeps
		want   string
		groups []string
	}{
		{"an admin group", "member@other.io", map[string]any{claim: []string{"unrelated", "realm-admins"}}, http.StatusOK, "member@other.io admin idp", []string{"realm-admins"}},
		{"a group on paths", "member@other.io", map[string]any{claim: []string{"release"}}, http.StatusOK, "member@other.io none idp [{/prod/ editor}]", []string{"release"}},
		{"groups and an email grant", "viewer@example.com", map[string]any{claim: []string{"release"}}, http.StatusOK, "viewer@example.com viewer idp [{/prod/ editor}]", []string{"release"}},
		{"one group as a string", "member@other.io", map[string]any{claim: "realm-admins"}, http.StatusOK, "member@other.io admin idp", []string{"realm-admins"}},
		{"sessions keep only granted groups", "member@other.io", map[string]any{claim: many}, http.StatusOK, "member@other.io admin idp", []string{"realm-admins"}},
		{"no granted groups", "viewer@example.com", map[string]any{claim: []string{"unrelated"}}, http.StatusOK, "viewer@example.com viewer idp", nil},
		{"no groups claim", "viewer@example.com", nil, http.StatusOK, "viewer@example.com viewer idp", nil},
		{"groups only in the claim it names", "member@other.io", map[string]any{"groups": []string{"realm-admins"}}, http.StatusForbidden, "", nil},
		{"groups elsewhere (Entra's overage)", "member@other.io", elsewhere(claim, nil), http.StatusForbidden, "", nil},
		{"groups elsewhere, and some in the token", "member@other.io", elsewhere(claim, map[string]any{claim: []string{"realm-admins"}}), http.StatusForbidden, "", nil},
		{"overage still signs in by email", "viewer@example.com", elsewhere(claim, map[string]any{claim: []string{"release"}}), http.StatusOK, "viewer@example.com viewer idp", nil},
		{"other claims elsewhere", "member@other.io", elsewhere("address", map[string]any{claim: []string{"realm-admins"}}), http.StatusOK, "member@other.io admin idp", []string{"realm-admins"}},
		{"too many groups to list (Entra's hasgroups)", "member@other.io", map[string]any{"hasgroups": true}, http.StatusForbidden, "", nil},
		{"not a list of strings", "member@other.io", map[string]any{claim: []any{"realm-admins", 7}}, http.StatusForbidden, "", nil},
		{"an object", "member@other.io", map[string]any{claim: map[string]any{"realm-admins": true}}, http.StatusForbidden, "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issuer.SignInAs(tt.email, true)
			for name, value := range tt.claims {
				issuer.SetClaim(name, value)
				defer issuer.SetClaim(name, nil)
			}
			browser := authtest.Browser(t)
			if status, _ := get(t, browser, srv.URL+"/v1/auth/login/idp"); status != tt.wantStatus {
				t.Fatalf("sign-in = %d, want %d", status, tt.wantStatus)
			}
			if tt.want == "" {
				return
			}
			if status, body := get(t, browser, srv.URL+"/whoami"); status != http.StatusOK || body != tt.want {
				t.Fatalf("whoami = %d %q, want %q", status, body, tt.want)
			}
			if s := sessionOf(t, a, browser, srv); !slices.Equal(s.Groups, tt.groups) {
				t.Errorf("session groups = %q, want %q", s.Groups, tt.groups)
			}
		})
	}
}

// TestGitHubTeams signs in through GitHub, whose groups are teams, named
// <org>/<team-slug> in any case.
func TestGitHubTeams(t *testing.T) {
	const emails = `[{"email":"octo@other.io","primary":true,"verified":true}]`
	team := func(org, slug string) string {
		return fmt.Sprintf(`{"slug":%q,"name":"Display Name","organization":{"login":%q}}`, slug, org)
	}
	var tooMany []string
	for range 11 {
		tooMany = append(tooMany, "["+team("Example-Org", "release")+"]")
	}
	access := AccessConfig{
		Editors: Grants{{Groups: []string{"gh:example-org/release"}}},
		Viewers: Grants{{GitHubOrgs: []string{"example-org"}}},
	}

	tests := []struct {
		name       string
		access     AccessConfig
		teamPages  []string
		wantStatus int
		want       string
		groups     []string
	}{
		{"a team", access, []string{"[" + team("Example-Org", "release") + "," + team("example-org", "docs") + "]"}, http.StatusOK, "octo@other.io editor gh", []string{"example-org/release"}},
		{"teams over several pages", access, []string{"[" + team("example-org", "docs") + "]", "[]", "[" + team("EXAMPLE-ORG", "release") + "]"}, http.StatusOK, "octo@other.io editor gh", []string{"example-org/release"}},
		{"a team of another organization", access, []string{"[" + team("other-org", "release") + "]"}, http.StatusOK, "octo@other.io viewer gh", nil},
		{"more teams than realm reads", access, tooMany, http.StatusOK, "octo@other.io viewer gh", nil},
		{"teams cannot be read", access, nil, http.StatusUnauthorized, "", nil},
		{"teams are not read when no grant names one", AccessConfig{Viewers: Grants{{GitHubOrgs: []string{"example-org"}}}}, nil, http.StatusOK, "octo@other.io viewer gh", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := fakeGitHub(t, emails, `[{"login":"Example-Org"}]`, tt.teamPages...)
			a, srv := realmServer(t, func(c *Config) {
				c.Access = tt.access
				c.Providers = []ProviderConfig{{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}}
			})
			useFakeGitHub(a, "gh", gh)
			browser := authtest.Browser(t)
			if status, _ := get(t, browser, srv.URL+"/v1/auth/login/gh"); status != tt.wantStatus {
				t.Fatalf("sign-in = %d, want %d", status, tt.wantStatus)
			}
			if tt.want == "" {
				return
			}
			if status, body := get(t, browser, srv.URL+"/whoami"); status != http.StatusOK || body != tt.want {
				t.Fatalf("whoami = %d %q, want %q", status, body, tt.want)
			}
			if s := sessionOf(t, a, browser, srv); !slices.Equal(s.Groups, tt.groups) {
				t.Errorf("session groups = %q, want %q", s.Groups, tt.groups)
			}
		})
	}
}

func TestNextLink(t *testing.T) {
	tests := []struct{ name, header, want string }{
		{"none", "", ""},
		{"next and last", `<https://api.github.com/user/teams?per_page=100&page=2>; rel="next", <https://api.github.com/user/teams?per_page=100&page=5>; rel="last"`, "https://api.github.com/user/teams?per_page=100&page=2"},
		{"next listed last", `<https://api.github.com/x?page=1>; rel="prev", <https://api.github.com/x?page=3>; rel="next"`, "https://api.github.com/x?page=3"},
		{"the last page", `<https://api.github.com/x?page=1>; rel="first", <https://api.github.com/x?page=4>; rel="prev"`, ""},
		{"several relations", `<https://api.github.com/x?page=2>; rel="last next"`, "https://api.github.com/x?page=2"},
		{"other parameters", `<https://api.github.com/x?page=2>; type="text/html"; rel=next`, "https://api.github.com/x?page=2"},
		{"not a link", `https://api.github.com/x?page=2; rel="next"`, ""},
		{"a relation that only starts with next", `<https://api.github.com/x?page=2>; rel="nextish"`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := nextLink(tt.header); got != tt.want {
				t.Errorf("nextLink = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestGitHubAPIStaysOnGitHub checks that the user's GitHub token is sent
// only to the GitHub API, whatever a page links to next.
func TestGitHubAPIStaysOnGitHub(t *testing.T) {
	p := &githubProvider{apiURL: "https://api.github.com"}
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("requested %s", r.URL)
		return nil, errors.New("no requests expected")
	})}
	for _, target := range []string{
		"https://evil.example/user/teams?page=2",
		"https://api.github.com.evil.example/user/teams?page=2",
		"http://api.github.com/user/teams?page=2",
	} {
		var v any
		if _, err := p.getURL(context.Background(), client, target, &v); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Errorf("%s: error = %v, want a refusal", target, err)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// useFakeGitHub points the GitHub provider named name at a fake GitHub.
func useFakeGitHub(a *Authenticator, name string, gh *httptest.Server) {
	p := a.providers[name].(*githubProvider)
	p.endpoint = oauth2.Endpoint{AuthURL: gh.URL + "/login/oauth/authorize", TokenURL: gh.URL + "/login/oauth/access_token"}
	p.apiURL = gh.URL
}

func TestHostedDomain(t *testing.T) {
	issuer := authtest.NewIssuer(t, "someone@example.com")
	_, srv := realmServer(t, func(c *Config) {
		c.Access = AccessConfig{Viewers: Grants{{Domains: []string{"example.com"}}}}
		google := testOIDCProvider(c, "google", issuer)
		google.HostedDomains = []string{"Example.com"}
		c.Providers = []ProviderConfig{google}
	})
	tests := []struct {
		name       string
		hd         any
		wantStatus int
	}{
		{"workspace account", "example.com", http.StatusOK},
		{"workspace account, other case", "EXAMPLE.COM", http.StatusOK},
		{"consumer account with a company address", nil, http.StatusUnauthorized},
		{"another workspace", "other.io", http.StatusUnauthorized},
		{"hd of the wrong type", true, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issuer.SetClaim("hd", tt.hd)
			browser := authtest.Browser(t)
			if status, _ := get(t, browser, srv.URL+"/v1/auth/login/google"); status != tt.wantStatus {
				t.Fatalf("sign-in = %d, want %d", status, tt.wantStatus)
			}
			if got := issuer.LastAuthorize().Get("hd"); got != "example.com" {
				t.Errorf("authorization request hd = %q, want the configured domain as a hint", got)
			}
			wantWhoami := http.StatusUnauthorized
			if tt.wantStatus == http.StatusOK {
				wantWhoami = http.StatusOK
			}
			if status, _ := get(t, browser, srv.URL+"/whoami"); status != wantWhoami {
				t.Fatalf("whoami = %d, want %d", status, wantWhoami)
			}
		})
	}
}

// TestSessionsFollowProviderConfig verifies that sessions end when the
// provider they came from is removed, or restricted to hosted domains they
// do not belong to.
func TestSessionsFollowProviderConfig(t *testing.T) {
	issuer := authtest.NewIssuer(t, "someone@example.com")
	access := AccessConfig{Viewers: Grants{{Domains: []string{"example.com"}}}}
	var google ProviderConfig
	_, srv := realmServer(t, func(c *Config) {
		google = testOIDCProvider(c, "google", issuer)
		c.Access = access
		c.Providers = []ProviderConfig{google}
	})
	issuer.SetClaim("hd", "example.com")
	browser := authtest.Browser(t)
	if status, _ := get(t, browser, srv.URL+"/v1/auth/login/google"); status != http.StatusOK {
		t.Fatalf("sign-in = %d", status)
	}
	u, _ := url.Parse(srv.URL)
	cookies := browser.Jar.Cookies(u)

	restricted := google
	restricted.HostedDomains = []string{"corp.example"}
	allowed := google
	allowed.HostedDomains = []string{"example.com"}
	other := ProviderConfig{Name: "other", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}
	tests := []struct {
		name      string
		providers []ProviderConfig
		signedIn  bool
	}{
		{"unchanged", []ProviderConfig{google}, true},
		{"its domain is allowed", []ProviderConfig{allowed}, true},
		{"provider removed", []ProviderConfig{other}, false},
		{"restricted to another domain", []ProviderConfig{restricted}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{ExternalURL: srv.URL, Access: access, Providers: tt.providers}
			withRefs(t, &cfg)
			a, err := New(context.Background(), cfg, newStorage(t))
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, srv.URL+"/v1/chambers/", nil)
			for _, c := range cookies {
				r.AddCookie(c)
			}
			p, err := a.Authenticate(r)
			if err != nil {
				t.Fatal(err)
			}
			if (p != nil) != tt.signedIn {
				t.Fatalf("principal = %+v, want signed in: %v", p, tt.signedIn)
			}
		})
	}
}

func TestAuthoritativeDomains(t *testing.T) {
	corp := authtest.NewIssuer(t, "")
	partner := authtest.NewIssuer(t, "")
	gh := fakeGitHub(t, `[{"email":"former@example.com","primary":true,"verified":true}]`, `[]`)
	a, srv := realmServer(t, func(c *Config) {
		c.Access = AccessConfig{
			Admins:  Grants{{Emails: []string{"former@example.com"}}},
			Editors: Grants{{Domains: []string{"example.com"}}},
			Viewers: Grants{{Domains: []string{"partner.io"}}},
		}
		corpProvider := testOIDCProvider(c, "corp", corp)
		corpProvider.AuthoritativeDomains = []string{"example.com"}
		c.Providers = []ProviderConfig{
			corpProvider,
			testOIDCProvider(c, "partner", partner),
			{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"},
		}
	})
	useFakeGitHub(a, "gh", gh)

	tests := []struct {
		name, provider, email string
		issuer                *authtest.Issuer
		wantStatus            int
		want                  string
	}{
		{"authoritative provider", "corp", "someone@example.com", corp, http.StatusOK, "someone@example.com editor corp"},
		{"authoritative provider, email grant", "corp", "former@example.com", corp, http.StatusOK, "former@example.com admin corp"},
		{"other OIDC provider for a claimed domain", "partner", "someone@example.com", partner, http.StatusForbidden, ""},
		{"GitHub email in a claimed domain", "gh", "", nil, http.StatusForbidden, ""},
		{"unclaimed domain through any provider", "partner", "guest@partner.io", partner, http.StatusOK, "guest@partner.io viewer partner"},
		{"unclaimed domain through the authoritative provider", "corp", "guest@partner.io", corp, http.StatusOK, "guest@partner.io viewer corp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.issuer != nil {
				tt.issuer.SignInAs(tt.email, true)
			}
			browser := authtest.Browser(t)
			if status, _ := get(t, browser, srv.URL+"/v1/auth/login/"+tt.provider); status != tt.wantStatus {
				t.Fatalf("sign-in = %d, want %d", status, tt.wantStatus)
			}
			if tt.want == "" {
				return
			}
			if status, body := get(t, browser, srv.URL+"/whoami"); status != http.StatusOK || body != tt.want {
				t.Fatalf("whoami = %d %q, want %q", status, body, tt.want)
			}
		})
	}

	// A session issued before a provider claimed the domain stops matching
	// domain grants once it does, since roles are recomputed per request.
	s := session{Email: "someone@example.com", Provider: "partner", Expires: time.Now().Add(time.Hour).Unix()}
	sealed, err := a.sealer.seal(SessionCookie, s)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/whoami", nil)
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: sealed})
	if p, err := a.Authenticate(r); p != nil || err != nil {
		t.Errorf("session from a non-authoritative provider = %+v, %v", p, err)
	}
}

func TestGitHubOrgsExpire(t *testing.T) {
	a, _ := realmServer(t, func(c *Config) {
		c.GitHubOrgsTTL = "1h"
		c.Access = AccessConfig{
			Admins: Grants{{Emails: []string{"lead@other.io"}}},
			Editors: Grants{
				{GitHubOrgs: []string{"example-org"}},
				{GitHubOrgs: []string{"tenants-org"}, Paths: []string{"/prod/tenants/"}},
				{Emails: []string{"pat@other.io"}, Paths: []string{"/prod/"}},
			},
			Viewers: Grants{{Domains: []string{"other.io"}, GitHubOrgs: []string{"viewers-org"}}},
		}
		c.Providers = []ProviderConfig{{Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}}
	})
	now := time.Now()
	fresh, stale := now.Add(-time.Minute).Unix(), now.Add(-2*time.Hour).Unix()

	tests := []struct {
		name   string
		email  string
		orgs   []string
		orgsAt int64
		// the principal's role and paths; "" when there is none, so the
		// user must sign in again
		want string
	}{
		{"fresh org grant", "octo@other.io", []string{"example-org"}, fresh, "editor []"},
		{"stale org grant", "octo@else.io", []string{"viewers-org"}, stale, ""},
		{"stale org grant above the user's other grants", "octo@other.io", []string{"example-org"}, stale, ""},
		{"stale org grant the user does not need", "lead@other.io", []string{"example-org"}, stale, "admin []"},
		{"stale org grant matching another grant's role", "octo@other.io", []string{"viewers-org"}, stale, "viewer []"},
		{"session from before orgsAt existed", "octo@else.io", []string{"viewers-org"}, 0, ""},
		{"no orgs", "octo@other.io", nil, 0, "viewer []"},
		{"fresh org grant on a path", "octo@else.io", []string{"tenants-org"}, fresh, "none [{/prod/tenants/ editor}]"},
		{"stale org grant on a path", "octo@else.io", []string{"tenants-org"}, stale, ""},
		{"stale org grant on a path above the user's other grants", "octo@other.io", []string{"tenants-org"}, stale, ""},
		{"stale org grant on a path the user's other grants cover", "pat@other.io", []string{"tenants-org"}, stale, "viewer [{/prod/ editor}]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sealed, err := a.sealer.seal(SessionCookie, session{Email: tt.email, Provider: "gh", GitHubOrgs: tt.orgs, GroupsAt: tt.orgsAt, Expires: now.Add(time.Hour).Unix()})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, "/whoami", nil)
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: sealed})
			p, err := a.Authenticate(r)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if p != nil {
				got = fmt.Sprintf("%v %v", p.Role, p.Paths)
			}
			if got != tt.want {
				t.Errorf("principal = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestGroupsExpire covers groupsTTL: groups, GitHub teams, and GitHub
// organizations read at sign-in are trusted for that long, after which a
// user who owes a role to one must sign in again.
func TestGroupsExpire(t *testing.T) {
	issuer := authtest.NewIssuer(t, "")
	a, _ := realmServer(t, func(c *Config) {
		c.GroupsTTL = "30m"
		c.Access = AccessConfig{
			Admins: Grants{{Groups: []string{"idp:realm-admins"}}},
			Editors: Grants{
				{Groups: []string{"gh:example-org/release"}},
				{Groups: []string{"idp:release"}, Paths: []string{"/prod/"}},
				{GitHubOrgs: []string{"example-org"}},
			},
			Viewers: Grants{{Domains: []string{"example.com"}}},
		}
		p := testOIDCProvider(c, "idp", issuer)
		p.GroupsClaim = "groups"
		c.Providers = []ProviderConfig{p, {Name: "gh", Type: ProviderGitHub, ClientID: "id", ClientSecret: "secret"}}
	})
	now := time.Now()
	fresh, stale := now.Add(-time.Minute).Unix(), now.Add(-45*time.Minute).Unix()

	tests := []struct {
		name, provider, email string
		orgs, groups          []string
		at                    int64
		// the principal's role and paths; "" when there is none, so the
		// user must sign in again
		want string
	}{
		{"fresh group", "idp", "someone@other.io", nil, []string{"realm-admins"}, fresh, "admin []"},
		{"stale group", "idp", "someone@other.io", nil, []string{"realm-admins"}, stale, ""},
		{"stale group above the user's other grants", "idp", "someone@example.com", nil, []string{"realm-admins"}, stale, ""},
		{"stale group on a path", "idp", "someone@example.com", nil, []string{"release"}, stale, ""},
		{"stale group the user does not need", "idp", "someone@example.com", nil, []string{"unrelated"}, stale, "viewer []"},
		{"groups in a session with no time", "idp", "someone@other.io", nil, []string{"realm-admins"}, 0, ""},
		{"fresh team", "gh", "octo@other.io", nil, []string{"example-org/release"}, fresh, "editor []"},
		{"stale team", "gh", "octo@other.io", nil, []string{"example-org/release"}, stale, ""},
		// groupsTTL covers organizations too: 45 minutes is within
		// githubOrgsTTL's default of an hour, but not within groupsTTL
		{"stale organization", "gh", "octo@other.io", []string{"example-org"}, nil, stale, ""},
		{"fresh organization", "gh", "octo@other.io", []string{"example-org"}, nil, fresh, "editor []"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sealed, err := a.sealer.seal(SessionCookie, session{Email: tt.email, Provider: tt.provider, GitHubOrgs: tt.orgs, Groups: tt.groups, GroupsAt: tt.at, Expires: now.Add(time.Hour).Unix()})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, "/whoami", nil)
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: sealed})
			p, err := a.Authenticate(r)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if p != nil {
				got = fmt.Sprintf("%v %v", p.Role, p.Paths)
			}
			if got != tt.want {
				t.Errorf("principal = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestSessionsBeforeGroups checks that sessions issued before groups
// existed, which named the time of sign-in "orgsAt", are still checked.
func TestSessionsBeforeGroups(t *testing.T) {
	var s session
	if err := json.Unmarshal([]byte(`{"email":"octo@other.io","provider":"gh","githubOrgs":["example-org"],"orgsAt":1700000000,"exp":1}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.GroupsAt != 1700000000 {
		t.Errorf("GroupsAt = %d, want the session's orgsAt", s.GroupsAt)
	}
}

// TestAdminKeyOnly covers a server with an admin key and no sign-in
// providers: the admin key administers, stored keys work, and session
// cookies are ignored rather than opened.
func TestAdminKeyOnly(t *testing.T) {
	adminKey := authtest.AdminKey
	a, err := New(context.Background(), Config{Secret: authtest.SecretRef(t), AdminKeyHashes: []string{authtest.AdminKeyHash}}, newStorage(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Providers(); len(got) != 0 {
		t.Fatalf("providers = %v, want none", got)
	}

	r := httptest.NewRequest(http.MethodPost, "/v1/keys", nil)
	r.Header.Set("Authorization", "Bearer "+adminKey)
	p, err := a.Authenticate(r)
	if err != nil {
		t.Fatal(err)
	}
	if !p.IsAdmin() || !p.CanWrite("/prod/") || !p.CanReadCatalog() || !p.IsSecretKey() || p.Kind != KindAdminKey {
		t.Fatalf("admin key principal = %+v, want an administrator", p)
	}

	_, token, err := a.Keys().Create(context.Background(), NewKeyRequest{Name: "svc", Access: AccessRead}, p.Actor())
	if err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest(http.MethodGet, "/v1/chambers/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if p, err := a.Authenticate(r); err != nil || p.Kind != KindKey || p.IsAdmin() {
		t.Fatalf("stored key: principal = %+v, err = %v; want a non-admin key", p, err)
	}

	r = httptest.NewRequest(http.MethodGet, "/v1/chambers/", nil)
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: "anything"})
	if p, err := a.Authenticate(r); p != nil || err != nil {
		t.Fatalf("session cookie: principal = %+v, err = %v; want neither", p, err)
	}

	// logout must not touch the missing external URL
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, LogoutPath, nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d", w.Code)
	}
}

// TestHostPrefixedCookies verifies that over HTTPS the session and sign-in
// cookies carry the "__Host-" prefix, so a sibling subdomain cannot plant
// them, and that an unprefixed cookie is ignored.
func TestHostPrefixedCookies(t *testing.T) {
	issuer := authtest.NewIssuer(t, "owner@example.com")
	cfg := Config{
		ExternalURL: "https://realm.example",
		Access:      AccessConfig{Admins: Grants{{Emails: []string{"owner@example.com"}}}},
		Providers:   []ProviderConfig{{Name: "test", Type: ProviderOIDC, Issuer: issuer.URL, ClientID: authtest.ClientID, ClientSecret: authtest.ClientSecret}},
	}
	withRefs(t, &cfg)
	a, err := New(context.Background(), cfg, newStorage(t))
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://realm.example/v1/auth/login/test", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("login = %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "__Host-realm_login" || cookies[0].Path != "/" || !cookies[0].Secure || cookies[0].Domain != "" {
		t.Fatalf("login cookies = %+v", cookies)
	}

	sealed, err := a.sealer.seal(SessionCookie, session{Email: "owner@example.com", Provider: "test", Expires: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		cookie   string
		signedIn bool
	}{
		{"__Host-realm_session", true},
		{"realm_session", false}, // could have been planted by a sibling subdomain
	} {
		r := httptest.NewRequest(http.MethodGet, "https://realm.example/v1/chambers/", nil)
		r.AddCookie(&http.Cookie{Name: tt.cookie, Value: sealed})
		p, err := a.Authenticate(r)
		if err != nil || (p != nil) != tt.signedIn {
			t.Errorf("cookie %s: principal = %+v, %v; want signed in: %v", tt.cookie, p, err, tt.signedIn)
		}
	}
}

// withRefs gives cfg, as a test writes it, what realm needs of a config:
// a reference to authtest.Secret unless it names a secret, and its
// providers' client secrets as references.
func withRefs(t *testing.T, cfg *Config) {
	t.Helper()
	if cfg.Secret == "" {
		cfg.Secret = authtest.SecretRef(t)
	}
	for i := range cfg.Providers {
		if cs := &cfg.Providers[i].ClientSecret; *cs != "" && !strings.HasPrefix(*cs, "$") {
			*cs = authtest.Ref(t, *cs)
		}
	}
}

// TestLeakedSecret: realm refuses its server secret, or a fallback secret,
// presented as a bearer token, and logs that it has leaked.
func TestLeakedSecret(t *testing.T) {
	fallback := authtest.NewSecret(t)
	a := startServer(t, newStorage(t), secrets(t, authtest.Secret, fallback))
	tests := []struct {
		name, token, logged string
	}{
		{"the secret", authtest.Secret, `"setting":"auth.secret"`},
		{"a fallback secret", fallback, `"setting":"auth.fallbackSecrets[0]"`},
		{"another secret", authtest.NewSecret(t), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			r := httptest.NewRequest(http.MethodGet, "/v1/chambers/", nil)
			r = r.WithContext(logging.New(&logs).WithContext(r.Context()))
			r.Header.Set("Authorization", "Bearer "+tt.token)
			if p, err := a.Authenticate(r); p != nil || !errors.Is(err, ErrInvalidKey) {
				t.Errorf("Authenticate = %+v, %v; want ErrInvalidKey", p, err)
			}
			got := logs.String()
			if tt.logged == "" {
				if got != "" {
					t.Errorf("logged %s, want nothing", got)
				}
				return
			}
			if !strings.Contains(got, `"level":"error"`) || !strings.Contains(got, tt.logged) || !strings.Contains(got, "leaked") {
				t.Errorf("logged %q, want an error naming %s, saying it leaked", got, tt.logged)
			}
			if strings.Contains(got, tt.token) {
				t.Errorf("the log shows the secret: %s", got)
			}
		})
	}
}

// TestCookiesAcrossSecrets: a server opens the cookies of a server with the
// same secret, and never those of its fallback secrets, so a rotation, or a
// leak, ends every session made with the old secret.
func TestCookiesAcrossSecrets(t *testing.T) {
	issuer := authtest.NewIssuer(t, "owner@example.com")
	oldSecret, newSecret := authtest.NewSecret(t), authtest.NewSecret(t)
	strg := newStorage(t)
	server := func(secret string, fallbacks ...string) *httptest.Server {
		s := secrets(t, secret, fallbacks...)
		_, srv := realmServerOn(t, strg, func(c *Config) {
			c.Secret, c.FallbackSecrets = s.Secret, s.FallbackSecrets
			c.Access = AccessConfig{Admins: Grants{{Emails: []string{"owner@example.com"}}}}
			c.Providers = []ProviderConfig{testOIDCProvider(c, "test", issuer)}
		})
		return srv
	}
	signedIn := server(oldSecret)
	browser := authtest.Browser(t)
	if status, _ := get(t, browser, signedIn.URL+"/v1/auth/login/test"); status != http.StatusOK {
		t.Fatalf("sign-in = %d", status)
	}
	u, _ := url.Parse(signedIn.URL)
	cookies := browser.Jar.Cookies(u)
	for _, tt := range []struct {
		name   string
		srv    *httptest.Server
		status int
	}{
		{"a replica with the same secret", server(oldSecret), http.StatusOK},
		{"a server with the old secret as a fallback", server(newSecret, oldSecret), http.StatusUnauthorized},
		{"a server with another secret", server(newSecret), http.StatusUnauthorized},
	} {
		req, _ := http.NewRequest(http.MethodGet, tt.srv.URL+"/whoami", nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tt.status {
			t.Errorf("%s: whoami = %d, want %d", tt.name, res.StatusCode, tt.status)
		}
	}
}
