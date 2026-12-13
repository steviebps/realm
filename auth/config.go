package auth

import (
	"bytes"
	"cmp"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/utils"
)

// DefaultSessionTTL is how long a UI sign-in lasts.
const DefaultSessionTTL = 12 * time.Hour

// DefaultGroupsTTL is how long the groups, GitHub teams, and GitHub
// organizations read at sign-in are trusted.
const DefaultGroupsTTL = time.Hour

// DefaultGitHubOrgsTTL is the old name of DefaultGroupsTTL.
//
// Deprecated: use DefaultGroupsTTL.
const DefaultGitHubOrgsTTL = DefaultGroupsTTL

// Config enables authentication on the server. Without it every request is
// allowed. Secrets may reference environment variables as ${NAME}.
//
// It needs sign-in providers, an admin key, or both. Without providers
// nobody can sign in to the UI and only API keys authenticate, so
// externalURL, sessionSecret, and access are not needed.
//
//	"auth": {
//	  "adminKey": "${REALM_ADMIN_KEY}",
//	  "externalURL": "https://realm.example.com",
//	  "sessionSecret": "${REALM_SESSION_SECRET}",
//	  "access": {
//	    "admins":  {"emails": ["owner@example.com"]},
//	    "editors": [
//	      {"githubOrgs": ["example-org"]},
//	      {"groups": ["okta:release-engineers"], "paths": ["/prod/"]},
//	      {"domains": ["example.com"], "paths": ["/prod/tenants/"]}
//	    ],
//	    "viewers": {"domains": ["example.com"]}
//	  },
//	  "providers": [
//	    {"name": "google", "type": "oidc", "issuer": "https://accounts.google.com",
//	     "clientId": "…", "clientSecret": "${GOOGLE_CLIENT_SECRET}",
//	     "hostedDomains": ["example.com"], "authoritativeDomains": ["example.com"]},
//	    {"name": "okta", "type": "oidc", "issuer": "https://example.okta.com",
//	     "clientId": "…", "clientSecret": "${OKTA_CLIENT_SECRET}", "groupsClaim": "groups"},
//	    {"name": "github", "type": "github", "clientId": "…", "clientSecret": "${GITHUB_CLIENT_SECRET}"}
//	  ]
//	}
type Config struct {
	// AdminKey, if set, is an API key with administrator rights, presented
	// as a bearer token like any other. It is declared here rather than
	// stored, so headless installs have a first credential: it may read and
	// change every chamber, edit the catalog, and create and revoke the
	// stored keys. It must be at least 32 characters (for example the output
	// of `openssl rand -hex 32`) and is usually an environment reference.
	// Change it and restart the server to rotate it.
	AdminKey string `json:"adminKey,omitempty"`
	// ExternalURL is the address users reach the server at; sign-in
	// callbacks are registered with providers under it. Required with
	// providers.
	ExternalURL string `json:"externalURL,omitempty"`
	// SessionSecret signs and encrypts session cookies. It must be at least
	// 32 characters and shared by every replica. Required with providers.
	SessionSecret string `json:"sessionSecret,omitempty"`
	// SessionTTL is a Go duration such as "12h"; DefaultSessionTTL if empty.
	SessionTTL string `json:"sessionTTL,omitempty"`
	// GroupsTTL is a Go duration bounding how long the groups, GitHub
	// teams, and GitHub organizations read at sign-in are trusted;
	// DefaultGroupsTTL if empty. After it, a user who owes a role to one of
	// them must sign in again, which reads them afresh.
	GroupsTTL string `json:"groupsTTL,omitempty"`
	// GitHubOrgsTTL is the old name of GroupsTTL, still accepted. Setting
	// both is refused.
	GitHubOrgsTTL string           `json:"githubOrgsTTL,omitempty"`
	Access        AccessConfig     `json:"access"`
	Providers     []ProviderConfig `json:"providers"`
	// SigningKey signs the access log: an ECDSA P-256 private key in
	// PKCS#8 PEM (`openssl genpkey -algorithm EC -pkeyopt
	// ec_paramgen_curve:P-256`), usually an environment reference, shared
	// by every replica like SessionSecret. With one, realm ignores entries
	// that are unsigned or whose signature fails; without one, the log is
	// unsigned and nothing in it is checked.
	SigningKey string `json:"signingKey,omitempty"`
	// PreviousSigningKeys are the public keys (PEM) of signing keys being
	// rotated out. realm accepts the entries they signed, and signs a
	// checkpoint with SigningKey, after which they can be removed.
	PreviousSigningKeys []string `json:"previousSigningKeys,omitempty"`
	// AdoptUnsigned, for one start, adopts what the access log's unsigned
	// entries say (those written before SigningKey was set) in a signed
	// checkpoint. realm refuses to start with it once a signed checkpoint
	// exists, so it cannot be left on.
	AdoptUnsigned bool `json:"adoptUnsigned,omitempty"`

	// adminKeyHash is the SHA-256 of AdminKey, or "" without one.
	adminKeyHash string
	sessionTTL   time.Duration
	groupsTTL    time.Duration
	external     *url.URL
	// domainOwners maps a lowercased email domain to the names of the
	// providers authoritative for it.
	domainOwners map[string][]string
	// grants holds every grant of Access with its role, and its paths and
	// groups in canonical form.
	grants []roleGrant
	// grantedGroups maps a provider's name to the groups of its sign-ins
	// that some grant names.
	grantedGroups map[string]map[string]bool
	// signer signs the access log; nil without SigningKey.
	signer *logSigner
	// verifiers are the public keys of SigningKey and PreviousSigningKeys,
	// by keyID; previousKeyIDs are those of PreviousSigningKeys, in order.
	verifiers      map[string]*ecdsa.PublicKey
	previousKeyIDs []string
}

