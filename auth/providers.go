package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/steviebps/realm/helper/logging"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
	"golang.org/x/sync/semaphore"
)

// Identity is who a provider says signed in.
type Identity struct {
	// Email is verified by the provider.
	Email string
	Name  string
	// GitHubOrgs lists the user's GitHub organizations (GitHub sign-ins only).
	GitHubOrgs []string
	// Groups lists the user's groups as the provider sent them: an OIDC
	// provider's groupsClaim, or a GitHub user's teams, "<org>/<team-slug>"
	// lowercased (read only when a grant names a team). It is empty when
	// the provider could not send every group.
	Groups []string
	// HostedDomain is the ID token's "hd" claim (OIDC sign-ins only).
	HostedDomain string
}

// provider runs the authorization-code flow (with PKCE) for one sign-in
// provider.
type provider interface {
	// authURL returns where to send the browser to sign in.
	authURL(ctx context.Context, redirectURL, state, verifier, nonce string) (string, error)
	// identify exchanges the callback's code for the user's identity.
	// identify finishes a sign-in. readGroups says whether some grant
	// names one of the provider's groups, without which a provider that
	// must ask for them (GitHub, for teams) does not.
	identify(ctx context.Context, redirectURL, code, verifier, nonce string, readGroups bool) (*Identity, error)
	// allowsHostedDomain reports whether a user whose sign-in carried the
	// hosted domain hd ("" when none) may still be signed in.
	allowsHostedDomain(hd string) bool
}

// allowsHostedDomain applies the provider's hostedDomains, if any.
func (p *oidcProvider) allowsHostedDomain(hd string) bool {
	return len(p.cfg.HostedDomains) == 0 ||
		slices.ContainsFunc(p.cfg.HostedDomains, func(d string) bool { return strings.EqualFold(d, hd) })
}

// allowsHostedDomain allows everyone: GitHub has no hosted domains.
func (p *githubProvider) allowsHostedDomain(string) bool { return true }

// newProvider returns the provider c configures.
func newProvider(c *ProviderConfig, client *http.Client) provider {
	if c.Type == ProviderGitHub {
		return &githubProvider{cfg: c, client: client, endpoint: github.Endpoint, apiURL: "https://api.github.com"}
	}
	return &oidcProvider{cfg: c, client: client, mu: semaphore.NewWeighted(1)}
}

// oidcProvider signs users in with any OpenID Connect issuer. Discovery runs
// on first use, so an unreachable issuer does not stop the server starting.
type oidcProvider struct {
	cfg    *ProviderConfig
	client *http.Client

	// mu lets one request at a time discover provider.
	mu       *semaphore.Weighted
	provider *oidc.Provider
}

func (p *oidcProvider) discover(ctx context.Context) (*oidc.Provider, error) {
	if err := p.mu.Acquire(ctx, 1); err != nil {
		return nil, fmt.Errorf("could not wait for the discovery of OIDC issuer %q: %w", p.cfg.Issuer, err)
	}
	defer p.mu.Release(1)
	if p.provider == nil {
		discovered, err := oidc.NewProvider(oidc.ClientContext(ctx, p.client), p.cfg.Issuer)
		if err != nil {
			return nil, fmt.Errorf("could not discover OIDC issuer %q: %w", p.cfg.Issuer, err)
		}
		p.provider = discovered
	}
	return p.provider, nil
}

func (p *oidcProvider) oauth(ctx context.Context, redirectURL string) (*oauth2.Config, *oidc.Provider, error) {
	discovered, err := p.discover(ctx)
	if err != nil {
		return nil, nil, err
	}
	scopes := p.cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	}
	return &oauth2.Config{
		ClientID:     p.cfg.ClientID,
		ClientSecret: p.cfg.ClientSecret,
		Endpoint:     discovered.Endpoint(),
		RedirectURL:  redirectURL,
		Scopes:       scopes,
	}, discovered, nil
}

func (p *oidcProvider) authURL(ctx context.Context, redirectURL, state, verifier, nonce string) (string, error) {
	conf, _, err := p.oauth(ctx, redirectURL)
	if err != nil {
		return "", err
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce)}
	if len(p.cfg.HostedDomains) == 1 {
		// Google's account chooser offers only accounts in this domain. It is
		// a hint; identify enforces the claim.
		opts = append(opts, oauth2.SetAuthURLParam("hd", p.cfg.HostedDomains[0]))
	}
	return conf.AuthCodeURL(state, opts...), nil
}

