package webhooks

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/utils"
)

// Config is one webhook, as the server's config lists it (server.webhooks).
type Config struct {
	// Name names the webhook in storage, logs, and metrics: lowercase
	// letters, digits, and "-", at most maxName. No two webhooks may share one.
	Name string `json:"name"`
	// URL is where realm calls, with http or https. It may be a reference
	// (utils.ResolveRef), for a URL that holds a token.
	URL string `json:"url"`
	// Paths are the chamber paths the website uses: 1 to maxPaths, and none
	// at or below another.
	Paths []string `json:"paths"`
	// Secret refers to the secret that signs the calls (see NewSecret). No
	// two webhooks may share one.
	Secret string `json:"secret"`
	// FallbackSecrets refer to secrets that also sign each call, while the
	// website moves to a new Secret.
	FallbackSecrets []string `json:"fallbackSecrets,omitempty"`
}

// secretPrefix begins a webhook's secret, which base64 follows: the format of
// Standard Webhooks, so that its libraries accept the secret as it is.
const secretPrefix = "whsec_"

// The sizes Standard Webhooks allows a secret, in bytes.
const (
	minSecretBytes = 24
	maxSecretBytes = 64
)

// NewSecret returns a new secret, for Config.Secret.
func NewSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	return secretPrefix + base64.StdEncoding.EncodeToString(b)
}

// parseSecret returns the key that the secret s holds. Its errors never hold
// any of s.
func parseSecret(s string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(s, secretPrefix)
	if !ok {
		return nil, fmt.Errorf("must begin with %s, as `realm generate webhook-secret` makes one", secretPrefix)
	}
	key, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("must be %s and then base64", secretPrefix)
	}
	if len(key) < minSecretBytes || len(key) > maxSecretBytes {
		return nil, fmt.Errorf("must hold %d to %d bytes, not %d", minSecretBytes, maxSecretBytes, len(key))
	}
	return key, nil
}

// parseConfigs checks configs and resolves what they refer to. Its errors
// name the webhook and the setting, and never a URL or a secret.
func parseConfigs(configs []Config) ([]*hook, error) {
	hooks := make([]*hook, len(configs))
	names := map[string]bool{}
	// the name of the webhook that uses each secret
	secrets := map[string]string{}
	for i, c := range configs {
		if err := checkName(c.Name); err != nil {
			return nil, fmt.Errorf("webhooks[%d]: %w", i, err)
		}
		fail := func(err error) error { return fmt.Errorf("webhook %q: %w", c.Name, err) }
		if names[c.Name] {
			return nil, fail(errors.New("two webhooks have this name"))
		}
		names[c.Name] = true

		h := &hook{name: c.Name, signal: make(chan struct{}, 1), dirty: map[string]struct{}{}}
		var err error
		if h.url, err = parseURL(c.URL); err != nil {
			return nil, fail(err)
		}
		if h.paths, err = parsePaths(c.Paths); err != nil {
			return nil, fail(err)
		}
		for j, ref := range append([]string{c.Secret}, c.FallbackSecrets...) {
			setting := "secret"
			if j > 0 {
				setting = fmt.Sprintf("fallbackSecrets[%d]", j-1)
			}
			secret, err := utils.ResolveSecretRef(setting, ref)
			if err != nil {
				return nil, fail(err)
			}
			key, err := parseSecret(secret)
			if err != nil {
				return nil, fail(fmt.Errorf("%s: %w", setting, err))
			}
			if other, used := secrets[string(key)]; used && other != c.Name {
				return nil, fail(fmt.Errorf("%s: webhook %q uses the same secret", setting, other))
			}
			secrets[string(key)] = c.Name
			h.keys = append(h.keys, key)
		}
		hooks[i] = h
	}
	return hooks, nil
}

// maxName is the longest name, in bytes: some storage keeps it as the name of
// a directory.
const maxName = 64

func checkName(name string) error {
	if name == "" {
		return errors.New("needs a name")
	}
	for _, c := range name {
		if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return fmt.Errorf("the name %q may hold only lowercase letters, digits, and \"-\"", name)
		}
	}
	if len(name) > maxName {
		return fmt.Errorf("the name %q is longer than %d characters", name, maxName)
	}
	return nil
}

func parseURL(ref string) (string, error) {
	raw, _, err := utils.ResolveRef(ref)
	if err != nil {
		return "", fmt.Errorf("url: %w", err)
	}
	// what url.Parse says of a bad URL holds the URL, which may hold a token
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("url must be an http or https URL with a host")
	}
	return raw, nil
}

// parsePaths returns paths in canonical form, sorted.
func parsePaths(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, errors.New("paths must name at least one chamber path")
	}
	// a change above them all is one note, which a call sends whole
	if len(paths) > maxPaths {
		return nil, fmt.Errorf("paths may name at most %d chamber paths; list one above them instead", maxPaths)
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		if err := storage.ValidateChamberPath(p); err != nil {
			return nil, fmt.Errorf("paths: %q: %w", p, err)
		}
		out[i] = utils.CanonicalPath(p)
		if storage.IsReservedPath(out[i]) {
			return nil, fmt.Errorf("paths: %q is under %s, which is reserved for realm's own data", p, storage.ReservedPrefix)
		}
		for _, q := range out[:i] {
			if strings.HasPrefix(q, out[i]) || strings.HasPrefix(out[i], q) {
				return nil, fmt.Errorf("paths: %s and %s overlap; list only the higher one", q, out[i])
			}
		}
	}
	slices.Sort(out)
	return out, nil
}
