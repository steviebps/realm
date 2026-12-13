package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
	"golang.org/x/oauth2"
)

const (
	// SessionCookie holds a signed-in user's session. Over HTTPS the cookie
	// is named with the "__Host-" prefix (see cookieName).
	SessionCookie = "realm_session"
	// loginCookie holds the state of a sign-in in progress.
	loginCookie = "realm_login"
	// loginTTL bounds how long a user may take at the provider.
	loginTTL = 10 * time.Minute

	// Routes served by the authenticator.
	LoginPath    = "/v1/auth/login/"
	CallbackPath = "/v1/auth/callback/"
	LogoutPath   = "/v1/auth/logout"
)

// ErrCrossOrigin rejects cookie-authenticated writes from other sites.
var ErrCrossOrigin = errors.New("cross-origin request refused")

// Authenticator identifies the caller of each request.
type Authenticator struct {
	cfg    *Config
	keys   *KeyStore
	grants *GrantStore
	log    *AccessLog
	// sealer protects session and login cookies; nil without providers,
	// when nobody can sign in.
	sealer    *sealer
	providers map[string]provider
}

// New returns an Authenticator for cfg whose access log, which keeps its
// API keys, lives in strg, which must be the raw storage beneath any
// inheritance wrapper. It opens the log as a server starting does (see
// openAccessLog).
func New(ctx context.Context, cfg Config, strg storage.Storage) (*Authenticator, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if cfg.signer == nil {
		logging.Ctx(ctx).WarnCtx(ctx).Msg("auth.signingKey is not set: the access log is unsigned, so whoever can write realm's storage can add an API key")
	}
	log, err := openAccessLog(ctx, strg, &cfg)
	if err != nil {
		return nil, err
	}
	a := &Authenticator{cfg: &cfg, keys: &KeyStore{log: log}, grants: &GrantStore{log: log, cfg: &cfg}, log: log, providers: map[string]provider{}}
	if len(cfg.Providers) > 0 {
		var err error
		if a.sealer, err = newSealer(cfg.SessionSecret); err != nil {
			return nil, err
		}
	}
	client := &http.Client{Timeout: 15 * time.Second}
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		// whether a grant of the config, or a stored one as of the view the
		// sign-in has just read, names one of the provider's teams
		readTeams := func() bool {
			return len(cfg.grantedGroups[p.Name]) > 0 || namesGroup(log.storedGrants(log.view.Load()), p.Name, "")
		}
		a.providers[p.Name] = newProvider(p, client, readTeams)
	}
	return a, nil
}

// Keys returns the store of API keys.
func (a *Authenticator) Keys() *KeyStore { return a.keys }

// Grants returns the store of stored grants.
func (a *Authenticator) Grants() *GrantStore { return a.grants }

// AccessLog returns the access log.
func (a *Authenticator) AccessLog() *AccessLog { return a.log }

// ProviderInfo describes a sign-in option for the UI.
type ProviderInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Type        string `json:"type"`
}

// Providers lists the configured sign-in providers in configuration order.
func (a *Authenticator) Providers() []ProviderInfo {
	list := make([]ProviderInfo, 0, len(a.cfg.Providers))
	for _, c := range a.cfg.Providers {
		list = append(list, ProviderInfo{Name: c.Name, DisplayName: c.DisplayName, Type: c.Type})
	}
	return list
}

// session is the content of the session cookie. Roles are not stored; they
// are recomputed from the access configuration on every request, so changes
// to grants apply immediately.
type session struct {
	Email    string `json:"email"`
	Name     string `json:"name,omitempty"`
	Provider string `json:"provider"`
	// HostedDomain is the ID token's "hd" claim, kept so that a provider's
	// hostedDomains also apply to sessions begun before they were set.
	HostedDomain string   `json:"hd,omitempty"`
	GitHubOrgs   []string `json:"githubOrgs,omitempty"`
	// Groups holds the user's groups (as the provider sent them; GitHub
	// teams as "<org>/<team-slug>") that some grant named at sign-in. The
	// others give no role, and would only make the cookie larger.
	Groups []string `json:"groups,omitempty"`
	// GroupsAt is when GitHubOrgs and Groups were read (Unix seconds). It
	// keeps the JSON name of sessions issued before groups, which read
	// only organizations, so those are checked too.
	GroupsAt int64 `json:"orgsAt,omitempty"`
	Expires  int64 `json:"exp"`
}

// loginState is the content of the login cookie between redirect and callback.
type loginState struct {
	Provider string `json:"provider"`
	State    string `json:"state"`
	Verifier string `json:"verifier"`
	Nonce    string `json:"nonce"`
	ReturnTo string `json:"returnTo"`
	Expires  int64  `json:"exp"`
}

