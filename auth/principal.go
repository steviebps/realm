// Package auth authenticates callers of the realm server and decides what
// each may do. Applications and automation present API keys; people using
// the UI sign in through an OIDC provider or GitHub and receive a role.
package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/utils"
)

// Role is the level of access granted to a signed-in user. Higher roles
// include everything the lower roles may do.
type Role int

const (
	// RoleNone grants nothing; the user may not use this realm.
	RoleNone Role = iota
	// RoleViewer may read chambers, history, and the catalog.
	RoleViewer
	// RoleEditor may also change chambers.
	RoleEditor
	// RoleAdmin may also manage API keys and the attribute catalog.
	RoleAdmin
)

var roleNames = [...]string{"none", "viewer", "editor", "admin"}

func (r Role) String() string {
	if r < 0 || int(r) >= len(roleNames) {
		return fmt.Sprintf("Role(%d)", int(r))
	}
	return roleNames[r]
}

// MarshalText implements [encoding.TextMarshaler]: a role is written, in
// JSON too, as its name ([Role.String]).
func (r Role) MarshalText() ([]byte, error) {
	return []byte(r.String()), nil
}

// UnmarshalText implements [encoding.TextUnmarshaler]. It refuses text that
// is not exactly a role's name.
func (r *Role) UnmarshalText(b []byte) error {
	for i, name := range roleNames {
		if string(b) == name {
			*r = Role(i)
			return nil
		}
	}
	return fmt.Errorf("unknown role %q", b)
}

// Access is what an API key may do within its path.
type Access string

const (
	// AccessEvaluate allows only evaluating flags for a context. Evaluate keys
	// are meant for browsers: they reveal values, never the rules behind them.
	AccessEvaluate Access = "evaluate"
	// AccessRead allows reading and watching chambers and their history.
	AccessRead Access = "read"
	// AccessWrite also allows creating, changing, and deleting chambers.
	AccessWrite Access = "write"
)

// accessRank orders access levels: each includes everything below it.
var accessRank = map[Access]int{AccessEvaluate: 1, AccessRead: 2, AccessWrite: 3}

func (a Access) valid() bool {
	return accessRank[a] > 0
}

// atLeast reports whether a is valid and includes min.
func (a Access) atLeast(min Access) bool {
	return a.valid() && accessRank[a] >= accessRank[min]
}

// labelsCatalog reports whether keys with access a may have the catalog
// capability (see Key.Catalog): read and write keys, which are secret, but
// not evaluate keys, which are public.
func (a Access) labelsCatalog() bool {
	return a.atLeast(AccessRead)
}

// delegates reports whether keys with access a may be delegate keys (see
// Key.Delegate): write keys, as only writes record who they were made for.
func (a Access) delegates() bool {
	return a == AccessWrite
}

// fixesAttributes reports whether keys with access a may fix evaluation
// context attributes (see Key.Attributes): evaluate keys only, as read and
// write keys can read chambers directly and evaluate any context themselves.
func (a Access) fixesAttributes() bool {
	return a == AccessEvaluate
}

// Kind identifies how a principal authenticated.
type Kind string

const (
	// KindUser is a user who signed in through a provider.
	KindUser Kind = "user"
	// KindKey is an API key.
	KindKey Kind = "key"
	// KindAdminKey is an admin key whose hash the server config lists
	// (Config.AdminKeyHashes). It acts with RoleAdmin.
	KindAdminKey Kind = "adminKey"
	// KindAnonymous is used for every request when authentication is not
	// configured. It may do anything.
	KindAnonymous Kind = "anonymous"
)

// PathRole is a role a signed-in user holds on the chambers at and beneath
// Path.
type PathRole struct {
	Path string `json:"path"`
	Role Role   `json:"role"`
}