// AccessConfig grants roles to signed-in users. Each role takes one grant or
// a list of them. A user's role on a chamber is the highest role among the
// grants that match them and cover the chamber's path; users matching no
// grant are refused.
type AccessConfig struct {
	Admins  Grants `json:"admins"`
	Editors Grants `json:"editors"`
	Viewers Grants `json:"viewers"`
}

// Grant matches users by verified email address, email domain, GitHub
// organization membership (GitHub sign-ins only), or group, and gives them
// its role on the chambers at and beneath Paths. Email and domain entries
// for a domain that a provider is authoritative for (see
// ProviderConfig.AuthoritativeDomains) match only users who signed in
// through such a provider.
type Grant struct {
	Emails     []string `json:"emails,omitempty"`
	Domains    []string `json:"domains,omitempty"`
	GitHubOrgs []string `json:"githubOrgs,omitempty"`
	// Groups names groups as "<provider name>:<group>". A group matches only
	// the sign-ins of the provider it names, so nobody can sign in through
	// another provider with a group of the same name. An OIDC provider's
	// groups come from its GroupsClaim and are written exactly as the
	// provider sends them (Entra ID sends object IDs, Keycloak full paths
	// such as "/eng/release"). A GitHub sign-in's groups are its teams,
	// "<org>/<team-slug>", in any case, as GitHub names are.
	Groups []string `json:"groups,omitempty"`
	// Paths limits the grant to the chambers at and beneath these paths, as
	// it limits an API key: "/prod/" covers "/prod/" and "/prod/checkout/",
	// but not "/production/". Without Paths the grant covers every chamber.
	// Admin grants cannot have paths: administrators manage API keys and
	// the attribute catalog, which belong to the whole realm.
	Paths []string `json:"paths,omitempty"`
}

// Grants are the grants of one role. In JSON a role takes one grant object
// or an array of them, so configs written before roles took lists, with one
// object per role, stay valid.
type Grants []Grant

// UnmarshalJSON accepts a grant object, an array of grant objects, or null
// (no grants). Like the rest of the server config, it refuses fields a grant
// does not have: a misspelled "paths" would otherwise give its role on every
// chamber.
func (g *Grants) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*g = nil
		return nil
	}
	var list []Grant
	var err error
	if bytes.HasPrefix(b, []byte("[")) {
		err = utils.ReadRequiredInterfaceWith(bytes.NewReader(b), &list)
	} else {
		list = make([]Grant, 1)
		err = utils.ReadRequiredInterfaceWith(bytes.NewReader(b), &list[0])
	}
	if err != nil {
		return fmt.Errorf("invalid grant: %w", err)
	}
	*g = list
	return nil
}

// roleGrant is a grant with its role. Its paths are canonical, and nil when
// it covers every chamber; its GitHub teams are lowercased.
type roleGrant struct {
	role  Role
	grant Grant
}