// Authenticate returns the caller of r: the admin key or an API key
// presented as a bearer token, or a user's session cookie. It returns nil
// without error when the request carries no credentials, and an error when
// they are invalid.
func (a *Authenticator) Authenticate(r *http.Request) (*Principal, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		// the scheme is case-insensitive (RFC 7235, section 2.1)
		scheme, token, _ := strings.Cut(h, " ")
		if !strings.EqualFold(scheme, "Bearer") {
			return nil, ErrInvalidKey
		}
		token = strings.TrimSpace(token)
		if a.isAdminKey(token) {
			p := adminKeyPrincipal
			return &p, nil
		}
		key, err := a.keys.Verify(r.Context(), token)
		if err != nil {
			return nil, err
		}
		return key.Principal(), nil
	}

	if a.sealer == nil {
		return nil, nil
	}
	cookie, err := r.Cookie(a.cookieName(SessionCookie))
	if err != nil {
		return nil, nil
	}
	var s session
	if err := a.sealer.open(SessionCookie, cookie.Value, &s); err != nil {
		return nil, nil
	}
	if time.Now().Unix() > s.Expires {
		return nil, nil
	}
	// The provider the user signed in through must still be trusted: removing
	// a provider, or restricting it to hosted domains, ends its sessions.
	p, ok := a.providers[s.Provider]
	if !ok || !p.allowsHostedDomain(s.HostedDomain) {
		return nil, nil
	}
	if !safeMethod(r.Method) && !a.sameOrigin(r) {
		return nil, ErrCrossOrigin
	}
	stored := a.log.sessionGrants(r.Context())
	role, paths := a.cfg.rolesFor(s.Provider, Identity{Email: s.Email, GitHubOrgs: s.GitHubOrgs, Groups: s.Groups}, stored)
	// Organizations and groups are a snapshot from sign-in. Once they are
	// older than groupsTTL, a user who owes any of their roles to one must
	// sign in again, so someone removed from an organization or a group
	// loses access promptly. They only add grants, and RolesFor returns
	// equal results for equal roles, so the user owes a role to one exactly
	// when the results without them differ.
	if (len(s.GitHubOrgs) > 0 || len(s.Groups) > 0) && time.Since(time.Unix(s.GroupsAt, 0)) > a.cfg.groupsTTL {
		roleWithout, pathsWithout := a.cfg.rolesFor(s.Provider, Identity{Email: s.Email}, stored)
		if roleWithout != role || !slices.Equal(pathsWithout, paths) {
			return nil, nil
		}
	}
	if role == RoleNone && len(paths) == 0 {
		return nil, nil
	}
	return &Principal{Kind: KindUser, ID: s.Email, Name: s.Name, Provider: s.Provider, Role: role, Paths: paths}, nil
}

// isAdminKey reports whether token is the admin key declared in the config.
func (a *Authenticator) isAdminKey(token string) bool {
	return a.cfg.adminKeyHash != "" && subtle.ConstantTimeCompare([]byte(hashSecret(token)), []byte(a.cfg.adminKeyHash)) == 1
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// sameOrigin guards cookie-authenticated writes against cross-site request
// forgery, on top of the cookie's SameSite=Lax.
func (a *Authenticator) sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		return strings.EqualFold(origin, a.cfg.external.Scheme+"://"+a.cfg.external.Host)
	}
	return true
}

// Handler serves the sign-in routes: LoginPath<provider>, CallbackPath<provider>,
// and LogoutPath.
func (a *Authenticator) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(LoginPath, a.handleLogin)
	// providers redirect back with GET; the callback reads only the query
	mux.HandleFunc("GET "+CallbackPath, a.handleCallback)
	mux.HandleFunc(LogoutPath, a.handleLogout)
	return mux
}

func (a *Authenticator) redirectURL(provider string) string {
	return a.cfg.external.String() + CallbackPath + url.PathEscape(provider)
}

func (a *Authenticator) secureCookies() bool {
	return a.cfg.external != nil && a.cfg.external.Scheme == "https"
}

// cookieName returns the name of the cookie that holds name. Over HTTPS it
// carries the "__Host-" prefix, which browsers accept only from this host,
// for every path, and over HTTPS: a site on a sibling subdomain cannot plant
// a session or a sign-in in progress that the browser would send here.
func (a *Authenticator) cookieName(name string) string {
	if a.secureCookies() {
		return "__Host-" + name
	}
	return name
}

