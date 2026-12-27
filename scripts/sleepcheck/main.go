// Command sleepcheck refuses a wait that a Go test makes on the real clock:
// a time.Sleep, or a bare <-time.After, outside a testing/synctest bubble,
// where a loaded machine overshoots it by more than any margin. make lint
// and CI's lint job run it from the top of the repository:
//
//	go run ./scripts/sleepcheck
//
// It reads syntax only, and takes code to run on the clock of the place it
// is written: in a bubble when that is inside the function synctest.Test
// is handed (directly, or through a function that hands its own parameter
// on). A function with a name, declared in the package or given a local
// name, runs on the real clock when something on the real clock names it.
// A function literal that is called or handed on where it is written runs
// with what holds it, and one that is stored without a name (a table's
// case) is taken to run in the bubble its test opens, if it opens one. It
// cannot tell which methods a bubble reaches, so a sleep in a method is on
// the real clock. It does not see a wait made another way: a timer, or a
// select with a time.After case.
//
// A sleep that must be on the real clock says why, in a comment that ends
// its line or has the line above to itself:
//
//	time.Sleep(f.delay) //sleepcheck:allow the latency of a slow backend
package main

import (
	"bytes"
	"cmp"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func main() {
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "usage: sleepcheck [directory]")
	}
	flag.Parse()
	root := "."
	if flag.NArg() > 0 {
		root = flag.Arg(0)
	}
	os.Exit(run(os.Stdout, root))
}

const help = `
sleepcheck: a test must not wait on the real clock, which a loaded machine overshoots (CLAUDE.md, "No sleeping to wait").
  To wait for something to happen: receive from a channel, or run the test in synctest.Test and call synctest.Wait.
  To let time pass: run the test in synctest.Test, where time.Sleep moves the clock exactly.
  If the code under test cannot run in a bubble, or the sleep is a fake's latency: say why on its line or the line above, //sleepcheck:allow <reason>.
`

// run checks the tests below root and reports to w. It returns the exit
// status: 0 when no test waits on the real clock, 1 when one does, and 2
// when the check could not run.
func run(w io.Writer, root string) int {
	found, err := findSleeps(root)
	if err != nil {
		fmt.Fprintln(w, "sleepcheck:", err)
		return 2
	}
	if len(found) == 0 {
		return 0
	}
	for _, s := range found {
		fmt.Fprintf(w, "%s:%d: %s waits on the real clock: %s outside a synctest bubble", s.file, s.line, s.fn, s.what)
		if s.note != "" {
			fmt.Fprintf(w, " (%s)", s.note)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprint(w, help)
	return 1
}

// sleep is a wait a test makes on the real clock.
type sleep struct {
	file string // slash-separated, from the root
	line int
	fn   string // the top-level declaration that holds it
	what string // how it is spelled: time.Sleep or <-time.After
	note string // what is wrong with its //sleepcheck:allow, if it has one
}

// findSleeps returns the sleeps on the real clock in the test files below
// root, in the order of their files and lines. Like the go tool, it skips
// testdata and directories whose names start with . or _, and it skips
// vendor and node_modules.
func findSleeps(root string) ([]sleep, error) {
	dirs := map[string]map[string][]byte{} // directory → file name → source
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			skipped := name == "testdata" || name == "vendor" || name == "node_modules" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
			if skipped && file != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(file))
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(rel)
		if dirs[dir] == nil {
			dirs[dir] = map[string][]byte{}
		}
		dirs[dir][name] = src
		return nil
	})
	if err != nil {
		return nil, err
	}
	var found []sleep
	for dir, srcs := range dirs {
		sleeps, err := dirSleeps(dir, srcs)
		if err != nil {
			return nil, err
		}
		found = append(found, sleeps...)
	}
	slices.SortFunc(found, bySource)
	return found, nil
}

func bySource(a, b sleep) int {
	return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line))
}

