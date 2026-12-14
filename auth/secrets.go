package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"math/big"
	"strings"
)

// Every credential realm accepts starts with "realm_" and its kind, so a
// leaked one is easy to find with a pattern, and realm can tell the kinds
// apart. See docs/design/auth.md, "Formats".
const (
	// SecretPrefix begins a server secret (auth.secret), which 64 letters
	// and digits follow.
	SecretPrefix = "realm_secret_"
	// AdminKeyPrefix begins an admin key, which 64 letters and digits
	// follow.
	AdminKeyPrefix = "realm_admin_"
	// KeyPrefix begins an API key: realm_key_<id>_<secret>, an id of 16 hex
	// digits and a secret of 64.
	KeyPrefix = "realm_key_"
	// adminKeyHashPrefix begins an admin key's hash, which 64 hex digits
	// of its SHA-256 follow.
	adminKeyHashPrefix = "sha256:"
)

// The labels under which realm derives a key from auth.secret, one for
// each purpose (HKDF's info).
const (
	cookieKeyLabel  = "realm cookie key v1"
	signingKeyLabel = "realm access log signing key v1"
)

// isCredential reports whether s is the credential that prefix begins,
// SecretPrefix or AdminKeyPrefix: the prefix, and 64 letters and digits.
func isCredential(s, prefix string) bool {
	rest, ok := strings.CutPrefix(s, prefix)
	return ok && len(rest) == 64 && all(rest, isAlnum)
}

// parseKeyToken returns the id and secret of an API key's token, realm_key_
// with an id of 16 hex digits and a secret of 64; ok is false for anything
// else.
func parseKeyToken(token string) (id, secret string, ok bool) {
	rest, ok := strings.CutPrefix(token, KeyPrefix)
	if !ok {
		return "", "", false
	}
	id, secret, ok = strings.Cut(rest, "_")
	if !ok || len(id) != 16 || len(secret) != 64 || !all(id, isLowerHex) || !all(secret, isLowerHex) {
		return "", "", false
	}
	return id, secret, true
}

func all(s string, f func(byte) bool) bool {
	for i := range len(s) {
		if !f(s[i]) {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

func isLowerHex(c byte) bool {
	return 'a' <= c && c <= 'f' || '0' <= c && c <= '9'
}

// NewSecret returns a new server secret, for auth.secret.
func NewSecret() (string, error) {
	s, err := randomHex(32)
	if err != nil {
		return "", err
	}
	return SecretPrefix + s, nil
}

// NewAdminKey returns a new admin key, and its hash, for
// auth.adminKeyHashes.
func NewAdminKey() (key, hash string, err error) {
	s, err := randomHex(32)
	if err != nil {
		return "", "", err
	}
	key = AdminKeyPrefix + s
	return key, adminKeyHashPrefix + hashSecret(key), nil
}

// serverKeys are the keys realm derives from a server secret.
type serverKeys struct {
	// cookie is the AES-256-GCM key of session and sign-in cookies.
	cookie []byte
	// signer signs the access log.
	signer *logSigner
}

// deriveKeys returns the keys realm derives from the server secret
// secret, with HKDF-SHA256 (RFC 5869), each under a label of its own.
func deriveKeys(secret string) (serverKeys, error) {
	cookie, err := hkdf.Key(sha256.New, []byte(secret), nil, cookieKeyLabel, 32)
	if err != nil {
		return serverKeys{}, err
	}
	signer, err := deriveSigner(secret)
	if err != nil {
		return serverKeys{}, err
	}
	return serverKeys{cookie: cookie, signer: signer}, nil
}

// deriveSigner returns the access log's signing key, derived from the
// server secret secret: 40 bytes of HKDF-SHA256 reduced to an ECDSA P-256
// private key as FIPS 186-5 (A.2.1) does with extra random bits,
// d = (c mod (n−1)) + 1.
func deriveSigner(secret string) (*logSigner, error) {
	extra, err := hkdf.Key(sha256.New, []byte(secret), nil, signingKeyLabel, 40)
	if err != nil {
		return nil, err
	}
	curve := elliptic.P256()
	nMinus1 := new(big.Int).Sub(curve.Params().N, big.NewInt(1))
	d := new(big.Int).SetBytes(extra)
	d.Mod(d, nMinus1).Add(d, big.NewInt(1))
	k, err := ecdsa.ParseRawPrivateKey(curve, d.FillBytes(make([]byte, 32)))
	if err != nil {
		return nil, err
	}
	return &logSigner{signer: k, public: &k.PublicKey, id: keyID(&k.PublicKey)}, nil
}

// adminKeyHash is an admin key's hash, as the config lists it.
type adminKeyHash struct {
	// sum is the SHA-256 of the key, in hex.
	sum string
	// id is the key's fingerprint, which history and the access log name
	// the key by. It is not sum, which checks the key.
	id string
}

// parseAdminKeyHash returns the admin key hash s, sha256: and 64 hex
// digits in either case.
func parseAdminKeyHash(s string) (adminKeyHash, error) {
	sum, ok := strings.CutPrefix(s, adminKeyHashPrefix)
	sum = strings.ToLower(sum)
	if !ok || len(sum) != 64 || !all(sum, isLowerHex) {
		return adminKeyHash{}, errors.New("must be sha256: followed by the 64 hex digits of the admin key's SHA-256")
	}
	return adminKeyHash{sum: sum, id: hashBody([]byte("realm admin key fingerprint:" + sum))[:16]}, nil
}

// matchAdminKey returns the hash of hashes that token, an admin key,
// matches; ok is false when it matches none. It compares each in constant
// time.
func matchAdminKey(hashes []adminKeyHash, token string) (adminKeyHash, bool) {
	sum := hashSecret(token)
	var found adminKeyHash
	ok := false
	for _, h := range hashes {
		if sameSecret(sum, h.sum) {
			found, ok = h, true
		}
	}
	return found, ok
}

// sameSecret reports whether a and b are equal, in time that does not
// depend on where they differ.
func sameSecret(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