func (a *Authenticator) setCookie(w http.ResponseWriter, name, value, path string, maxAge int) {
	if a.secureCookies() {
		// required by the "__Host-" prefix
		path = "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     a.cookieName(name),
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   a.secureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
}

// handleLogin starts a sign-in: GET /v1/auth/login/<provider>?returnTo=/ui/…
func (a *Authenticator) handleLogin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, LoginPath)
	p, ok := a.providers[name]
	if !ok {
		http.Error(w, "unknown sign-in provider", http.StatusNotFound)
		return
	}

	state, err1 := randomHex(16)
	nonce, err2 := randomHex(16)
	if err := errors.Join(err1, err2); err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	login := loginState{
		Provider: name,
		State:    state,
		Verifier: oauth2.GenerateVerifier(),
		Nonce:    nonce,
		ReturnTo: safeReturnTo(r.URL.Query().Get("returnTo")),
		Expires:  time.Now().Add(loginTTL).Unix(),
	}
	target, err := p.authURL(ctx, a.redirectURL(name), login.State, login.Verifier, login.Nonce)
	if err != nil {
		logging.Ctx(ctx).ErrorCtx(ctx).Str("provider", name).Msg(err.Error())
		a.signInFailed(w, http.StatusBadGateway, "The sign-in provider is unavailable. Try again shortly.")
		return
	}
	sealed, err := a.sealer.seal(loginCookie, login)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	a.setCookie(w, loginCookie, sealed, CallbackPath, int(loginTTL.Seconds()))
	http.Redirect(w, r, target, http.StatusFound)
}

// handleCallback finishes a sign-in: GET /v1/auth/callback/<provider>?code=…&state=…
func (a *Authenticator) handleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.Ctx(ctx)
	name := strings.TrimPrefix(r.URL.Path, CallbackPath)
	p, ok := a.providers[name]
	if !ok {
		http.Error(w, "unknown sign-in provider", http.StatusNotFound)
		return
	}
	a.setCookie(w, loginCookie, "", CallbackPath, -1)

	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		a.signInFailed(w, http.StatusUnauthorized, "Sign-in was cancelled or refused: "+e)
		return
	}
	var login loginState
	cookie, err := r.Cookie(a.cookieName(loginCookie))
	if err == nil {
		err = a.sealer.open(loginCookie, cookie.Value, &login)
	}
	if err != nil || login.Provider != name || login.State == "" || login.State != q.Get("state") || time.Now().Unix() > login.Expires {
		a.signInFailed(w, http.StatusBadRequest, "This sign-in link is invalid or has expired.")
		return
	}

	stored := a.log.signInGrants(ctx)
	id, err := p.identify(ctx, a.redirectURL(name), q.Get("code"), login.Verifier, login.Nonce)
	if err != nil {
		logger.ErrorCtx(ctx).Str("provider", name).Msg(err.Error())
		a.signInFailed(w, http.StatusUnauthorized, "Sign-in failed: "+err.Error())
		return
	}
	if role, paths := a.cfg.rolesFor(name, *id, stored); role == RoleNone && len(paths) == 0 {
		logger.InfoCtx(ctx).Str("provider", name).Str("email", id.Email).Msg("sign-in refused: no role granted")
		a.signInFailed(w, http.StatusForbidden, fmt.Sprintf("%s has not been given access to this realm. Ask an administrator to grant you a role.", id.Email))
		return
	}

	now := time.Now()
	s := session{
		Email: id.Email, Name: id.Name, Provider: name, HostedDomain: id.HostedDomain,
		GitHubOrgs: id.GitHubOrgs, Groups: a.cfg.keptGroups(name, id.Groups, stored), GroupsAt: now.Unix(),
		Expires: now.Add(a.cfg.sessionTTL).Unix(),
	}
	sealed, err := a.sealer.seal(SessionCookie, s)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	a.setCookie(w, SessionCookie, sealed, "/", int(a.cfg.sessionTTL.Seconds()))
	logger.InfoCtx(ctx).Str("provider", name).Str("email", id.Email).Msg("signed in")
	http.Redirect(w, r, login.ReturnTo, http.StatusFound)
}

// handleLogout ends the session: POST /v1/auth/logout
func (a *Authenticator) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	a.setCookie(w, SessionCookie, "", "/", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (a *Authenticator) signInFailed(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><title>Sign-in failed</title></head>
<body style="font-family:system-ui,sans-serif;max-width:32rem;margin:4rem auto;padding:0 1rem">
<h1>Couldn't sign you in</h1><p>%s</p><p><a href="/ui/">Back to realm</a></p></body></html>`, html.EscapeString(message))
}

// safeReturnTo keeps post-sign-in redirects on this server, in the UI.
// Browsers drop tabs and line breaks from a URL before parsing it, and read
// "\" as "/", so "/<tab>/evil.example" or "/\evil.example" would lead to
// another site: they are refused (see unsafeInRedirect) before the target is
// parsed.
func safeReturnTo(target string) string {
	const ui = "/ui/"
	if strings.ContainsFunc(target, unsafeInRedirect) {
		return ui
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || strings.HasPrefix(target, "//") ||
		!strings.HasPrefix(u.Path, ui) {
		return ui
	}
	return target
}

// unsafeInRedirect reports whether r (a backslash or an ASCII control
// character) can make a browser read a local path as another site's.
func unsafeInRedirect(r rune) bool {
	return r == '\\' || r < ' ' || r == 0x7f
}
