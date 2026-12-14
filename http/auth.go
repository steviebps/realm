package http

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/utils"
)

// publicPaths need no credentials: liveness, readiness, the UI's static
// assets, sign-in itself, and the API's contract and reference. Every other
// route refuses requests without them. Each covers the paths it prefixes, so
// a route added beneath one is public too: TestOpenAPISecurity holds every
// route to the document's security. A path ending in "/" also covers the
// path without it, so "/ui" reaches the router's redirect to "/ui/".
var publicPaths = []string{"/healthz", "/readyz", "/ui/", "/v1/auth/", openAPIPath, wireSchemaPath, docsPath}

func isPublic(path string) bool {
	return slices.ContainsFunc(publicPaths, func(p string) bool {
		return strings.HasPrefix(path, p) || path == strings.TrimSuffix(p, "/")
	})
}

// withPrincipal identifies the caller of every request and stores it in the
// request context. When authentication is not configured (authn is nil) every
// caller is anonymous, named by the self-reported ActorHeader. Otherwise
// invalid credentials are refused, and so are missing ones outside publicPaths.
func withPrincipal(authn *auth.Authenticator, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		info := requestInfoFrom(ctx)
		if authn == nil {
			anon := *auth.Anonymous
			if actor := strings.TrimSpace(r.Header.Get(ActorHeader)); actor != "" {
				anon.ID = actor
			}
			if info != nil {
				info.actor = anon.Actor()
			}
			h.ServeHTTP(w, r.WithContext(auth.WithPrincipal(ctx, &anon)))
			return
		}
		p, err := authn.Authenticate(r)
		switch {
		case errors.Is(err, auth.ErrInvalidKey):
			unauthorized(w, r, err.Error())
			return
		case errors.Is(err, auth.ErrCrossOrigin):
			respondErr(ctx, w, withStatus(http.StatusForbidden, err))
			return
		case err != nil:
			// any other failure to check credentials is the server's
			respondErr(ctx, w, withStatus(http.StatusInternalServerError, err))
			return
		}
		if p == nil {
			if !isPublic(r.URL.Path) {
				unauthorized(w, r, "sign in or present an API key")
				return
			}
		} else {
			ctx = auth.WithPrincipal(ctx, p)
			if info != nil {
				info.actor = p.Actor()
			}
		}
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requireAdmin refuses callers who are not administrators.
func requireAdmin(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !auth.FromContext(r.Context()).IsAdmin() {
			respondErr(r.Context(), w, forbiddenf("only administrators may do this"))
			return
		}
		h.ServeHTTP(w, r)
	})
}

