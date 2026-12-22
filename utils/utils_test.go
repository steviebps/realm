package utils

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPathSplit(t *testing.T) {
	tests := []struct {
		path   string
		output []string
	}{
		{"", []string{}},
		{"/", []string{""}},
		{"/test/path", []string{"test", "path"}},
	}

	for _, test := range tests {
		output := pathSplit(test.path)
		if !slices.Equal(output, test.output) {
			t.Errorf("path: %q should return %q but returned %q", test.path, test.output, output)
		}
	}
}

func TestEnsureTrailingSlash(t *testing.T) {
	for in, want := range map[string]string{
		"":     "",
		"/":    "/",
		"/a":   "/a/",
		"/a/":  "/a/",
		" ":    " /",
		"/ a ": "/ a /",
	} {
		if got := EnsureTrailingSlash(in); got != want {
			t.Errorf("EnsureTrailingSlash(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCanonicalPath(t *testing.T) {
	for in, want := range map[string]string{
		"":          "/",
		"/":         "/",
		"a":         "/a/",
		"//a//b/":   "/a/b/",
		"/./a/./":   "/a/",
		"/a/../b/":  "/a/../b/",
		"/_realm":   "/_realm/",
		"a new one": "/a new one/",
	} {
		if got := CanonicalPath(in); got != want {
			t.Errorf("CanonicalPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveRef(t *testing.T) {
	t.Setenv("REALM_TEST_SECRET", "s3cret")
	t.Setenv("REALM_TEST_EMPTY", "")
	dir := t.TempDir()
	file := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	secretFile := file("secret", "  s3cret-from-file\n")
	emptyFile := file("empty", " \n")
	missing := filepath.Join(dir, "missing")

	tests := []struct {
		in    string
		want  string
		isRef bool
		// err is "" for success, "empty" for ErrEmptyRef, or a part of the
		// message of any other error.
		err string
	}{
		{in: "${REALM_TEST_SECRET}", want: "s3cret", isRef: true},
		{in: "$REALM_TEST_SECRET", want: "s3cret", isRef: true},
		{in: "${REALM_TEST_UNSET_SECRET}", isRef: true, err: "empty"},
		{in: "$REALM_TEST_EMPTY", isRef: true, err: "empty"},
		{in: "${file:" + secretFile + "}", want: "s3cret-from-file", isRef: true},
		{in: "${file:" + emptyFile + "}", isRef: true, err: "the file is empty"},
		{in: "${file:" + missing + "}", isRef: true, err: missing},
		{in: "${file:relative/path}", isRef: true, err: "absolute"},
		{in: "${file:}", isRef: true, err: "absolute"},
		{in: "literal", want: "literal"},
		{in: "pa$$word", want: "pa$$word"},
		{in: "abc$REALM_TEST_SECRET", want: "abc$REALM_TEST_SECRET"}, // only whole-value references resolve
		{in: "${REALM_TEST_SECRET}x", want: "${REALM_TEST_SECRET}x"},
		{in: "${REALM_TEST_SECRET", want: "${REALM_TEST_SECRET"},
		{in: "${1BAD}", want: "${1BAD}"},
		{in: "$file:" + secretFile, want: "$file:" + secretFile},
		{in: "$", want: "$"},
		{in: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, isRef, err := ResolveRef(tt.in)
			if isRef != tt.isRef {
				t.Errorf("isRef = %v, want %v", isRef, tt.isRef)
			}
			switch tt.err {
			case "":
				if err != nil || got != tt.want {
					t.Errorf("ResolveRef = %q, %v; want %q", got, err, tt.want)
				}
			case "empty":
				if !errors.Is(err, ErrEmptyRef) || !strings.Contains(err.Error(), tt.in) {
					t.Errorf("err = %v, want ErrEmptyRef naming %q", err, tt.in)
				}
			default:
				if err == nil || errors.Is(err, ErrEmptyRef) || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("err = %v, want one saying %q", err, tt.err)
				}
			}
		})
	}
}