// ProviderConfig is a sign-in provider.
type ProviderConfig struct {
	// Name identifies the provider in callback URLs: <externalURL>/v1/auth/callback/<name>.
	Name string `json:"name"`
	// Type is "oidc" (any OpenID Connect issuer) or "github".
	Type string `json:"type"`
	// DisplayName labels the sign-in button; defaults to Name.
	DisplayName string `json:"displayName,omitempty"`
	// Issuer is the OIDC issuer URL, used for discovery.
	Issuer       string   `json:"issuer,omitempty"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret"`
	Scopes       []string `json:"scopes,omitempty"`
	// HostedDomains (OIDC only) refuses sign-ins whose ID token does not
	// carry an "hd" (hosted domain) claim naming one of these domains. Google
	// sets "hd" for Google Workspace accounts only, so this keeps out
	// consumer Google accounts registered with a company address.
	HostedDomains []string `json:"hostedDomains,omitempty"`
	// AuthoritativeDomains (OIDC only) makes this provider the authority for
	// email addresses in these domains: once any provider claims a domain,
	// email and domain grants for its addresses match only users who signed
	// in through a provider claiming it. Without it, every provider can vouch
	// for every address, including GitHub, which accepts any verified email.
	AuthoritativeDomains []string `json:"authoritativeDomains,omitempty"`
	// GroupsClaim (OIDC only) names the claim of the ID token that lists the
	// user's groups, for grants' Groups. It can have any name; Auth0, for
	// one, needs a URL-shaped name for custom claims. When the token does
	// not carry every group (Entra ID, past 200, says where to look them up
	// instead), the user has none. Without it, the provider's sign-ins have
	// no groups. GitHub sign-ins have their teams as groups.
	GroupsClaim string `json:"groupsClaim,omitempty"`
}

const (
	ProviderOIDC   = "oidc"
	ProviderGitHub = "github"
)

// validate checks the configuration, expands environment references in
// secrets, and fills defaults.
func (c *Config) validate() error {
	if c.AdminKey != "" {
		// A reference to an unset variable expands to "", which must not
		// quietly turn the admin key off.
		key := utils.ExpandEnvRef(c.AdminKey)
		if len(key) < 32 {
			if key == c.AdminKey {
				// a literal key: never echo a secret into the log
				return fmt.Errorf("auth.adminKey must be at least 32 characters (it has %d)", len(key))
			}
			return fmt.Errorf("auth.adminKey must be at least 32 characters (%s holds %d)", c.AdminKey, len(key))
		}
		c.adminKeyHash = hashSecret(key)
		c.AdminKey = ""
	}
	if err := c.parseSigningKeys(); err != nil {
		return err
	}
	if len(c.Providers) == 0 {
		// Nobody signs in and access is unused, but a broken grant is still
		// a mistake to report.
		if err := c.validateAccess(); err != nil {
			return err
		}
		if c.adminKeyHash == "" {
			return errors.New("auth needs at least one sign-in provider (auth.providers) or an auth.adminKey")
		}
		return nil
	}

	var err error
	if c.external, err = url.Parse(strings.TrimSuffix(c.ExternalURL, "/")); err != nil || c.external.Host == "" ||
		(c.external.Scheme != "https" && c.external.Scheme != "http") {
		return errors.New("auth.externalURL must be an absolute http(s) URL")
	}

	c.SessionSecret = utils.ExpandEnvRef(c.SessionSecret)
	if len(c.SessionSecret) < 32 {
		return errors.New("auth.sessionSecret must be at least 32 characters")
	}

	if c.sessionTTL, err = parseTTL("sessionTTL", c.SessionTTL, DefaultSessionTTL); err != nil {
		return err
	}
	switch {
	case c.GroupsTTL != "" && c.GitHubOrgsTTL != "":
		return errors.New("auth.githubOrgsTTL is the old name of auth.groupsTTL: set only groupsTTL")
	case c.GitHubOrgsTTL != "":
		c.groupsTTL, err = parseTTL("githubOrgsTTL", c.GitHubOrgsTTL, DefaultGroupsTTL)
	default:
		c.groupsTTL, err = parseTTL("groupsTTL", c.GroupsTTL, DefaultGroupsTTL)
	}
	if err != nil {
		return err
	}

	names := map[string]bool{}
	c.domainOwners = map[string][]string{}
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Name == "" || strings.ContainsAny(p.Name, "/?#") {
			return fmt.Errorf("auth.providers[%d].name must be set and URL-safe", i)
		}
		if names[p.Name] {
			return fmt.Errorf("auth.providers: duplicate name %q", p.Name)
		}
		names[p.Name] = true
		if p.DisplayName == "" {
			p.DisplayName = p.Name
		}
		p.ClientSecret = utils.ExpandEnvRef(p.ClientSecret)
		if p.ClientID == "" || p.ClientSecret == "" {
			return fmt.Errorf("auth provider %q needs a clientId and clientSecret", p.Name)
		}
		switch p.Type {
		case ProviderOIDC:
			if p.Issuer == "" {
				return fmt.Errorf("auth provider %q needs an issuer", p.Name)
			}
		case ProviderGitHub:
			// GitHub accepts any verified email, so it cannot vouch for a
			// domain, and it has no hosted-domain claim.
			if len(p.HostedDomains) > 0 || len(p.AuthoritativeDomains) > 0 {
				return fmt.Errorf("auth provider %q: hostedDomains and authoritativeDomains apply only to %q providers", p.Name, ProviderOIDC)
			}
			// Its groups are its teams, read from the GitHub API.
			if p.GroupsClaim != "" {
				return fmt.Errorf("auth provider %q: groupsClaim applies only to %q providers; a GitHub sign-in's groups are its teams", p.Name, ProviderOIDC)
			}
		default:
			return fmt.Errorf("auth provider %q has unknown type %q (want %q or %q)", p.Name, p.Type, ProviderOIDC, ProviderGitHub)
		}
		if p.HostedDomains, err = normalizeDomains(p.Name, "hostedDomains", p.HostedDomains); err != nil {
			return err
		}
		if p.AuthoritativeDomains, err = normalizeDomains(p.Name, "authoritativeDomains", p.AuthoritativeDomains); err != nil {
			return err
		}
		for _, d := range p.AuthoritativeDomains {
			c.domainOwners[d] = append(c.domainOwners[d], p.Name)
		}
	}
	return c.validateAccess()
}