// unauthorized refuses a request without valid credentials, saying why.
func unauthorized(w http.ResponseWriter, r *http.Request, message string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="realm"`)
	respondErr(r.Context(), w, withStatus(http.StatusUnauthorized, errors.New(message)))
}

// meResponse tells the UI whether sign-in is required, who is signed in,
// what they may do, and how to sign in.
type meResponse struct {
	AuthEnabled bool `json:"authEnabled"`
	// User is the caller; the UI works out what they may do on each chamber
	// from a user's Role and Paths.
	User *auth.Principal `json:"user"`
	// CanEdit reports whether the caller may change every chamber.
	CanEdit   bool                `json:"canEdit"`
	IsAdmin   bool                `json:"isAdmin"`
	Providers []auth.ProviderInfo `json:"providers"`
	// AccessLogProblem is why the access log failed its checks, for
	// administrators only, so the UI can show them a banner.
	AccessLogProblem *auth.LogProblem `json:"accessLogProblem,omitempty"`
}

// handleMe serves GET /v1/auth/me. It never requires credentials.
func handleMe(authn *auth.Authenticator) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			respondErr(r.Context(), w, errMethodNotAllowed)
			return
		}
		p := auth.FromContext(r.Context())
		resp := meResponse{CanEdit: p.CanWrite("/"), IsAdmin: p.IsAdmin(), Providers: []auth.ProviderInfo{}}
		if authn != nil {
			resp.AuthEnabled = true
			resp.User = p
			resp.Providers = authn.Providers()
			if p.IsAdmin() {
				resp.AccessLogProblem = authn.AccessLog().CurrentProblem(r.Context())
			}
		}
		handleOkJSON(r.Context(), w, resp)
	})
}

// createdKey is the response to creating a key; Token is shown only once.
type createdKey struct {
	Key   auth.Key `json:"key"`
	Token string   `json:"token"`
}

// handleKeys manages API keys. Register it behind requireAdmin:
//
//	GET    /v1/keys       → every key (without secrets)
//	POST   /v1/keys       → {"name", "access": "evaluate"|"read"|"write", "path", "catalog", "delegate"} creates a key
//	DELETE /v1/keys/<id>  → revokes a key
func handleKeys(keys *auth.KeyStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		ctx := r.Context()
		fail := func(err error) { respondErr(ctx, w, err) }

		id := routeParam(r, "/v1/keys")
		switch {
		case r.Method == http.MethodGet && id == "":
			list, err := keys.List(ctx)
			if err != nil {
				fail(err)
				return
			}
			handleOkJSON(ctx, w, list)

		case r.Method == http.MethodPost && id == "":
			var req auth.NewKeyRequest
			if err := utils.ReadInterfaceWith(r.Body, &req); err != nil {
				fail(bodyError(err))
				return
			}
			key, token, err := keys.Create(ctx, req, auth.FromContext(ctx).Actor())
			if err != nil {
				fail(err)
				return
			}
			handleJSON(ctx, w, http.StatusCreated, createdKey{Key: key, Token: token})

		case r.Method == http.MethodDelete && id != "":
			if err := keys.Revoke(ctx, id, auth.FromContext(ctx).Actor()); err != nil {
				fail(err)
				return
			}
			handleOk(w, nil)

		default:
			fail(errMethodNotAllowed)
		}
	})
}

// handleGrants serves the stored grants. Register it behind requireAdmin:
//
//	GET    /v1/grants       → the stored grants, then the config's
//	POST   /v1/grants       → stores a grant
//	DELETE /v1/grants/<id>  → removes a stored grant
func handleGrants(grants *auth.GrantStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		ctx := r.Context()
		fail := func(err error) { respondErr(ctx, w, err) }

		id := routeParam(r, "/v1/grants")
		switch {
		case r.Method == http.MethodGet && id == "":
			list, err := grants.List(ctx)
			if err != nil {
				fail(err)
				return
			}
			handleOkJSON(ctx, w, list)

		case r.Method == http.MethodPost && id == "":
			var req auth.NewGrantRequest
			if err := utils.ReadInterfaceWith(r.Body, &req); err != nil {
				fail(bodyError(err))
				return
			}
			g, err := grants.Add(ctx, req, auth.FromContext(ctx).Actor())
			if err != nil {
				fail(err)
				return
			}
			handleJSON(ctx, w, http.StatusCreated, g)

		case r.Method == http.MethodDelete && id != "":
			if err := grants.Remove(ctx, id, auth.FromContext(ctx).Actor()); err != nil {
				fail(err)
				return
			}
			handleOk(w, nil)

		default:
			fail(errMethodNotAllowed)
		}
	})
}

// handleAccess serves the access log. Register it behind requireAdmin:
//
//	GET  /v1/access?before=<seq>&limit=<n>  → a page of the log, newest first
//	POST /v1/access/repair                  → repairs a log that failed its checks
//	POST /v1/access/checkpoint              → confirms the entries a fallback key signed
func handleAccess(log *auth.AccessLog) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		ctx := r.Context()
		fail := func(err error) { respondErr(ctx, w, err) }

		switch sub := routeParam(r, "/v1/access"); {
		case sub == "" && r.Method == http.MethodGet:
			q := r.URL.Query()
			before, err := uintQuery(q, "before")
			if err != nil {
				fail(err)
				return
			}
			limit, err := countQuery(q, "limit")
			if err != nil {
				fail(err)
				return
			}
			page, err := log.Entries(ctx, before, limit)
			if err != nil {
				fail(err)
				return
			}
			handleOkJSON(ctx, w, page)

		case (sub == "repair" || sub == "checkpoint") && r.Method == http.MethodPost:
			write := log.Repair
			if sub == "checkpoint" {
				write = log.Confirm
			}
			entry, err := write(ctx, auth.FromContext(ctx).Actor())
			if err != nil {
				fail(err)
				return
			}
			handleOkJSON(ctx, w, entry)

		case sub == "" || sub == "repair" || sub == "checkpoint":
			fail(errMethodNotAllowed)

		default:
			fail(withStatus(http.StatusNotFound, errors.New(http.StatusText(http.StatusNotFound))))
		}
	})
}

// uintQuery returns the query parameter name as a whole number; 0 when it
// is absent.
func uintQuery(q url.Values, name string) (uint64, error) {
	v := q.Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0, notWhole(name)
	}
	return n, nil
}

// countQuery returns the whole number query parameter name holds, as an
// int, or 0 when it is absent: for a count, which the caller bounds.
func countQuery(q url.Values, name string) (int, error) {
	v := q.Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, notWhole(name)
	}
	return n, nil
}

// notWhole refuses a query parameter that is not a whole number.
func notWhole(name string) error {
	return withStatus(http.StatusBadRequest, fmt.Errorf("query parameter %q must be a whole number", name))
}