// dirSleeps returns the sleeps on the real clock in the test files of one
// directory, srcs by file name, in the order of their files and lines.
func dirSleeps(dir string, srcs map[string][]byte) ([]sleep, error) {
	fset := token.NewFileSet()
	pkgs := map[string][]*file{} // package name → its files
	for _, name := range slices.Sorted(maps.Keys(srcs)) {
		parsed, err := parser.ParseFile(fset, path.Join(dir, name), srcs[name], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		pkg := parsed.Name.Name
		pkgs[pkg] = append(pkgs[pkg], &file{
			ast:         parsed,
			timePkg:     importName(parsed, "time"),
			synctestPkg: importName(parsed, "testing/synctest"),
			allows:      allowComments(fset, parsed, srcs[name]),
		})
	}
	var found []sleep
	for _, pkg := range slices.Sorted(maps.Keys(pkgs)) {
		found = append(found, packageSleeps(fset, pkgs[pkg])...)
	}
	slices.SortFunc(found, bySource)
	return found, nil
}

// file is a parsed test file.
type file struct {
	ast *ast.File
	// the names the file knows the time and testing/synctest packages by
	timePkg, synctestPkg string
	allows               allows
}

// unit is code that runs together, on one clock: a top-level declaration,
// or a function literal that a declaration gives a local name.
type unit struct {
	name  string // the top-level declaration, as a report names it
	local string // the local name, of a function literal
	node  ast.Node
	file  *file
	// the waits whose clock is that of whatever runs the unit
	sleeps []sleep
}

func packageSleeps(fset *token.FileSet, files []*file) []sleep {
	var decls []*unit
	// the functions, not the methods: the only declarations whose uses
	// the syntax shows
	funcs := map[string]*unit{}
	for _, f := range files {
		for _, d := range f.ast.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				dc := &unit{name: funcName(d), node: d, file: f}
				decls = append(decls, dc)
				if d.Recv == nil {
					funcs[d.Name.Name] = dc
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if name := specName(spec); name != "" {
						decls = append(decls, &unit{name: name, node: spec, file: f})
					}
				}
			}
		}
	}
	// the functions that hand a parameter to synctest.Test, and which
	wrappers := map[string]int{}
	for name, dc := range funcs {
		if i := bubbleParam(dc); i >= 0 {
			wrappers[name] = i
		}
	}

	units := slices.Clone(decls)
	named := map[*unit]bool{}       // the units that another names
	realUses := map[*unit][]*unit{} // unit → the units that name it outside a bubble
	for _, dc := range decls {
		b := scan(dc, wrappers)
		units = append(units, b.locals...)
		timePkg := dc.file.timePkg
		shadowed := localNames(dc.node)
		ast.PreorderStack(dc.node, nil, func(n ast.Node, stack []ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if isSelector(n, timePkg, "Sleep") {
					b.addSleep(fset, n, stack, "time.Sleep")
				}
			case *ast.ExprStmt:
				// a select's case is left alone: there time.After is
				// most often a timeout
				if c, ok := parent(stack).(*ast.CommClause); ok && c.Comm == n {
					break
				}
				if isReceiveFrom(n.X, timePkg, "After") {
					b.addSleep(fset, n, stack, "<-time.After")
				}
			case *ast.Ident:
				to := b.local(n)
				if to == nil && !shadowed[n.Name] {
					to = funcs[n.Name]
				}
				from := b.runner(n, stack)
				// a unit that names itself says nothing of its clock
				if to == nil || to == dc || to == from || !isUse(n, parent(stack)) {
					break
				}
				named[to] = true
				if from != nil {
					realUses[to] = append(realUses[to], from)
				}
			}
			return true
		})
	}

	// A unit is on the real clock when nothing names it (the testing
	// package runs it, or nothing does), or when a unit on the real clock
	// names it outside a bubble. The rest run only in bubbles.
	real := map[*unit]bool{}
	for _, u := range units {
		real[u] = !named[u]
	}
	for changed := true; changed; {
		changed = false
		for _, u := range units {
			if !real[u] && slices.ContainsFunc(realUses[u], func(from *unit) bool { return real[from] }) {
				real[u], changed = true, true
			}
		}
	}

	var found []sleep
	for _, u := range units {
		if real[u] {
			found = append(found, u.sleeps...)
		}
	}
	return found
}

