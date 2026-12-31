package realm

import (
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/steviebps/realm/client"
)

// apiCapability is an entry of sdk/conformance/api.json, which describes it.
type apiCapability struct {
	Name       string                 `json:"name"`
	Does       string                 `json:"does"`
	Go         []string               `json:"go"`
	TypeScript []string               `json:"typescript"`
	Without    map[string]*apiWithout `json:"without"`
	Differs    string                 `json:"differs"`
}

type apiWithout struct {
	Always string `json:"always"`
	Never  string `json:"never"`
	Open   string `json:"open"`
}

var issueLink = regexp.MustCompile(`^https://github\.com/steviebps/realm/issues/\d+$`)

// check returns what is wrong with an SDK's part of an entry, or "": names
// are its calls, and w is why it has none.
func (w *apiWithout) check(names []string) string {
	reasons := 0
	if w != nil {
		for _, reason := range []string{w.Always, w.Never, w.Open} {
			if reason != "" {
				reasons++
			}
		}
	}
	switch {
	case len(names) > 0 && w != nil:
		return "has names, and a reason to have none"
	case len(names) > 0:
		return ""
	case w == nil:
		return "has neither names nor a reason under without"
	case reasons != 1:
		return "needs one of always, never, and open"
	case w.Open != "" && !issueLink.MatchString(w.Open):
		return "open is not a link to an issue: " + w.Open
	}
	return ""
}

// TestAPIConformance holds sdk/conformance/api.json to what the Go SDK
// exports, and its entries to their form for both SDKs; the TypeScript SDK's
// test (test/api-conformance.test.ts) holds it to that SDK's exports.
func TestAPIConformance(t *testing.T) {
	var file struct {
		Description  string          `json:"description"`
		Capabilities []apiCapability `json:"capabilities"`
	}
	readContract(t, "api.json", &file)

	var names []string
	seen := map[string]bool{}
	for _, c := range file.Capabilities {
		if c.Name == "" || c.Does == "" || seen[c.Name] {
			t.Errorf("capability %q needs a name of its own, and what it does", c.Name)
		}
		seen[c.Name] = true
		sdks := map[string][]string{"go": c.Go, "typescript": c.TypeScript}
		for sdk, calls := range sdks {
			if problem := c.Without[sdk].check(calls); problem != "" {
				t.Errorf("%s: %s %s", c.Name, sdk, problem)
			}
		}
		for sdk := range c.Without {
			if _, ok := sdks[sdk]; !ok {
				t.Errorf("%s: without names %q, which is no SDK", c.Name, sdk)
			}
		}
		names = append(names, c.Go...)
	}

	exported := sdkExports(t)
	for _, name := range exported {
		if !slices.Contains(names, name) {
			t.Errorf("api.json has no capability for %s: add one, and say what the other SDKs do about it", name)
		}
	}
	for _, name := range names {
		if !slices.Contains(exported, name) {
			t.Errorf("api.json names %s, which the Go SDK does not export", name)
		}
	}
}

// sdkExports returns the exports api.json covers: Realm's methods,
// HttpClientConfig's fields, and this package's options and Err errors.
func sdkExports(t *testing.T) []string {
	t.Helper()
	var names []string
	for m := range reflect.TypeFor[*Realm]().Methods() {
		names = append(names, "Realm."+m.Name)
	}
	for f := range reflect.TypeFor[client.HttpClientConfig]().Fields() {
		names = append(names, "HttpClientConfig."+f.Name)
	}

	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	pkg, err := doc.NewFromFiles(fset, files, "github.com/steviebps/realm/pkg")
	if err != nil {
		t.Fatal(err)
	}
	var errs []string
	for _, v := range pkg.Vars {
		errs = append(errs, v.Names...)
	}
	for _, typ := range pkg.Types {
		errs = append(errs, typ.Name)
		for _, v := range typ.Vars {
			errs = append(errs, v.Names...)
		}
		if typ.Name == "RealmOption" {
			for _, f := range typ.Funcs {
				names = append(names, f.Name)
			}
		}
	}
	for _, name := range errs {
		if strings.HasPrefix(name, "Err") {
			names = append(names, name)
		}
	}
	return names
}
