// Package utils holds helpers realm's packages share: reading and writing
// JSON, canonical chamber paths, and the references a config gives its
// secrets as ([ResolveRef]).
package utils

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ParseURL returns a url.URL when the passed string is a valid url with a host and scheme
func ParseURL(str string) (*url.URL, error) {
	u, err := url.Parse(str)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, errors.New("URL string must contain a protocol scheme and host")
	}
	return u, nil
}

// WriteInterfaceWith writes v to w as JSON and a newline, indented by two
// spaces when pretty.
func WriteInterfaceWith(w io.Writer, v any, pretty bool) error {
	enc := json.NewEncoder(w)
	if pretty {
		enc.SetIndent("", "  ")
	}

	return enc.Encode(v)
}

// ReadInterfaceWith decodes a single JSON value from r into v, rejecting
// unknown fields. An empty input is not an error and leaves v untouched; use
// ReadRequiredInterfaceWith when a value must be present.
func ReadInterfaceWith(r io.Reader, v any) error {
	if err := ReadRequiredInterfaceWith(r, v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}

	return nil
}

// ReadRequiredInterfaceWith is like ReadInterfaceWith but returns io.EOF when r
// holds no JSON value, so callers can tell an empty body from an empty object.
func ReadRequiredInterfaceWith(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()

	return dec.Decode(v)
}

// OpenFile opens the file for reading. Its error names the file, says when
// it does not exist, and wraps the cause. The caller closes the file.
func OpenFile(fileName string) (io.ReadCloser, error) {
	file, err := os.OpenFile(fileName, os.O_RDONLY, 0755)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return file, fmt.Errorf("could not open file %q because it does not exist: %w", fileName, err)
		}
		return file, fmt.Errorf("could not open file %q: %w", fileName, err)
	}

	return file, nil
}

// ErrEmptyRef is wrapped by ResolveRef's error for a reference that names an
// unset or empty environment variable.
var ErrEmptyRef = errors.New("names nothing: the variable is unset or empty")

const filePrefix = "file:"

// ResolveRef returns the value that s refers to, and whether s is a
// reference: ${NAME} or $NAME names the environment variable NAME, and
// ${file:/path} the contents of the file at that absolute path, without
// surrounding whitespace. Only a reference that is the whole of s resolves,
// so a literal value containing "$" is returned as written, with isRef
// false.
//
// Its errors name the reference, never a value. A reference to an unset or
// empty variable, or to an empty file, returns an error wrapping
// ErrEmptyRef.
func ResolveRef(s string) (value string, isRef bool, err error) {
	name, ok := strings.CutPrefix(s, "$")
	if !ok {
		return s, false, nil
	}
	if inner, braced := strings.CutPrefix(name, "{"); braced {
		if name, ok = strings.CutSuffix(inner, "}"); !ok {
			return s, false, nil
		}
		if p, isFile := strings.CutPrefix(name, filePrefix); isFile {
			return readRef(s, p)
		}
	}
	if !isEnvName(name) {
		return s, false, nil
	}
	if value = os.Getenv(name); value == "" {
		return "", true, fmt.Errorf("%s %w", s, ErrEmptyRef)
	}
	return value, true, nil
}

// readRef returns the contents, without surrounding whitespace, of the file
// at p, which the reference ref names.
func readRef(ref, p string) (string, bool, error) {
	if !path.IsAbs(p) && !filepath.IsAbs(p) {
		return "", true, fmt.Errorf("%s: a file reference needs an absolute path", ref)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			// the path is in ref already
			err = pe.Err
		}
		return "", true, fmt.Errorf("%s: could not read the file: %w", ref, err)
	}
	value := strings.TrimSpace(string(b))
	if value == "" {
		return "", true, fmt.Errorf("%s: the file is empty", ref)
	}
	return value, true, nil
}

// ResolveSecretRef returns the secret that ref, the value of the setting
// name, refers to (ResolveRef). A secret must be a reference, so that none
// is written into a config. Its errors name the setting and the reference,
// never a secret.
func ResolveSecretRef(name, ref string) (string, error) {
	v, isRef, err := ResolveRef(ref)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w", name, err)
	case !isRef:
		return "", fmt.Errorf("%s must be a reference, such as ${NAME} or ${file:/path}, never the secret itself", name)
	}
	return v, nil
}

// isEnvName reports whether s is a portable environment variable name.
func isEnvName(s string) bool {
	if s == "" || ('0' <= s[0] && s[0] <= '9') {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case c == '_', 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		default:
			return false
		}
	}
	return true
}

// EnsureTrailingSlash adds a trailing slash to s if it lacks one, and leaves
// an empty s as it is. Spaces are kept: they are part of storage keys.
func EnsureTrailingSlash(s string) string {
	if len(s) > 0 && s[len(s)-1] != '/' {
		s += "/"
	}
	return s
}

// CanonicalPath roots p, gives it a trailing slash, and drops empty and "."
// segments ("a//./b" → "/a/b/"): the form the server reads chamber paths in,
// and keys' and grants' paths are stored in. ".." segments are kept, for
// storage to reject.
func CanonicalPath(p string) string {
	var b strings.Builder
	b.WriteByte('/')
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." {
			continue
		}
		b.WriteString(seg)
		b.WriteByte('/')
	}
	return b.String()
}

func pathSplit(p string) []string {
	dir, last := path.Split(p)
	if dir == "/" {
		return []string{last}
	}
	if dir == "" {
		return []string{}
	}
	return append(pathSplit(path.Clean(dir)), last)
}