// bubbleParam returns the index of the parameter that the function dc
// hands to synctest.Test to run, and -1 if it hands none.
func bubbleParam(dc *unit) int {
	var params []string
	for _, field := range dc.node.(*ast.FuncDecl).Type.Params.List {
		for _, name := range field.Names {
			params = append(params, name.Name)
		}
	}
	index := -1
	ast.Inspect(dc.node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isSelector(call.Fun, dc.file.synctestPkg, "Test") && len(call.Args) == 2 {
			if id, ok := call.Args[1].(*ast.Ident); ok && slices.Contains(params, id.Name) {
				index = slices.Index(params, id.Name)
			}
		}
		return true
	})
	return index
}

// body is what a top-level declaration shows of where its code runs.
type body struct {
	decl *unit
	// the expressions a bubble runs: what synctest.Test is handed, and
	// what a wrapper hands on to it
	bubbles map[ast.Node]bool
	// the function literals given a local name, in source order
	locals []*unit
}

func scan(dc *unit, wrappers map[string]int) *body {
	b := &body{decl: dc, bubbles: map[ast.Node]bool{}}
	bind := func(name, value ast.Expr) {
		id, isName := name.(*ast.Ident)
		lit, isFunc := value.(*ast.FuncLit)
		if isName && isFunc && id.Name != "_" {
			b.locals = append(b.locals, &unit{name: dc.name, local: id.Name, node: lit, file: dc.file})
		}
	}
	ast.Inspect(dc.node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if isSelector(n.Fun, dc.file.synctestPkg, "Test") && len(n.Args) == 2 {
				b.bubbles[n.Args[1]] = true
			}
			if id, ok := n.Fun.(*ast.Ident); ok {
				if i, ok := wrappers[id.Name]; ok && i < len(n.Args) {
					b.bubbles[n.Args[i]] = true
				}
			}
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i, name := range n.Lhs {
					bind(name, n.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			if n != dc.node && len(n.Names) == len(n.Values) {
				for i, name := range n.Names {
					bind(name, n.Values[i])
				}
			}
		}
		return true
	})
	return b
}

// local returns the function literal that id names: the last given that
// name before id, whatever the scopes of the two. It returns nil when id
// names none.
func (b *body) local(id *ast.Ident) *unit {
	var named *unit
	for _, u := range b.locals {
		if u.local == id.Name && u.node.Pos() < id.Pos() {
			named = u
		}
	}
	return named
}

// runner returns the unit whose clock n, below stack, runs on, and nil
// when n runs in a bubble.
func (b *body) runner(n ast.Node, stack []ast.Node) *unit {
	if b.bubbles[n] {
		return nil
	}
	for i := len(stack) - 1; i >= 0; i-- {
		if b.bubbles[stack[i]] {
			return nil
		}
		lit, ok := stack[i].(*ast.FuncLit)
		if !ok {
			continue
		}
		if at := slices.IndexFunc(b.locals, func(u *unit) bool { return u.node == lit }); at >= 0 {
			return b.locals[at]
		}
		if _, ok := stack[i-1].(*ast.CallExpr); ok {
			continue // called or handed on where it is written: it runs with what holds it
		}
		if len(b.bubbles) > 0 {
			return nil // stored without a name, by a declaration that opens a bubble
		}
	}
	return b.decl
}

// addSleep records the wait n, below stack, unless it runs in a bubble or
// a comment allows it.
func (b *body) addSleep(fset *token.FileSet, n ast.Node, stack []ast.Node, what string) {
	u := b.runner(n, stack)
	if u == nil {
		return
	}
	pos := fset.Position(n.Pos())
	if allowed, note := u.file.allows.at(pos.Line); !allowed {
		u.sleeps = append(u.sleeps, sleep{file: pos.Filename, line: pos.Line, fn: u.name, what: what, note: note})
	}
}

func parent(stack []ast.Node) ast.Node {
	if len(stack) == 0 {
		return nil
	}
	return stack[len(stack)-1]
}

// localNames returns the names node declares inside itself: parameters,
// results, receivers, and variables. Within node, such a name is taken to
// mean the local thing wherever it appears.
func localNames(node ast.Node) map[string]bool {
	names := map[string]bool{}
	add := func(exprs ...ast.Expr) {
		for _, e := range exprs {
			if id, ok := e.(*ast.Ident); ok {
				names[id.Name] = true
			}
		}
	}
	addFields := func(lists ...*ast.FieldList) {
		for _, list := range lists {
			if list == nil {
				continue
			}
			for _, field := range list.List {
				for _, name := range field.Names {
					add(name)
				}
			}
		}
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			addFields(n.Recv)
		case *ast.FuncType:
			addFields(n.Params, n.Results)
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				add(n.Lhs...)
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				add(n.Key, n.Value)
			}
		case *ast.ValueSpec:
			if n != node {
				for _, name := range n.Names {
					add(name)
				}
			}
		}
		return true
	})
	return names
}

