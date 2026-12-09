// Package docs holds the tests of the repository's documentation.
package docs

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestSnippets vets the Go blocks of the repository's markdown (```go), so a
// doc can't go on calling a function, passing an option, or using a type the
// code no longer has. A block with a package clause is a whole file, vetted
// as it is; any other block is a fragment, vetted as the body of a function
// after prelude, which declares the names fragments use without defining
// them. A block that isn't meant to compile, such as pseudo-code, opts out
// with nocheck after its language: ```go nocheck. go vet reports a block's
// first error at its line in the doc.
//
// This checks what go vet checks, not behavior.
// sdk/typescript/test/snippets.test.ts does the same for TypeScript blocks.
func TestSnippets(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go vet")
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	all, err := goSnippets(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, func(s snippet) bool { return s.doc == "README.md" }) {
		t.Fatal("found no Go blocks in README.md")
	}

	dir := t.TempDir()
	for i, s := range all {
		code := fmt.Sprintf("//line %s:%d\n%s\n", filepath.ToSlash(filepath.Join(root, s.doc)), s.line+1, s.code)
		if !isFile(s.code) {
			code = prelude + "\nfunc fragment() {\n" + code
			for _, name := range declared(s.code) {
				code += "_ = " + name + "\n"
			}
			code += "}\n"
		}
		// each block is a package of its own, since go vet stops at a
		// package's first error
		file := filepath.Join(dir, fmt.Sprint(i), "snippet.go")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(code), 0o644); err != nil {
			t.Fatal(err)
		}
		// one at a time: the first go vet may have to build every dependency
		t.Run(fmt.Sprintf("%s:%d", s.doc, s.line), func(t *testing.T) {
			// the file's imports resolve in this module
			out, err := exec.Command("go", "vet", file).CombinedOutput()
			if err != nil {
				msg := string(out)
				for _, prefix := range []string{root + string(filepath.Separator), filepath.ToSlash(root) + "/"} {
					msg = strings.ReplaceAll(msg, prefix, "")
				}
				t.Errorf("go vet: %v\n%s", err, msg)
			}
		})
	}
}

func TestGoBlocks(t *testing.T) {
	tests := []struct {
		name, markdown string
		want           []snippet
	}{
		{"a block", "text\n```go\na()\n```\n", []snippet{{"doc.md", 2, "a()"}}},
		{"nocheck", "```go nocheck\na()\n```\n", nil},
		{"another language", "```ts\na;\n```\n", nil},
		{"in a list item", "1. Run:\n\n   ```go\n   a()\n   \tb()\n   ```\n", []snippet{{"doc.md", 3, "a()\n\tb()"}}},
		{"a longer fence", "````go\n```\n````\n", []snippet{{"doc.md", 1, "```"}}},
		{"a tilde fence", "~~~go\na()\n~~~\n", []snippet{{"doc.md", 1, "a()"}}},
		{"CRLF", "```go\r\na()\r\n```\r\n", []snippet{{"doc.md", 1, "a()"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := goBlocks("doc.md", tt.markdown); !slices.Equal(got, tt.want) {
				t.Errorf("goBlocks() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// prelude declares the names that the docs' Go fragments use without
// defining them, for the harness that vets them. A fragment that defines one
// of them uses its own.
const prelude = `package snippets

import (
	"context"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/steviebps/realm/client"
	realm "github.com/steviebps/realm/pkg"
)

var (
	c                                 *client.HttpClient
	rlm                               *realm.Realm
	r                                 *http.Request
	ctx                               context.Context
	span                              trace.Span
	sha, userID, tenantID, locationID string
)

// so that fragments needn't use every import
var (
	_ = log.Printf
	_ = os.Getenv
	_ = strconv.Itoa
	_ = time.Second
	_ = attribute.String
)
`

// snippet is a code block of a markdown document.
type snippet struct {
	doc  string // the document, from the repository's root
	line int    // the line of the block's opening fence, from 1
	code string
}

// goSnippets returns the Go blocks to vet of the markdown below root, except
// in dot directories and node_modules.
func goSnippets(root string) ([]snippet, error) {
	var all []snippet
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || filepath.Ext(path) != ".md" {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		doc, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		all = append(all, goBlocks(filepath.ToSlash(doc), string(text))...)
		return nil
	})
	return all, err
}

var fence = regexp.MustCompile("^( *)(`{3,}|~{3,})(.*)$")

// goBlocks returns the Go blocks to vet of a markdown document.
func goBlocks(doc, text string) []snippet {
	var found []snippet
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		m := fence.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		indent, marks, info := len(m[1]), m[2], strings.Fields(m[3])
		end := i + 1
		for end < len(lines) && !closes(lines[end], marks) {
			end++
		}
		if len(info) > 0 && info[0] == "go" && !slices.Contains(info[1:], "nocheck") {
			code := slices.Clone(lines[i+1 : end])
			for j, line := range code {
				// the fence's indentation, as in a list item
				code[j] = line[min(indent, len(line)-len(strings.TrimLeft(line, " "))):]
			}
			found = append(found, snippet{doc: doc, line: i + 1, code: strings.Join(code, "\n")})
		}
		i = end
	}
	return found
}

// closes reports whether line closes a block opened with the fence marks.
func closes(line, marks string) bool {
	line = strings.Trim(line, " ")
	return len(line) >= len(marks) && strings.Trim(line, marks[:1]) == ""
}

// isFile reports whether code is a whole Go file rather than a fragment.
func isFile(code string) bool {
	_, err := parser.ParseFile(token.NewFileSet(), "", code, parser.PackageClauseOnly)
	return err == nil
}

// declared returns the variables a fragment declares at its top level, which
// the harness then uses: a fragment may well end with a variable it shows
// but doesn't use (enabled, _ := rlm.Bool(…)), which Go refuses.
func declared(fragment string) []string {
	f, err := parser.ParseFile(token.NewFileSet(), "", "package p\nfunc _() {\n"+fragment+"\n}", 0)
	if err != nil {
		return nil // go vet reports it
	}
	var names []string
	add := func(id *ast.Ident) {
		if id.Name != "_" && !slices.Contains(names, id.Name) {
			names = append(names, id.Name)
		}
	}
	for _, stmt := range f.Decls[0].(*ast.FuncDecl).Body.List {
		switch stmt := stmt.(type) {
		case *ast.AssignStmt:
			if stmt.Tok == token.DEFINE {
				for _, lhs := range stmt.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						add(id)
					}
				}
			}
		case *ast.DeclStmt:
			if decl, ok := stmt.Decl.(*ast.GenDecl); ok && decl.Tok == token.VAR {
				for _, spec := range decl.Specs {
					for _, id := range spec.(*ast.ValueSpec).Names {
						add(id)
					}
				}
			}
		}
	}
	return names
}