// validateAccess checks the paths and groups of the grants, and keeps every
// grant with its role, and its paths and groups in canonical form, for
// RolesFor, highest role first. It needs the providers validated.
func (c *Config) validateAccess() error {
	c.grants = nil
	c.grantedGroups = map[string]map[string]bool{}
	for _, role := range []struct {
		name   string
		role   Role
		grants Grants
	}{
		{"admins", RoleAdmin, c.Access.Admins},
		{"editors", RoleEditor, c.Access.Editors},
		{"viewers", RoleViewer, c.Access.Viewers},
	} {
		for i, g := range role.grants {
			where := "auth.access." + role.name
			if len(role.grants) > 1 {
				where += fmt.Sprintf("[%d]", i)
			}
			if role.role == RoleAdmin && g.Paths != nil {
				return fmt.Errorf("%s cannot have paths: administrators manage API keys and the attribute catalog, which belong to the whole realm; grant the editor role on those paths instead", where)
			}
			var err error
			if g.Paths, err = grantPaths(g.Paths); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			if g.Groups, err = c.grantGroups(g.Groups); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			for _, group := range g.Groups {
				name, group, _ := strings.Cut(group, ":")
				if c.grantedGroups[name] == nil {
					c.grantedGroups[name] = map[string]bool{}
				}
				c.grantedGroups[name][group] = true
			}
			c.grants = append(c.grants, roleGrant{role: role.role, grant: g})
		}
	}
	return nil
}

// grantPaths returns a grant's paths in canonical form (see scopePath), or
// nil when the grant covers every chamber: it has no paths, or "/" is one.
func grantPaths(paths []string) ([]string, error) {
	if paths == nil {
		return nil, nil
	}
	if len(paths) == 0 {
		// Covering nothing and covering everything are both plausible
		// readings of an empty list; neither is assumed.
		return nil, errors.New(`paths is empty: list the paths the grant covers, or leave "paths" out to cover every chamber`)
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		if p == "" {
			// likely a value that was meant to be filled in
			return nil, errors.New(`paths has an empty path: write "/" to cover every chamber`)
		}
		var err error
		if out[i], err = scopePath(p); err != nil {
			return nil, fmt.Errorf("paths: %w", err)
		}
	}
	if slices.Contains(out, "/") {
		return nil, nil
	}
	return out, nil
}

