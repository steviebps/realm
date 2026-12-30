package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/pkg/storage"
)

// keyCacheTTL bounds how long a key revoked through another server sharing
// the storage keeps working in this one.
const keyCacheTTL = 30 * time.Second

// keyRefreshInterval limits how often unknown key IDs trigger a reload, so
// guessed tokens cannot turn into a storage read per request.
const keyRefreshInterval = 5 * time.Second

var (
	// ErrInvalidKey is returned for a token that is malformed, unknown, or revoked.
	ErrInvalidKey = errors.New("invalid API key")
	// ErrInvalidKeyRequest wraps the reason a NewKeyRequest was rejected.
	ErrInvalidKeyRequest = errors.New("invalid key request")
)

// Key is an API key. Its secret is shown once, when it is created.
type Key struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Access Access `json:"access"`
	Path   string `json:"path"`
	// Catalog lets the key label values in the attribute catalog, whatever
	// its path (see Principal.CanLabelCatalog). Only read and write keys may
	// have it.
	Catalog bool `json:"catalog,omitempty"`
	// Delegate lets a write key name, in each change it makes, the user it
	// makes it for (see Principal.CanNameUser). It is fixed for the key's
	// life; keys stored before it existed are not delegate keys.
	Delegate bool `json:"delegate,omitempty"`
	// Attributes are fixed evaluation context attributes merged over any
	// attribute of the same name in an evaluation request. Only evaluate keys
	// may have them; keys stored before they existed have none.
	Attributes map[string]string `json:"attributes,omitempty"`
	CreatedAt  time.Time         `json:"createdAt"`
	CreatedBy  string            `json:"createdBy"`
	// Hash is the SHA-256 of the key's secret. It is never returned by the API.
	Hash string `json:"hash,omitempty"`
}

// Principal returns the principal a request authenticated by k acts as.
func (k *Key) Principal() *Principal {
	return &Principal{
		Kind:       KindKey,
		ID:         k.ID,
		Name:       k.Name,
		Access:     k.Access,
		Path:       k.Path,
		Catalog:    k.Catalog,
		Delegate:   k.Delegate,
		Attributes: maps.Clone(k.Attributes),
	}
}

// KeyStore creates, lists, revokes, and verifies API keys, which the access
// log keeps (see AccessLog).
type KeyStore struct {
	log *AccessLog
}

// NewKeyRequest describes a key to create.
type NewKeyRequest struct {
	Name   string `json:"name"`
	Access Access `json:"access"`
	Path   string `json:"path"`
	// Catalog gives the key the catalog capability (see Key.Catalog).
	Catalog bool `json:"catalog,omitempty"`
	// Delegate asks for a delegate key (see Key.Delegate), which must be a
	// write key: only writes record who they were made for.
	Delegate bool `json:"delegate,omitempty"`
	// Attributes fixes evaluation context attributes on evaluate requests (see
	// Key.Attributes). Only evaluate keys may have them.
	Attributes map[string]string `json:"attributes,omitempty"`
}

// validate checks the request and normalizes its path.
func (r *NewKeyRequest) validate() error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || len(r.Name) > 64 {
		return errors.New("name must be between 1 and 64 characters")
	}
	if !r.Access.valid() {
		return fmt.Errorf("access must be %q, %q, or %q", AccessEvaluate, AccessRead, AccessWrite)
	}
	if r.Catalog && !r.Access.labelsCatalog() {
		return fmt.Errorf("%s keys are public, so they cannot label the catalog: give a %q or %q key the catalog capability", r.Access, AccessRead, AccessWrite)
	}
	if r.Delegate && !r.Access.delegates() {
		return errors.New("only write keys may be delegate keys")
	}
	if len(r.Attributes) == 0 {
		r.Attributes = nil
	} else {
		if !r.Access.fixesAttributes() {
			return errors.New("only evaluate keys may fix attributes")
		}
		const maxFixedAttributes = 64
		if len(r.Attributes) > maxFixedAttributes {
			return fmt.Errorf("attributes may have at most %d entries", maxFixedAttributes)
		}
		cleaned := make(map[string]string, len(r.Attributes))
		for k, v := range r.Attributes {
			name := strings.TrimSpace(k)
			if name == "" || len(name) > 128 {
				return errors.New("attribute names must be between 1 and 128 characters")
			}
			if name != k {
				return fmt.Errorf("attribute name %q must not have surrounding whitespace", k)
			}
			if len(v) > 256 {
				return fmt.Errorf("attribute %q value must be at most 256 characters", k)
			}
			cleaned[name] = v
		}
		r.Attributes = cleaned
	}
	if err := storage.ValidateChamberPath(r.Path); err != nil {
		return fmt.Errorf("path %q: %w", r.Path, err)
	}
	var err error
	if r.Path, err = scopePath(r.Path); err != nil {
		return fmt.Errorf("path %w", err)
	}
	return nil
}