// Principal is the authenticated caller of a request.
type Principal struct {
	Kind Kind `json:"kind"`
	// ID is the user's email address, the API key's ID, the admin key's
	// fingerprint, or the anonymous caller's name.
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Provider is the sign-in provider of a user.
	Provider string `json:"provider,omitempty"`
	// Role applies to users, on every chamber (and is RoleAdmin for the
	// admin key and for anonymous callers).
	Role Role `json:"role"`
	// Paths applies to users: the roles that grants with paths give them on
	// the chambers at and beneath those paths. Each entry's role is higher
	// than Role and than the roles of the entries for paths above its own;
	// entries are sorted by path, which is canonical (see scopePath). See
	// RoleAt.
	Paths []PathRole `json:"paths,omitempty"`
	// Access and Path apply to API keys: the key may act only on chambers
	// at or beneath Path.
	Access Access `json:"access,omitempty"`
	Path   string `json:"path,omitempty"`
	// Catalog applies to API keys: the key may also label values in the
	// attribute catalog, whatever its Path (see CanLabelCatalog).
	Catalog bool `json:"catalog,omitempty"`
	// Delegate applies to API keys: a delegate key may name the user it
	// acts for in the changes it makes (see OnBehalfOf).
	Delegate bool `json:"delegate,omitempty"`
	// Attributes applies to evaluate keys: fixed evaluation context attributes
	// merged over any attribute of the same name in an evaluation request.
	Attributes map[string]string `json:"attributes,omitempty"`
}

// Anonymous is the principal of every request when authentication is off.
var Anonymous = &Principal{Kind: KindAnonymous, ID: "anonymous", Role: RoleAdmin}

// adminKeyPrincipal returns the principal of requests presenting the admin
// key whose fingerprint is id.
func adminKeyPrincipal(id string) *Principal {
	return &Principal{Kind: KindAdminKey, ID: id, Name: "admin key", Role: RoleAdmin}
}

// CanEvaluate reports whether p may evaluate the flags of the chamber at path
// for a context.
func (p *Principal) CanEvaluate(path string) bool {
	return p.allows(AccessEvaluate, RoleViewer, path)
}

// CanRead reports whether p may read the chamber at path (and its history).
func (p *Principal) CanRead(path string) bool {
	return p.allows(AccessRead, RoleViewer, path)
}

// CanWrite reports whether p may create, change, or delete the chamber at path.
func (p *Principal) CanWrite(path string) bool {
	return p.allows(AccessWrite, RoleEditor, path)
}

// CanReadCatalog reports whether p may read the attribute catalog, which maps
// attribute values to labels. The catalog belongs to the whole realm rather
// than to a chamber, and its labels can name every tenant or location, so p
// needs read access to the root path: keys scoped beneath it, evaluate keys
// (which are public), and users who may read only the chambers beneath some
// paths may not read it.
func (p *Principal) CanReadCatalog() bool {
	return p.allows(AccessRead, RoleViewer, "/")
}

// CanLabelCatalog reports whether p may add, change, and remove the labels of
// values in the attribute catalog, one value at a time: administrators may,
// and so may read and write keys created with the catalog capability (see
// Key.Catalog), so that automation can label the tenants or locations it
// creates without the admin key. Labeling does not let p read the catalog
// (see CanReadCatalog), nor replace or remove a whole attribute, whose
// labels p might not see: those are IsAdmin's. Evaluate keys are public, so
// they never may.
func (p *Principal) CanLabelCatalog() bool {
	if p != nil && p.Kind == KindKey {
		return p.Catalog && p.Access.labelsCatalog()
	}
	return p.IsAdmin()
}

// allows reports whether p has at least access (for keys) or role (for
// users) on the chamber at path.
func (p *Principal) allows(access Access, role Role, path string) bool {
	if p == nil {
		return false
	}
	if p.Kind == KindKey {
		return p.Access.atLeast(access) && covers(p.Path, path)
	}
	return p.RoleAt(path) >= role
}

// RoleAt returns p's role on the chamber at path: the highest of Role and
// the roles of the Paths entries that cover path. A path's role is never
// lower than its parent's, so a user who may read or change a chamber may
// read or change every chamber beneath it. API keys have no role; their
// access depends on Access and Path.
func (p *Principal) RoleAt(path string) Role {
	if p == nil {
		return RoleNone
	}
	role := p.Role
	for _, e := range p.Paths {
		if e.Role > role && covers(e.Path, path) {
			role = e.Role
		}
	}
	return role
}

// IsAdmin reports whether p may manage API keys and the catalog (keys may at
// most label its values: see CanLabelCatalog). Stored API keys are never
// administrators; the admin key declared in the config is. A user is one
// only with the admin role on every chamber: keys and the catalog belong to
// the whole realm, so a role on some paths never makes a user an
// administrator.
func (p *Principal) IsAdmin() bool {
	return p != nil && p.Kind != KindKey && p.Role >= RoleAdmin
}

// IsEvaluateKey reports whether p presented an evaluate key: the key
// browsers use, published in web pages, which can evaluate and do nothing
// else, so it never writes.
func (p *Principal) IsEvaluateKey() bool {
	return p != nil && p.Kind == KindKey && p.Access == AccessEvaluate
}