// isUse reports whether id, a child of up, can name a function: not a
// declared or assigned name, a selected field or method, a field of a
// struct type, or a key of a composite literal.
func isUse(id *ast.Ident, up ast.Node) bool {
	switch up := up.(type) {
	case *ast.FuncDecl:
		return up.Name != id
	case *ast.ValueSpec:
		return !slices.Contains(up.Names, id)
	case *ast.AssignStmt:
		return !slices.Contains(up.Lhs, ast.Expr(id))
	case *ast.SelectorExpr:
		return up.Sel != id
	case *ast.Field:
		return !slices.Contains(up.Names, id)
	case *ast.KeyValueExpr:
		return up.Key != id
	}
	return true
}

// funcName names a function as a report does: a method after its
// receiver's type.
func funcName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	recv := d.Recv.List[0].Type
	for {
		switch t := recv.(type) {
		case *ast.StarExpr:
			recv = t.X
			continue
		case *ast.IndexExpr:
			recv = t.X
			continue
		case *ast.IndexListExpr:
			recv = t.X
			continue
		case *ast.Ident:
			return t.Name + "." + d.Name.Name
		}
		return d.Name.Name
	}
}

// specName returns the first name a var, const, or type declaration gives,
// and "" for an import.
func specName(spec ast.Spec) string {
	switch spec := spec.(type) {
	case *ast.ValueSpec:
		return spec.Names[0].Name
	case *ast.TypeSpec:
		return spec.Name.Name
	}
	return ""
}

// importName returns the name f knows the package at importPath by, and ""
// when f cannot name it (not imported, or imported as _ or .).
func importName(f *ast.File, importPath string) string {
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != importPath {
			continue
		}
		switch {
		case imp.Name == nil:
			return path.Base(importPath)
		case imp.Name.Name == "_" || imp.Name.Name == ".":
			return ""
		}
		return imp.Name.Name
	}
	return ""
}

// isSelector reports whether e is pkg.name, pkg being a file's name for a
// package ("" matches nothing).
func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && pkg != "" && x.Name == pkg
}

// isReceiveFrom reports whether e is <-pkg.name(…).
func isReceiveFrom(e ast.Expr, pkg, name string) bool {
	recv, ok := e.(*ast.UnaryExpr)
	if !ok || recv.Op != token.ARROW {
		return false
	}
	call, ok := recv.X.(*ast.CallExpr)
	return ok && isSelector(call.Fun, pkg, name)
}

const allowDirective = "//sleepcheck:allow"

// allows holds the reasons of a file's //sleepcheck:allow comments, by the
// lines they speak for.
type allows map[int]string

func allowComments(fset *token.FileSet, f *ast.File, src []byte) allows {
	a := allows{}
	for _, group := range f.Comments {
		for _, c := range group.List {
			rest, ok := strings.CutPrefix(c.Text, allowDirective)
			if !ok || (rest != "" && rest[0] != ' ' && rest[0] != '\t') {
				continue
			}
			pos := fset.Position(c.Pos())
			reason := strings.TrimSpace(rest)
			before := src[:pos.Offset]
			before = before[bytes.LastIndexByte(before, '\n')+1:]
			if len(bytes.TrimSpace(before)) == 0 {
				// With its line to itself, it speaks for the next, unless
				// that line ends in one of its own, which is read later.
				a[pos.Line+1] = reason
			}
			a[pos.Line] = reason
		}
	}
	return a
}

// at reports whether a comment allows a sleep on line, and otherwise what
// is wrong with the comment that would have.
func (a allows) at(line int) (allowed bool, note string) {
	reason, ok := a[line]
	switch {
	case !ok:
		return false, ""
	case reason == "":
		return false, "its " + allowDirective + " gives no reason"
	}
	return true, ""
}