// grantGroups checks a grant's groups, "<provider name>:<group>", and
// returns them with GitHub teams lowercased. It refuses a group that could
// never match: one naming no provider, or a provider that sends no groups,
// or a GitHub group that is not a team.
func (c *Config) grantGroups(groups []string) ([]string, error) {
	if groups == nil {
		return nil, nil
	}
	out := make([]string, len(groups))
	for i, g := range groups {
		name, group, _ := strings.Cut(g, ":")
		if name == "" || group == "" {
			return nil, fmt.Errorf("groups: %q is not \"<provider name>:<group>\"", g)
		}
		at := slices.IndexFunc(c.Providers, func(p ProviderConfig) bool { return p.Name == name })
		switch {
		case at < 0:
			// the provider's name ends at the first ":"
			return nil, fmt.Errorf("groups: %q names no provider in auth.providers (a provider whose name has a \":\" cannot be named in groups)", g)
		case c.Providers[at].Type == ProviderGitHub:
			org, team, _ := strings.Cut(group, "/")
			if org == "" || team == "" || strings.Contains(team, "/") {
				return nil, fmt.Errorf("groups: %q is not a GitHub team: write %q", g, name+":<org>/<team-slug>")
			}
			// Reading teams needs read:org, which the default scopes have:
			// without it every sign-in through the provider would fail.
			if scopes := c.Providers[at].Scopes; len(scopes) > 0 && !slices.Contains(scopes, "read:org") {
				return nil, fmt.Errorf("groups: %q: provider %q needs the read:org scope to read teams", g, name)
			}
			// GitHub names ignore case; teams are read lowercased (see
			// githubProvider.teams).
			group = strings.ToLower(group)
		case c.Providers[at].GroupsClaim == "":
			return nil, fmt.Errorf("groups: %q: provider %q has no groupsClaim, so its sign-ins have no groups", g, name)
		}
		out[i] = name + ":" + group
	}
	return out, nil
}

// parseTTL parses the positive duration value of the named setting, or
// returns def when value is empty.
func parseTTL(name, value string, def time.Duration) (time.Duration, error) {
	if value == "" {
		return def, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("auth.%s must be a positive duration: %q", name, value)
	}
	return d, nil
}

// normalizeDomains lowercases domains and strips a leading "@".
func normalizeDomains(provider, field string, domains []string) ([]string, error) {
	out := make([]string, 0, len(domains))
	for _, d := range domains {
		d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@"))
		if d == "" || strings.ContainsAny(d, "@/ ") {
			return nil, fmt.Errorf("auth provider %q: %s has an invalid domain %q", provider, field, d)
		}
		out = append(out, d)
	}
	return out, nil
}

// RolesFor returns the roles granted to id, a user who signed in through the
// named provider, by their email, GitHub organizations, and groups (as the
// provider sent them, without its name): their role on every chamber, from
// the matching grants without paths, and the higher roles that matching
// grants with paths give them on the chambers at and beneath those paths, in
// the form Principal.Paths describes. The user may not sign in when they
// have neither: RoleNone and no paths.
//
// The result depends only on the role each chamber gets, so two sets of
// grants that give every chamber the same role return equal results.
//
// RolesFor counts the config's grants alone; a server also counts the
// grants stored in its access log.
func (c *Config) RolesFor(provider string, id Identity) (Role, []PathRole) {
	return c.rolesFor(provider, id, nil)
}

// rolesFor is RolesFor counting stored, the stored grants, highest role
// first, too.
func (c *Config) rolesFor(provider string, id Identity, stored []roleGrant) (Role, []PathRole) {
	vouched := id.Email != "" && c.vouchesFor(provider, id.Email)
	var granted Principal
	var onPaths []PathRole
	for _, grants := range [][]roleGrant{c.grants, stored} {
		for _, g := range grants {
			if g.role <= granted.Role {
				// grants come highest role first: none of the rest adds anything
				break
			}
			if !g.grant.matches(provider, &id, vouched) {
				continue
			}
			if g.grant.Paths == nil {
				granted.Role = g.role
			}
			for _, p := range g.grant.Paths {
				onPaths = append(onPaths, PathRole{Path: p, Role: g.role})
			}
		}
	}
	// Sorted by path, highest role first, each entry comes after the entries
	// for the paths above it: keep those that raise the role on their path.
	slices.SortFunc(onPaths, func(a, b PathRole) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(b.Role, a.Role))
	})
	for _, e := range onPaths {
		if e.Role > granted.RoleAt(e.Path) {
			granted.Paths = append(granted.Paths, e)
		}
	}
	return granted.Role, granted.Paths
}

// vouchesFor reports whether provider may vouch for email in email and
// domain grants: it is authoritative for the email's domain, or no provider
// is.
func (c *Config) vouchesFor(provider, email string) bool {
	owners, claimed := c.domainOwners[strings.ToLower(emailDomain(email))]
	return !claimed || slices.Contains(owners, provider)
}

func emailDomain(email string) string {
	if at := strings.LastIndexByte(email, '@'); at >= 0 {
		return email[at+1:]
	}
	return ""
}