// FixedAttributes returns the evaluation context attributes fixed by p, or nil
// when p is not an evaluate key with fixed attributes.
func (p *Principal) FixedAttributes() map[string]string {
	if p != nil && p.Kind == KindKey && p.Access.fixesAttributes() && len(p.Attributes) > 0 {
		return p.Attributes
	}
	return nil
}

// IsSecretKey reports whether p presented a key that must never reach a
// browser: a read or write key, or the admin key.
func (p *Principal) IsSecretKey() bool {
	return p != nil && (p.Kind == KindAdminKey || (p.Kind == KindKey && p.Access != AccessEvaluate))
}

// Actor is how p is recorded in change history.
func (p *Principal) Actor() string {
	switch p.Kind {
	case KindKey:
		// Names are not unique, and a key may be named "admin": the ID tells
		// keys apart, and from the admin key.
		return "key:" + p.Name + " (" + p.ID + ")"
	case KindAdminKey:
		return "key:admin (" + p.ID + ")"
	}
	return p.ID
}

// CanNameUser reports whether p may name, in the changes it makes, the user
// it makes them for (see ParseNamedUser). realm records the name as p's
// claim and verifies nothing, so only a delegate key, which its holder's
// own sign-in stands behind, may name one, or any caller when
// authentication is off (as with the self-reported actor). The name grants
// p nothing: what p may write is decided as before.
func (p *Principal) CanNameUser() bool {
	switch {
	case p == nil:
		return false
	case p.Kind == KindKey:
		return p.Delegate && p.Access.delegates()
	}
	return p.Kind == KindAnonymous
}

const maxNamedUser = 256

// ErrInvalidNamedUser is matched (errors.Is) by the error ParseNamedUser
// refuses a user with, which says why.
var ErrInvalidNamedUser = errors.New("invalid named user")

// ParseNamedUser checks user, the user a caller says it makes a change for
// (see CanNameUser), and returns it as history records it: trimmed of
// surrounding whitespace. A user that is blank, longer than 256 characters,
// not UTF-8, or holds a character that could forge a log line or change how
// the text around it is shown (see unprintable) is refused with an error
// matching ErrInvalidNamedUser.
func ParseNamedUser(user string) (string, error) {
	user = strings.TrimSpace(user)
	var reason string
	switch {
	case !utf8.ValidString(user):
		reason = "must be UTF-8"
	case user == "":
		reason = "must not be blank"
	case utf8.RuneCountInString(user) > maxNamedUser:
		reason = fmt.Sprintf("must be at most %d characters", maxNamedUser)
	case strings.ContainsFunc(user, unprintable):
		reason = "must not hold control characters"
	default:
		return user, nil
	}
	return "", fmt.Errorf("%w: %s", ErrInvalidNamedUser, reason)
}

// unprintable reports whether r could forge a log line or change how the
// text around it is shown: C0 and C1 controls, the line and paragraph
// separators (U+2028, U+2029), and the bidirectional embeddings and
// overrides (U+202A–U+202E) and isolates (U+2066–U+2069), which reorder the
// text around them. The bidirectional marks (U+200E, U+200F, U+061C), which
// right-to-left names may hold, are allowed.
func unprintable(r rune) bool {
	return unicode.IsControl(r) || (0x2028 <= r && r <= 0x202e) || (0x2066 <= r && r <= 0x2069)
}

// NormalizePath returns path with a leading and trailing slash, the form
// chamber paths and key scopes are compared in.
func NormalizePath(path string) string {
	path = "/" + strings.Trim(path, "/") + "/"
	if path == "//" {
		return "/"
	}
	return path
}

// covers reports whether the scope prefix includes path.
func covers(prefix, path string) bool {
	return strings.HasPrefix(NormalizePath(path), NormalizePath(prefix))
}

// scopePath checks the path an API key or a grant is limited to, and returns
// it in canonical form (see utils.CanonicalPath), as request paths are read.
func scopePath(path string) (string, error) {
	if err := storage.ValidatePath(path); err != nil {
		return "", fmt.Errorf("%q: %w", path, err)
	}
	path = utils.CanonicalPath(path)
	if storage.IsReservedPath(path) {
		return "", fmt.Errorf("%q is under %s, which is reserved for realm's own data", path, storage.ReservedPrefix)
	}
	return path, nil
}

type principalKey struct{}

// WithPrincipal returns a context carrying p.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// FromContext returns the principal carried by ctx, or nil.
func FromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}