// Create stores a new key, made by createdBy, and returns it with its
// token, which is not recoverable afterwards. An invalid request returns
// an error wrapping ErrInvalidKeyRequest.
func (s *KeyStore) Create(ctx context.Context, req NewKeyRequest, createdBy string) (Key, string, error) {
	if err := req.validate(); err != nil {
		return Key{}, "", fmt.Errorf("%w: %w", ErrInvalidKeyRequest, err)
	}
	id, err := randomHex(8)
	if err != nil {
		return Key{}, "", err
	}
	secret, err := randomHex(32)
	if err != nil {
		return Key{}, "", err
	}
	key := Key{
		ID:         id,
		Name:       req.Name,
		Access:     req.Access,
		Path:       req.Path,
		Catalog:    req.Catalog,
		CreatedAt:  time.Now().UTC(),
		CreatedBy:  createdBy,
		Delegate:   req.Delegate,
		Attributes: maps.Clone(req.Attributes),
		Hash:       hashSecret(secret),
	}
	_, err = s.log.change(ctx, createdBy, func(*AccessState) ([]*Entry, error) {
		return []*Entry{{Kind: EntryKeyCreated, Key: &key}}, nil
	})
	if err != nil {
		return Key{}, "", err
	}
	key.Hash = ""
	key.Attributes = maps.Clone(key.Attributes)
	return key, KeyPrefix + id + "_" + secret, nil
}

// List returns every key, oldest first, without secret hashes.
func (s *KeyStore) List(ctx context.Context) ([]Key, error) {
	if err := s.log.refresh(ctx); err != nil {
		return nil, fmt.Errorf("could not read API keys: %w", err)
	}
	keys := s.log.view.Load().state.Keys
	list := make([]Key, 0, len(keys))
	for _, k := range keys {
		k.Hash = ""
		k.Attributes = maps.Clone(k.Attributes)
		list = append(list, k)
	}
	slices.SortFunc(list, func(a, b Key) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return list, nil
}

// Revoke revokes the key with the given ID, as revokedBy.
func (s *KeyStore) Revoke(ctx context.Context, id, revokedBy string) error {
	_, err := s.log.change(ctx, revokedBy, func(st *AccessState) ([]*Entry, error) {
		key, ok := st.Keys[id]
		if !ok {
			return nil, &storage.NotFoundError{Key: "key " + id}
		}
		key.Hash = ""
		return []*Entry{{Kind: EntryKeyRevoked, Key: &key}}, nil
	})
	return err
}

// Verify returns the key a token belongs to, or ErrInvalidKey.
func (s *KeyStore) Verify(ctx context.Context, token string) (*Key, error) {
	id, secret, ok := parseKeyToken(token)
	if !ok {
		return nil, ErrInvalidKey
	}

	view := s.log.view.Load()
	key, found := view.state.Keys[id]
	if !found || view.stale() {
		// A known key keeps working on the stale view while another
		// request reads it again; an unknown key waits for that read.
		maxAge, wait := keyCacheTTL, false
		if !found {
			maxAge, wait = keyRefreshInterval, true
		}
		fresh, err := s.log.refreshIfOlder(ctx, maxAge, wait)
		if err != nil {
			return nil, fmt.Errorf("could not read API keys: %w", err)
		}
		key, found = fresh.state.Keys[id]
	}
	if !found || subtle.ConstantTimeCompare([]byte(key.Hash), []byte(hashSecret(secret))) != 1 {
		return nil, ErrInvalidKey
	}
	key.Attributes = maps.Clone(key.Attributes)
	return &key, nil
}

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
