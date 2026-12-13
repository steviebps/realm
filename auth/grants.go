package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/pkg/storage"
)

// Where a ListedGrant comes from.
const (
	// GrantStored is a grant stored in the access log, which
	// administrators add and remove.
	GrantStored = "stored"
	// GrantFromConfig is a grant of the config, which only the config
	// changes.
	GrantFromConfig = "config"
)

var (
	// ErrInvalidGrant wraps why a grant may not be stored.
	ErrInvalidGrant = errors.New("invalid grant")
	// ErrGrantsNeedSigningKey refuses to change stored grants on a server
	// without a signing key, which ignores them: anyone who can write the
	// storage could have written an unsigned log.
	ErrGrantsNeedSigningKey = errors.New("stored grants need a signing key (auth.signingKey)")
)

// storedRoles are the roles a stored grant may give, by name. The admin
// role comes only from the config, so that an administrator's session, or
// the signing key, can never give control of keys and grants.
var storedRoles = map[string]Role{"editor": RoleEditor, "viewer": RoleViewer}

// NewGrantRequest is a grant to store: a role, "editor" or "viewer", and
// whom and where it gives it, as a grant of the config says.
type NewGrantRequest struct {
	Role string `json:"role"`
	Grant
}

// StoredGrant is a grant stored in the access log. Its paths are
// canonical, and nil when it covers every chamber; its GitHub teams are
// lowercased.
type StoredGrant struct {
	ID string `json:"id"`
	// Role is "editor" or "viewer". A stored grant of another role, which
	// realm never writes, gives nothing.
	Role string `json:"role"`
	Grant
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy"`
}

// ListedGrant is a grant as GrantStore.List shows it: a stored grant, or
// one of the config's (Source), which has no ID or creation.
type ListedGrant struct {
	Source string `json:"source"`
	ID     string `json:"id,omitempty"`
	Role   string `json:"role"`
	Grant
	CreatedAt time.Time `json:"createdAt,omitzero"`
	CreatedBy string    `json:"createdBy,omitempty"`
}

// GrantStore keeps the grants administrators store in the access log,
// which add to the config's.
type GrantStore struct {
	log *AccessLog
	cfg *Config
}

// Add stores the grant req asks for, made by createdBy, and returns it. An
// invalid request returns an error wrapping ErrInvalidGrant.
func (s *GrantStore) Add(ctx context.Context, req NewGrantRequest, createdBy string) (StoredGrant, error) {
	if s.log.signer == nil {
		return StoredGrant{}, ErrGrantsNeedSigningKey
	}
	g, err := s.check(req)
	if err != nil {
		return StoredGrant{}, fmt.Errorf("%w: %w", ErrInvalidGrant, err)
	}
	id, err := randomHex(8)
	if err != nil {
		return StoredGrant{}, err
	}
	stored := StoredGrant{ID: id, Role: req.Role, Grant: g, CreatedAt: time.Now().UTC(), CreatedBy: createdBy}
	_, err = s.log.change(ctx, createdBy, func(*AccessState) ([]*Entry, error) {
		return []*Entry{{Kind: EntryGrantAdded, Grant: &stored}}, nil
	})
	if err != nil {
		return StoredGrant{}, err
	}
	return stored, nil
}

// check returns the grant req asks for, as the config's grants are kept:
// its paths canonical and its GitHub teams lowercased, and, unlike them,
// its values trimmed. It refuses what the config refuses, a role other
// than editor or viewer, an empty value, and a grant that names nobody.
func (s *GrantStore) check(req NewGrantRequest) (Grant, error) {
	if _, ok := storedRoles[req.Role]; !ok {
		if req.Role == RoleAdmin.String() {
			return Grant{}, errors.New(`the admin role comes only from the config: grant "editor" instead`)
		}
		return Grant{}, errors.New(`role must be "editor" or "viewer"`)
	}
	g := req.Grant
	for _, f := range []struct {
		name   string
		values *[]string
	}{{"emails", &g.Emails}, {"domains", &g.Domains}, {"githubOrgs", &g.GitHubOrgs}, {"groups", &g.Groups}} {
		if *f.values == nil {
			continue
		}
		trimmed := make([]string, len(*f.values))
		for i, v := range *f.values {
			if trimmed[i] = strings.TrimSpace(v); trimmed[i] == "" {
				return Grant{}, fmt.Errorf("%s has an empty value", f.name)
			}
		}
		*f.values = trimmed
	}
	if len(g.Emails)+len(g.Domains)+len(g.GitHubOrgs)+len(g.Groups) == 0 {
		return Grant{}, errors.New("the grant names nobody: list emails, domains, githubOrgs, or groups")
	}
	return s.cfg.normalizeGrant(g)
}

// Remove removes the stored grant with the given ID, as removedBy.
func (s *GrantStore) Remove(ctx context.Context, id, removedBy string) error {
	if s.log.signer == nil {
		return ErrGrantsNeedSigningKey
	}
	_, err := s.log.change(ctx, removedBy, func(st *AccessState) ([]*Entry, error) {
		g, ok := st.Grants[id]
		if !ok {
			return nil, &storage.NotFoundError{Key: "grant " + id}
		}
		return []*Entry{{Kind: EntryGrantRemoved, Grant: &g}}, nil
	})
	return err
}

// List returns the stored grants, oldest first, then the config's, highest
// role first. A server without a signing key has no stored grants, and none
// lists a stored grant that gives nothing (see counts).
func (s *GrantStore) List(ctx context.Context) ([]ListedGrant, error) {
	list := []ListedGrant{}
	if s.log.signer != nil {
		if err := s.log.refresh(ctx); err != nil {
			return nil, fmt.Errorf("could not read stored grants: %w", err)
		}
		stored := slices.SortedFunc(maps.Values(s.log.view.Load().state.Grants), func(a, b StoredGrant) int {
			return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
		})
		for _, g := range stored {
			if _, ok := g.counts(); !ok {
				continue
			}
			list = append(list, ListedGrant{Source: GrantStored, ID: g.ID, Role: g.Role, Grant: g.Grant, CreatedAt: g.CreatedAt, CreatedBy: g.CreatedBy})
		}
	}
	for _, g := range s.cfg.grants {
		list = append(list, ListedGrant{Source: GrantFromConfig, Role: g.role.String(), Grant: g.grant})
	}
	return list, nil
}

// counts returns g as roles count it, unless g gives nothing: a grant of a
// role realm never stores, or with paths not in canonical form, which realm
// never writes either.
func (g StoredGrant) counts() (roleGrant, bool) {
	role, ok := storedRoles[g.Role]
	if !ok {
		return roleGrant{}, false
	}
	if paths, err := grantPaths(g.Paths); err != nil || !slices.Equal(paths, g.Paths) {
		return roleGrant{}, false
	}
	return roleGrant{role: role, grant: g.Grant}, true
}

// roleGrantsOf returns the stored grants that count (see counts), highest
// role first.
func roleGrantsOf(grants map[string]StoredGrant) []roleGrant {
	var out []roleGrant
	for _, g := range grants {
		if rg, ok := g.counts(); ok {
			out = append(out, rg)
		}
	}
	slices.SortFunc(out, func(a, b roleGrant) int { return cmp.Compare(b.role, a.role) })
	return out
}