// matches reports whether g grants id, who signed in through provider: by
// email or domain when the provider vouches for their email, by GitHub
// organization, or by one of the provider's groups.
func (g *Grant) matches(provider string, id *Identity, vouched bool) bool {
	if vouched {
		if slices.ContainsFunc(g.Emails, func(e string) bool { return strings.EqualFold(e, id.Email) }) {
			return true
		}
		domain := emailDomain(id.Email)
		if domain != "" && slices.ContainsFunc(g.Domains, func(d string) bool {
			return strings.EqualFold(strings.TrimPrefix(d, "@"), domain)
		}) {
			return true
		}
	}
	if slices.ContainsFunc(g.GitHubOrgs, func(org string) bool {
		return slices.ContainsFunc(id.GitHubOrgs, func(member string) bool { return strings.EqualFold(org, member) })
	}) {
		return true
	}
	// grantGroups checked that each is "<provider name>:<group>"
	return slices.ContainsFunc(g.Groups, func(granted string) bool {
		name, group, _ := strings.Cut(granted, ":")
		return name == provider && slices.Contains(id.Groups, group)
	})
}

// keptGroups returns the groups, of those a user who signed in through the
// named provider has, that some grant of the config or of stored names: all
// a session needs to keep, since a group no grant names gives no role. It
// returns nil when there are none.
func (c *Config) keptGroups(provider string, groups []string, stored []roleGrant) []string {
	var out []string
	for _, g := range groups {
		if !slices.Contains(out, g) && (c.grantedGroups[provider][g] || namesGroup(stored, provider, g)) {
			out = append(out, g)
		}
	}
	return out
}

// namesGroup reports whether one of grants names the group of the named
// provider; any of its groups when group is "".
func namesGroup(grants []roleGrant, provider, group string) bool {
	return slices.ContainsFunc(grants, func(g roleGrant) bool {
		return slices.ContainsFunc(g.grant.Groups, func(granted string) bool {
			name, in, _ := strings.Cut(granted, ":")
			return name == provider && (group == "" || in == group)
		})
	})
}

// parseSigningKeys reads SigningKey and PreviousSigningKeys, expanding
// environment references. Its errors never show a key.
func (c *Config) parseSigningKeys() error {
	if c.SigningKey == "" {
		switch {
		case len(c.PreviousSigningKeys) > 0:
			return errors.New("auth.previousSigningKeys needs auth.signingKey, the key that replaces them")
		case c.AdoptUnsigned:
			return errors.New("auth.adoptUnsigned needs auth.signingKey, which signs what it adopts")
		}
		return nil
	}
	key := utils.ExpandEnvRef(c.SigningKey)
	if key == "" {
		// only a reference expands to "", so this shows no key
		return fmt.Errorf("auth.signingKey: %s is empty", c.SigningKey)
	}
	s, err := parseSigningKey(key)
	if err != nil {
		return fmt.Errorf("auth.signingKey %w", err)
	}
	c.signer = s
	c.verifiers = map[string]*ecdsa.PublicKey{s.id: s.public}
	for i, p := range c.PreviousSigningKeys {
		pub, err := parsePublicKey(utils.ExpandEnvRef(p))
		if err != nil {
			return fmt.Errorf("auth.previousSigningKeys[%d] %w", i, err)
		}
		id := keyID(pub)
		c.verifiers[id] = pub
		c.previousKeyIDs = append(c.previousKeyIDs, id)
	}
	c.SigningKey = ""
	return nil
}

// accessSettings returns the settings of c that decide access, as the
// access log records them: no secret, only fingerprints of its keys.
func (c *Config) accessSettings() *AccessSettings {
	s := &AccessSettings{Access: GrantSettings{Admins: c.Access.Admins, Editors: c.Access.Editors, Viewers: c.Access.Viewers}}
	for _, p := range c.Providers {
		s.Providers = append(s.Providers, ProviderSettings{
			Name: p.Name, Type: p.Type, Issuer: p.Issuer,
			HostedDomains: p.HostedDomains, AuthoritativeDomains: p.AuthoritativeDomains, GroupsClaim: p.GroupsClaim,
		})
	}
	if c.adminKeyHash != "" {
		// not adminKeyHash itself, which checks the key
		s.AdminKey = hashBody([]byte("realm admin key fingerprint:" + c.adminKeyHash))[:16]
	}
	if c.signer != nil {
		s.SigningKey = c.signer.id
		s.PreviousSigningKeys = c.previousKeyIDs
	}
	return s
}
