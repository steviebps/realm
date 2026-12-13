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
	"sync"
	"sync/atomic"
	"time"

	"github.com/steviebps/realm/pkg/storage"
)

// TokenPrefix begins every API key token, so leaked keys are easy to spot
// with secret scanners.
const TokenPrefix = "realm_"

// keysKey is where API keys are stored, beneath realm's reserved metadata
// prefix. Only hashes of the secrets are kept.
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
	// makes it for (see Principal.OnBehalfOf). It is fixed for the key's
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

// KeyStore creates, lists, revokes, and verifies API keys kept in storage.
type KeyStore struct {
	strg storage.Storage

	// refreshMu lets one request at a time reload the snapshot.
	refreshMu sync.Mutex
	// snap is the immutable set of keys that Verify reads without locking.
	snap atomic.Pointer[keySnapshot]
}

type keySnapshot struct {
	keys     map[string]Key
	loadedAt time.Time
}

// NewKeyStore returns a KeyStore over raw (non-inheriting) storage.
func NewKeyStore(strg storage.Storage) *KeyStore {
	return &KeyStore{strg: strg}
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
	if r.Delegate && r.Access != AccessWrite {
		return errors.New("only write keys may be delegate keys")
	}
	var err error
	if r.Path, err = scopePath(r.Path); err != nil {
		return fmt.Errorf("path %w", err)
	}
	return nil
}

// Create stores a new key and returns it with its token, which is not
// recoverable afterwards. An invalid request returns an error wrapping
// ErrInvalidKeyRequest.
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
	err = s.update(ctx, func(keys map[string]Key) error {
		keys[id] = key
		return nil
	})
	if err != nil {
		return Key{}, "", err
	}
	key.Hash = ""
	return key, TokenPrefix + id + "_" + secret, nil
}

// List returns every key, oldest first, without secret hashes.
func (s *KeyStore) List(ctx context.Context) ([]Key, error) {
	keys, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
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

// Revoke deletes the key with the given ID.
func (s *KeyStore) Revoke(ctx context.Context, id string) error {
	return s.update(ctx, func(keys map[string]Key) error {
		if _, ok := keys[id]; !ok {
			return &storage.NotFoundError{Key: "key " + id}
		}
		delete(keys, id)
		return nil
	})
}

// Verify returns the key a token belongs to, or ErrInvalidKey.
func (s *KeyStore) Verify(ctx context.Context, token string) (*Key, error) {
	id, secret, ok := strings.Cut(strings.TrimPrefix(token, TokenPrefix), "_")
	if !ok || !strings.HasPrefix(token, TokenPrefix) || id == "" || secret == "" {
		return nil, ErrInvalidKey
	}

	snap := s.snap.Load()
	var key Key
	found := false
	if snap != nil {
		key, found = snap.keys[id]
	}
	if snap == nil || time.Since(snap.loadedAt) > keyCacheTTL || (!found && time.Since(snap.loadedAt) > keyRefreshInterval) {
		// A known key keeps working on the stale snapshot while another
		// request reloads it; an unknown key waits for the reload.
		locked := s.refreshMu.TryLock()
		if !locked && !found {
			s.refreshMu.Lock()
			locked = true
		}
		if locked {
			fresh, err := s.reload(ctx)
			s.refreshMu.Unlock()
			if err != nil {
				return nil, err
			}
			key, found = fresh.keys[id]
		}
	}
	if !found || subtle.ConstantTimeCompare([]byte(key.Hash), []byte(hashSecret(secret))) != 1 {
		return nil, ErrInvalidKey
	}
	return &key, nil
}

// reload replaces the snapshot from storage, unless another request just did.
// Callers must hold s.refreshMu.
func (s *KeyStore) reload(ctx context.Context) (*keySnapshot, error) {
	if snap := s.snap.Load(); snap != nil && time.Since(snap.loadedAt) < keyRefreshInterval {
		return snap, nil
	}
	keys, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	snap := &keySnapshot{keys: keys, loadedAt: time.Now()}
	s.snap.Store(snap)
	return snap, nil
}

// update atomically applies fn to the stored keys and persists the result.
func (s *KeyStore) update(ctx context.Context, fn func(map[string]Key) error) error {
	keys, err := storage.UpdateJSON(ctx, s.strg, keysKey, func(keys *map[string]Key) error {
		if *keys == nil {
			*keys = map[string]Key{}
		}
		return fn(*keys)
	})
	if err != nil {
		return err
	}
	s.snap.Store(&keySnapshot{keys: keys, loadedAt: time.Now()})
	return nil
}

// load reads the stored keys.
func (s *KeyStore) load(ctx context.Context) (map[string]Key, error) {
	keys := map[string]Key{}
	if _, err := storage.ReadJSON(ctx, s.strg, keysKey, &keys); err != nil {
		return nil, fmt.Errorf("could not read API keys: %w", err)
	}
	return keys, nil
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
