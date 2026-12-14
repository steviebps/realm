package authtest

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// Credentials that tests configure realm with. Their hashes and
// fingerprints were computed apart from realm (shasum, OpenSSL), so tests
// can hold realm to them.
const (
	// Secret is a server secret (auth.secret).
	Secret = "realm_secret_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	// SecretSigningKey is the fingerprint of the access log signing key
	// realm derives from Secret.
	SecretSigningKey = "3cce23b45a231628"

	// AdminKey is an admin key, presented as a bearer token.
	AdminKey = "realm_admin_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789AB"
	// AdminKeyHash is AdminKey's hash, as auth.adminKeyHashes lists it.
	AdminKeyHash = "sha256:d58c5720a73dbb8efe99b13de19a3133c2d192d823f1b9dc96a1eaab95e8b2a7"
	// AdminKeyID is AdminKey's fingerprint, which history and the access
	// log's config entries name it by.
	AdminKeyID = "6d6286a9aea035cf"
)

// Ref returns a reference, ${file:/path}, to a new file that holds value,
// as a platform mounts a secret.
func Ref(t testing.TB, value string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return "${file:" + p + "}"
}

// SecretRef returns a reference to Secret.
func SecretRef(t testing.TB) string {
	t.Helper()
	return Ref(t, Secret)
}

// NewSecret returns a new random server secret, unlike Secret, for a test
// that rotates secrets.
func NewSecret(t testing.TB) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "realm_secret_" + hex.EncodeToString(b)
}
