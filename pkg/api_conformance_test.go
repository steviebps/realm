package realm

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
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
	Name       string   `json:"name"`
	Does       string   `json:"does"`
	Go         []string `json:"go"`
	TypeScript []string `json:"typescript"`
	Without    struct {
		Go         *apiWithout `json:"go"`
		TypeScript *apiWithout `json:"typescript"`
	} `json:"without"`
	Differs string `json:"differs"`
}

type apiWithout struct {
	Never string `json:"never"`
	Open  string `json:"open"`
}

var issueLink = regexp.MustCompile(`^https://github\.com/steviebps/realm/issues/\d+$`)

// check returns what is wrong with an SDK's part of an entry, or "": names
// are its calls, and w is why it has none.
func (w *apiWithout) check(names []string) string {
	switch {
	case len(names) > 0 && w != nil:
		return "has names, and a reason to have none"
	case len(names) > 0:
		return ""
	case w == nil:
		return "has neither names nor a reason under without"
	case (w.Never == "") == (w.Open == ""):
		return "needs one of never and open"
	case w.Open != "" && !issueLink.MatchString(w.Open):
		return "open is not a link to an issue: " + w.Open
	}
	return ""
}

// TestAPIConformance holds sdk/conformance/api.json to what the Go SDK
// exports, and its entries to their form for both SDKs; the TypeScript SDK's
// test (test/api-conformance.test.ts) holds it to that SDK's exports.
func TestAPIConformance(t *testing.T) {
	b, err := os.ReadFile("../sdk/conformance/api.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Description  string          `json:"description"`
		Capabilities []apiCapability `json:"capabilities"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatal(err)
	}

	var names []string
	seen := map[string]bool{}
	for _, c := range file.Capabilities {
		if c.Name == "" || c.Does == "" || seen[c.Name] {
			t.Errorf("capability %q needs a name of its own, and what it does", c.Name)
		}
		seen[c.Name] = true
		if problem := c.Without.Go.check(c.Go); problem != "" {
			t.Errorf("%s: go %s", c.Name, problem)
		}
		if problem := c.Without.TypeScript.check(c.TypeScript); problem != "" {
			t.Errorf("%s: typescript %s", c.Name, problem)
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

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.IsExported() && returnsOption(d) {
					names = append(names, d.Name.Name)
				}
			case *ast.GenDecl:
				names = append(names, errorNames(d)...)
			}
		}
	}
	return names
}

func returnsOption(f *ast.FuncDecl) bool {
	if f.Recv != nil || f.Type.Results == nil || len(f.Type.Results.List) != 1 {
		return false
	}
	result, ok := f.Type.Results.List[0].Type.(*ast.Ident)
	return ok && result.Name == "RealmOption"
}

// errorNames returns the variables and types d declares whose names start
// with Err, as the errors of the getters do.
func errorNames(d *ast.GenDecl) []string {
	var names []string
	for _, spec := range d.Specs {
		var declared []*ast.Ident
		switch s := spec.(type) {
		case *ast.ValueSpec:
			declared = s.Names
		case *ast.TypeSpec:
			declared = []*ast.Ident{s.Name}
		}
		for _, id := range declared {
			if strings.HasPrefix(id.Name, "Err") {
				names = append(names, id.Name)
			}
		}
	}
	return names
}