func (p *oidcProvider) identify(ctx context.Context, redirectURL, code, verifier, nonce string, _ bool) (*Identity, error) {
	conf, discovered, err := p.oauth(ctx, redirectURL)
	if err != nil {
		return nil, err
	}
	ctx = oidc.ClientContext(ctx, p.client)
	token, err := conf.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("could not exchange the authorization code: %w", err)
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, errors.New("the provider returned no ID token")
	}
	idToken, err := discovered.Verifier(&oidc.Config{ClientID: p.cfg.ClientID}).Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("invalid ID token: %w", err)
	}
	if idToken.Nonce != nonce {
		return nil, errors.New("invalid ID token: nonce mismatch")
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
		Name          string `json:"name"`
		HostedDomain  string `json:"hd"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return nil, fmt.Errorf("invalid ID token claims: %w", err)
	}
	// Access is granted by email and domain, so an unverified address could
	// impersonate someone else.
	if claims.Email == "" || claims.EmailVerified == nil || !*claims.EmailVerified {
		return nil, errors.New("the provider did not return a verified email address")
	}
	if !p.allowsHostedDomain(claims.HostedDomain) {
		return nil, fmt.Errorf("%s is not an account of an allowed organization domain", claims.Email)
	}
	id := &Identity{Email: claims.Email, Name: claims.Name, HostedDomain: claims.HostedDomain}
	if p.cfg.GroupsClaim != "" {
		var all map[string]json.RawMessage
		if err := idToken.Claims(&all); err != nil {
			return nil, fmt.Errorf("invalid ID token claims: %w", err)
		}
		var why string
		if id.Groups, why = groupsIn(all, p.cfg.GroupsClaim); why != "" {
			logging.Ctx(ctx).WarnCtx(ctx).Str("provider", p.cfg.Name).Str("email", id.Email).Str("claim", p.cfg.GroupsClaim).
				Msg("signing in without groups: " + why)
		}
	}
	return id, nil
}

// groupsIn returns the groups the ID token's claims list under name: a list
// of strings, or a string naming one group. When the token does not carry
// every group, or the claim is neither, it returns none, and why. A token
// without the claim has no groups.
func groupsIn(claims map[string]json.RawMessage, name string) ([]string, string) {
	// OpenID Connect's distributed claims say where to fetch a claim rather
	// than carry it. Entra ID sends groups so past 200 of them; any groups
	// beside them are not all of the user's.
	var elsewhere map[string]json.RawMessage
	if raw, ok := claims["_claim_names"]; ok && json.Unmarshal(raw, &elsewhere) == nil {
		if _, ok := elsewhere[name]; ok {
			return nil, "the ID token refers to the groups claim elsewhere (_claim_names) rather than carrying it, as Entra ID does past 200 groups"
		}
	}
	// Entra ID's other sign of too many groups, in place of the claim.
	if string(claims["hasgroups"]) == "true" {
		return nil, "the ID token says the user has groups (hasgroups) rather than listing them, as Entra ID does when there are too many"
	}
	raw, ok := claims[name]
	if !ok || string(raw) == "null" {
		return nil, ""
	}
	var groups []string
	if json.Unmarshal(raw, &groups) == nil {
		return groups, ""
	}
	var group string
	if json.Unmarshal(raw, &group) == nil {
		if group == "" {
			return nil, ""
		}
		return []string{group}, ""
	}
	return nil, "the groups claim is neither a list of strings nor a string"
}

// githubProvider signs users in with GitHub OAuth, which is not OpenID
// Connect: identity comes from the GitHub API.
type githubProvider struct {
	cfg      *ProviderConfig
	client   *http.Client
	endpoint oauth2.Endpoint
	apiURL   string
}

// maxTeamPages bounds the pages of teams read at sign-in, of 100 teams each.
const maxTeamPages = 10

func (p *githubProvider) oauth(redirectURL string) *oauth2.Config {
	scopes := p.cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{"read:user", "user:email", "read:org"}
	}
	return &oauth2.Config{
		ClientID:     p.cfg.ClientID,
		ClientSecret: p.cfg.ClientSecret,
		Endpoint:     p.endpoint,
		RedirectURL:  redirectURL,
		Scopes:       scopes,
	}
}

func (p *githubProvider) authURL(_ context.Context, redirectURL, state, verifier, _ string) (string, error) {
	return p.oauth(redirectURL).AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), nil
}

// identify reads the user's teams, their groups, only with readGroups,
// which saves an API call per page of teams.
func (p *githubProvider) identify(ctx context.Context, redirectURL, code, verifier, _ string, readGroups bool) (*Identity, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, p.client)
	conf := p.oauth(redirectURL)
	token, err := conf.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("could not exchange the authorization code: %w", err)
	}
	api := conf.Client(ctx, token)

	var user struct {
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := p.get(ctx, api, "/user", &user); err != nil {
		return nil, err
	}

	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := p.get(ctx, api, "/user/emails", &emails); err != nil {
		return nil, err
	}
	id := &Identity{Name: user.Name}
	if id.Name == "" {
		id.Name = user.Login
	}
	for _, e := range emails {
		if e.Primary && e.Verified {
			id.Email = e.Email
		}
	}
	if id.Email == "" {
		return nil, errors.New("your GitHub account has no verified primary email address")
	}

	var orgs []struct {
		Login string `json:"login"`
	}
	if err := p.get(ctx, api, "/user/orgs?per_page=100", &orgs); err != nil {
		return nil, err
	}
	for _, o := range orgs {
		id.GitHubOrgs = append(id.GitHubOrgs, o.Login)
	}

	if readGroups {
		if id.Groups, err = p.teams(ctx, api, id.Email); err != nil {
			return nil, err
		}
	}
	return id, nil
}

// teams returns the user's teams as "<org>/<team-slug>", lowercased since
// GitHub names ignore case, reading every page. Past maxTeamPages it returns
// none rather than some, and logs why.
func (p *githubProvider) teams(ctx context.Context, api *http.Client, email string) ([]string, error) {
	var teams []string
	next := p.apiURL + "/user/teams?per_page=100"
	for range maxTeamPages {
		var page []struct {
			Slug         string `json:"slug"`
			Organization struct {
				Login string `json:"login"`
			} `json:"organization"`
		}
		var err error
		if next, err = p.getURL(ctx, api, next, &page); err != nil {
			return nil, err
		}
		for _, t := range page {
			teams = append(teams, strings.ToLower(t.Organization.Login+"/"+t.Slug))
		}
		if next == "" {
			return teams, nil
		}
	}
	logging.Ctx(ctx).WarnCtx(ctx).Str("provider", p.cfg.Name).Str("email", email).
		Msgf("signing in without groups: the user is in more than %d GitHub teams, more than realm reads", maxTeamPages*100)
	return nil, nil
}

func (p *githubProvider) get(ctx context.Context, client *http.Client, path string, v any) error {
	_, err := p.getURL(ctx, client, p.apiURL+path, v)
	return err
}

// getURL reads the GitHub API resource at target into v, and returns the
// URL of its next page, if any, from the Link header. The token goes only to
// the API: a next page elsewhere is an error.
func (p *githubProvider) getURL(ctx context.Context, client *http.Client, target string, v any) (string, error) {
	path := strings.TrimPrefix(target, p.apiURL)
	if path == target || !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("GitHub API: refusing to request %q, outside %s", target, p.apiURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("GitHub API %s: %w", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return "", fmt.Errorf("GitHub API %s: %s: %s", path, res.Status, strings.TrimSpace(string(body)))
	}
	if err := json.NewDecoder(res.Body).Decode(v); err != nil {
		return "", fmt.Errorf("GitHub API %s: %w", path, err)
	}
	return nextLink(res.Header.Get("Link")), nil
}

// nextLink returns the URL of the link with rel="next" in a Link header,
// such as `<https://api.github.com/user/teams?page=2>; rel="next"`, or ""
// when there is none.
func nextLink(header string) string {
	for link := range strings.SplitSeq(header, ",") {
		target, params, ok := strings.Cut(link, ";")
		target = strings.TrimSpace(target)
		if !ok || !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") {
			continue
		}
		for param := range strings.SplitSeq(params, ";") {
			if key, value, _ := strings.Cut(strings.TrimSpace(param), "="); key == "rel" && slices.Contains(strings.Fields(strings.Trim(value, `"`)), "next") {
				return target[1 : len(target)-1]
			}
		}
	}
	return ""
}
