// Command changedtests prints the Go tests a change adds or edits, one line
// per package: the package, then a go test -run pattern that matches just
// those tests. CI's stress job runs each line with -race -count=20
// -shuffle=on on every OS; locally, hand a line to make stress:
//
//	go run ./scripts/changedtests -base origin/master
//	make stress PKG=./pkg/storage RUN='^(TestA|TestB)$'
//
// The change is the working tree (untracked test files included) against
// the merge base of -base and HEAD. A test counts as edited when the change
// adds, alters, or removes a line from its func keyword to its closing
// brace. Helpers, case tables declared outside a test, and TestMain are
// not tests: editing only those selects nothing.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func main() {
	base := flag.String("base", "origin/master", "the commit the change is measured against (from its merge base with HEAD)")
	flag.Parse()
	lines, err := changedTests(".", *base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "changedtests:", err)
		os.Exit(1)
	}
	for _, l := range lines {
		fmt.Println(l)
	}
}

// changedTests returns a line for each package in the repository holding
// dir with tests the change since base adds or edits: "<package> <pattern>",
// the package relative to the repository's top.
func changedTests(dir, base string) ([]string, error) {
	// git names files from the top of the repository only when run there
	top, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	dir = strings.TrimSpace(top)
	mergeBase, err := git(dir, "merge-base", base, "HEAD")
	if err != nil {
		return nil, err
	}
	// the prefixes are set because diff.noprefix and diff.mnemonicPrefix
	// would change them
	diff, err := git(dir, "diff", "--unified=0", "--no-renames", "--no-color", "--no-ext-diff",
		"--src-prefix=a/", "--dst-prefix=b/", "--diff-filter=AM", strings.TrimSpace(mergeBase), "--", "*_test.go")
	if err != nil {
		return nil, err
	}
	touched := changedLines(diff)
	untracked, err := git(dir, "ls-files", "--others", "--exclude-standard", "--", "*_test.go")
	if err != nil {
		return nil, err
	}
	for file := range strings.Lines(untracked) {
		if file = strings.TrimRight(file, "\r\n"); file != "" {
			touched[file] = []lineRange{{1, 1 << 30}}
		}
	}

	tests := map[string][]string{} // package → tests
	for _, file := range slices.Sorted(maps.Keys(touched)) {
		src, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
		if err != nil {
			return nil, err
		}
		names, err := editedTests(file, src, touched[file])
		if err != nil {
			return nil, err
		}
		if len(names) == 0 {
			continue
		}
		pkg := path.Dir(file)
		if pkg != "." {
			pkg = "./" + pkg
		}
		tests[pkg] = append(tests[pkg], names...)
	}
	var lines []string
	for _, pkg := range slices.Sorted(maps.Keys(tests)) {
		names := tests[pkg]
		slices.Sort(names)
		lines = append(lines, pkg+" ^("+strings.Join(names, "|")+")$")
	}
	return lines, nil
}

// git runs git in dir and returns what it printed.
func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.quotePath=false"}, args...)...)
	cmd.Dir = dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out), nil
}

// lineRange is the lines first to last, inclusive, of a file.
type lineRange struct{ first, last int }

// changedLines reads git diff --unified=0 and returns, for each file it
// names, the lines of the file's new version the diff touches. A hunk that
// only removes lines touches the lines on either side of the removal.
func changedLines(diff string) map[string][]lineRange {
	touched := map[string][]lineRange{}
	var file string
	header := false // in a file's header, before its first hunk
	for line := range strings.Lines(diff) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			file, header = "", true
		case header && strings.HasPrefix(line, "+++ "):
			if name := strings.TrimPrefix(line, "+++ "); name != "/dev/null" {
				file = strings.TrimPrefix(name, "b/")
			}
		case strings.HasPrefix(line, "@@ "):
			// a removed or added line starts with - or +, so this is a
			// hunk's header: @@ -a[,b] +c[,d] @@
			header = false
			if r, ok := hunkLines(line); ok && file != "" {
				touched[file] = append(touched[file], r)
			}
		}
	}
	return touched
}

// hunkLines returns the lines of the new version a hunk header names.
func hunkLines(header string) (lineRange, bool) {
	fields := strings.Fields(header)
	if len(fields) < 3 || !strings.HasPrefix(fields[2], "+") {
		return lineRange{}, false
	}
	start, count, hasCount := strings.Cut(fields[2][1:], ",")
	first, err := strconv.Atoi(start)
	if err != nil {
		return lineRange{}, false
	}
	n := 1
	if hasCount {
		if n, err = strconv.Atoi(count); err != nil {
			return lineRange{}, false
		}
	}
	if n == 0 {
		return lineRange{first, first + 1}, true
	}
	return lineRange{first, first + n - 1}, true
}

// editedTests returns the tests in src, the file named name, whose lines
// overlap touched.
func editedTests(name string, src []byte, touched []lineRange) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !isTest(fn.Name.Name) {
			continue
		}
		first, last := fset.Position(fn.Pos()).Line, fset.Position(fn.End()).Line
		if slices.ContainsFunc(touched, func(r lineRange) bool { return r.first <= last && first <= r.last }) {
			names = append(names, fn.Name.Name)
		}
	}
	return names, nil
}

// isTest reports whether go test runs a function of this name as a test:
// Test, then nothing or anything but a lowercase letter. TestMain is not one.
func isTest(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok || name == "TestMain" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(r)
}
