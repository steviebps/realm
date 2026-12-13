package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/pkg/storage"
)

// TokenPrefix begins every API key token, so leaked keys are easy to spot
// with secret scanners.
const TokenPrefix = "realm_"

// keysKey is where API keys were stored before the access log. realm reads
// it once, to move its keys into the log (see openAccessLog), and for one
// release keeps it current on every change, for older servers sharing the
// storage. Only hashes of the secrets are kept.
const keysKey = storage.ReservedPrefix + "keys/"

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
	Delegate  bool      `json:"delegate,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy"`
	// Hash is the SHA-256 of the key's secret. It is never returned by the API.
	Hash string `json:"hash,omitempty"`
}

// Principal returns the principal a request authenticated by k acts as.
func (k *Key) Principal() *Principal {
	return &Principal{Kind: KindKey, ID: k.ID, Name: k.Name, Access: k.Access, Path: k.Path, Catalog: k.Catalog, Delegate: k.Delegate}
}

// KeyStore creates, lists, revokes, and verifies API keys, which the access
// log keeps (see AccessLog).
type KeyStore struct {
	log *AccessLog
}

// NewKeyStore returns a KeyStore over raw (non-inheriting) storage whose
// access log is unsigned, and so unchecked. Servers open theirs with New.
func NewKeyStore(strg storage.Storage) *KeyStore {
	return &KeyStore{log: newAccessLog(strg, nil, nil)}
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
		ID:        id,
		Name:      req.Name,
		Access:    req.Access,
		Path:      req.Path,
		Catalog:   req.Catalog,
		CreatedAt: time.Now().UTC(),
		CreatedBy: createdBy,
		Delegate:  req.Delegate,
		Hash:      hashSecret(secret),
	}
	_, err = s.log.change(ctx, createdBy, func(*AccessState) ([]*Entry, error) {
		return []*Entry{{Kind: EntryKeyCreated, Key: &key}}, nil
	})
	if err != nil {
		return Key{}, "", err
	}
	key.Hash = ""
	return key, TokenPrefix + id + "_" + secret, nil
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
	id, secret, ok := strings.Cut(strings.TrimPrefix(token, TokenPrefix), "_")
	if !ok || !strings.HasPrefix(token, TokenPrefix) || id == "" || secret == "" {
		return nil, ErrInvalidKey
	}

	view := s.log.view.Load()
	key, found := view.state.Keys[id]
	if time.Since(view.loadedAt) > keyCacheTTL || (!found && time.Since(view.loadedAt) > keyRefreshInterval) {
		// A known key keeps working on the stale view while another
		// request reloads it; an unknown key waits for the reload.
		locked := s.log.mu.TryLock()
		if !locked && !found {
			s.log.mu.Lock()
			locked = true
		}
		if locked {
			fresh, err := s.reload(ctx)
			s.log.mu.Unlock()
			if err != nil {
				return nil, fmt.Errorf("could not read API keys: %w", err)
			}
			key, found = fresh.state.Keys[id]
		}
	}
	if !found || subtle.ConstantTimeCompare([]byte(key.Hash), []byte(hashSecret(secret))) != 1 {
		return nil, ErrInvalidKey
	}
	return &key, nil
}

// reload refreshes the access log, unless another request just did.
// Callers must hold s.log.mu.
func (s *KeyStore) reload(ctx context.Context) (*accessView, error) {
	if view := s.log.view.Load(); time.Since(view.loadedAt) < keyRefreshInterval {
		return view, nil
	}
	if err := s.log.refreshLocked(ctx); err != nil {
		return nil, err
	}
	return s.log.view.Load(), nil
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
