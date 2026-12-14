package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestChangedLines(t *testing.T) {
	tests := []struct {
		name string
		diff string
		want map[string][]lineRange
	}{
		{
			name: "edited, added, and removed lines",
			diff: `diff --git a/x/x_test.go b/x/x_test.go
index 1111111..2222222 100644
--- a/x/x_test.go
+++ b/x/x_test.go
@@ -3 +3 @@ func TestA(t *testing.T) {
-	t.Log("old")
+	t.Log("new")
@@ -10,0 +11,3 @@ func TestA(t *testing.T) {
+a
+b
+c
@@ -20,2 +22,0 @@ func TestB(t *testing.T) {
-gone
-gone
`,
			want: map[string][]lineRange{"x/x_test.go": {{3, 3}, {11, 13}, {22, 23}}},
		},
		{
			name: "a new file",
			diff: `diff --git a/y_test.go b/y_test.go
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/y_test.go
@@ -0,0 +1,4 @@
+package y
+
+func TestY(t *testing.T) {
+}
`,
			want: map[string][]lineRange{"y_test.go": {{1, 4}}},
		},
		{
			// an added line that starts "++ " reads "+++ " in the diff
			name: "a hunk line that looks like a header",
			diff: `diff --git a/z_test.go b/z_test.go
index 4444444..5555555 100644
--- a/z_test.go
+++ b/z_test.go
@@ -1,0 +2 @@
+++ not a file
@@ -5,0 +7 @@
+x
`,
			want: map[string][]lineRange{"z_test.go": {{2, 2}, {7, 7}}},
		},
		{
			name: "no change",
			diff: "",
			want: map[string][]lineRange{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := changedLines(tt.diff); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("changedLines = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEditedTests(t *testing.T) {
	const src = `package x

import "testing"

func TestA(t *testing.T) {
	t.Log("a")
}

func TestB(t *testing.T) {
	helper()
}

func helper() {}

func TestMain(m *testing.M) {
	m.Run()
}

func Testable(t *testing.T) {}

type suite struct{}

func (suite) TestMethod(t *testing.T) {}

func Test_underscore(t *testing.T) {}
`
	tests := []struct {
		name    string
		touched []lineRange
		want    []string
	}{
		{"a line in a test", []lineRange{{6, 6}}, []string{"TestA"}},
		{"a test's func line", []lineRange{{9, 9}}, []string{"TestB"}},
		{"a test's closing brace", []lineRange{{7, 7}}, []string{"TestA"}},
		{"two tests at once", []lineRange{{6, 10}}, []string{"TestA", "TestB"}},
		{"a blank line between tests", []lineRange{{8, 8}}, nil},
		{"a helper", []lineRange{{13, 13}}, nil},
		{"TestMain", []lineRange{{16, 16}}, nil},
		{"a lowercase letter after Test", []lineRange{{19, 19}}, nil},
		{"a method", []lineRange{{23, 23}}, nil},
		{"an underscore after Test", []lineRange{{25, 25}}, []string{"Test_underscore"}},
		{"the whole file", []lineRange{{1, 1 << 30}}, []string{"TestA", "TestB", "Test_underscore"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := editedTests("x_test.go", []byte(src), tt.touched)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("editedTests = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestChangedTests runs the command's git steps against a repository in a
// temporary directory: a base, a commit added to the base line after the
// branch point, and a change of committed and untracked files.
func TestChangedTests(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	// the machine's git config (signing, diff prefixes, line endings) stays
	// out: an empty global config, and no system config
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "realm")
	t.Setenv("GIT_AUTHOR_EMAIL", "realm@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "realm")
	t.Setenv("GIT_COMMITTER_EMAIL", "realm@example.com")
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		t.Helper()
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		run("add", "-A")
		run("commit", "-q", "-m", message)
		return run("rev-parse", "HEAD")
	}
	const aBase = `package a

import "testing"

func TestKept(t *testing.T) {
	t.Log("kept")
}

func TestEdited(t *testing.T) {
	t.Log("before")
}
`
	const bBase = `package b

import "testing"

func TestMovedOnBase(t *testing.T) {
	t.Log(helper())
}

func helper() int { return 1 }
`

	run("init", "-q")
	write("a/a_test.go", aBase)
	write("b/b_test.go", bBase)
	write("root_test.go", "package root\n\nimport \"testing\"\n\nfunc TestRoot(t *testing.T) {}\n")
	branchPoint := commit("base")

	// the base line moves on: none of this is the change's
	write("b/b_test.go", strings.Replace(bBase, `t.Log(helper())`, `t.Log(helper(), "base")`, 1))
	base := commit("base moves on")
	run("checkout", "-q", branchPoint)

	write("a/a_test.go", strings.Replace(aBase, `"before"`, `"after"`, 1)+
		"\nfunc TestAdded(t *testing.T) {}\n")
	write("a/a.go", "package a\n") // not a test file
	write("b/b_test.go", strings.Replace(bBase, "return 1", "return 2", 1))
	write("c/c_test.go", "package c\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) {}\n")
	write("root_test.go", "package root\n\nimport \"testing\"\n\nfunc TestRoot(t *testing.T) { t.Log() }\n")
	commit("change")
	write("d/d_test.go", "package d\n\nimport \"testing\"\n\nfunc TestUntracked(t *testing.T) {}\n")

	got, err := changedTests(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		". ^(TestRoot)$",
		"./a ^(TestAdded|TestEdited)$",
		"./c ^(TestNew)$",
		"./d ^(TestUntracked)$",
	}
	if !slices.Equal(got, want) {
		t.Errorf("changedTests =\n  %q\nwant\n  %q", got, want)
	}
}
