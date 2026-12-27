package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDirSleeps(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  []sleep
	}{
		{
			name: "a sleep in a test on the real clock",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"time"
)

func TestA(t *testing.T) {
	go work()
	time.Sleep(50 * time.Millisecond)
}
`},
			want: []sleep{{file: "a_test.go", line: 10, fn: "TestA", what: "time.Sleep"}},
		},
		{
			name: "a sleep in a bubble",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestA(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Hour)
	})
}
`},
		},
		{
			// the cases of a table run inside the bubble their test opens
			name: "a sleep in a closure of a test that opens a bubble",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestA(t *testing.T) {
	for _, tt := range []struct{ run func() }{
		{func() { time.Sleep(time.Minute) }},
	} {
		synctest.Test(t, func(t *testing.T) { tt.run() })
	}
}
`},
		},
		{
			name: "helpers reached only from bubbles",
			files: map[string]string{
				"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
)

func TestA(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { runCase(t) })
}

func TestB(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(settle)
	})
}
`,
				"helpers_test.go": `package a

import (
	"testing"
	"time"
)

func runCase(t *testing.T) {
	time.Sleep(time.Second)
	settle()
}

func settle() { time.Sleep(time.Millisecond) }
`,
			},
		},
		{
			name: "a helper also reached from the real clock",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestA(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { settle() })
}

func TestB(t *testing.T) { settle() }

func settle() { time.Sleep(time.Millisecond) }
`},
			want: []sleep{{file: "a_test.go", line: 15, fn: "settle", what: "time.Sleep"}},
		},
		{
			name: "a helper nothing names",
			files: map[string]string{"a_test.go": `package a

import "time"

func unused() { time.Sleep(time.Millisecond) }
`},
			want: []sleep{{file: "a_test.go", line: 5, fn: "unused", what: "time.Sleep"}},
		},
		{
			name: "helpers that call themselves and each other, reached only from a bubble",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestA(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { retry(3); ping(3) })
}

func retry(n int) {
	time.Sleep(time.Second)
	if n > 0 {
		retry(n - 1)
	}
}

func ping(n int) { time.Sleep(time.Second); pong(n) }
func pong(n int) {
	if n > 0 {
		ping(n - 1)
	}
}
`},
		},
		{
			name: "a helper that calls itself, reached from the real clock",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"time"
)

func TestA(t *testing.T) { retry(3) }

func retry(n int) {
	time.Sleep(time.Second)
	if n > 0 {
		retry(n - 1)
	}
}
`},
			want: []sleep{{file: "a_test.go", line: 11, fn: "retry", what: "time.Sleep"}},
		},
		{
			name: "outside the bubble of a test that opens one",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestA(t *testing.T) {
	go func() { time.Sleep(time.Millisecond) }()
	time.Sleep(50 * time.Millisecond)
	settle()
	t.Run("on the real clock", func(t *testing.T) {
		time.Sleep(time.Second)
	})
	t.Run("in a bubble", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { time.Sleep(time.Hour) })
	})
}

func settle() { time.Sleep(time.Millisecond) }
`},
			want: []sleep{
				{file: "a_test.go", line: 10, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 11, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 14, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 21, fn: "settle", what: "time.Sleep"},
			},
		},
		{
			name: "closures of a subtest that opens no bubble, beside one that does",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestA(t *testing.T) {
	t.Run("on the real clock", func(t *testing.T) {
		poll(func() { time.Sleep(time.Second) })
		wait := func() { time.Sleep(time.Second) }
		wait()
	})
	t.Cleanup(func() { time.Sleep(time.Second) })
	t.Run("in a bubble", func(t *testing.T) {
		wait := func() { time.Sleep(time.Second) }
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() { time.Sleep(time.Second) })
			wait()
		})
	})
}

func poll(func()) {}
`},
			want: []sleep{
				{file: "a_test.go", line: 11, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 12, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 15, fn: "TestA", what: "time.Sleep"},
			},
		},
		{
			name: "local functions run where they are named",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestA(t *testing.T) {
	wait := func() { time.Sleep(time.Second) }
	wait()
	poll(func() { time.Sleep(time.Second) })
	pause := func() { time.Sleep(time.Second) }
	var settle = func() { pause() }
	var again func()
	again = func() { again(); time.Sleep(time.Second) }
	synctest.Test(t, func(t *testing.T) {
		settle()
		again()
		wait := func() { time.Sleep(time.Second) }
		poll(wait)
	})
	pause = func() { time.Sleep(time.Second) }
	pause()
}

func TestB(t *testing.T) {
	t.Run("a bubble", func(t *testing.T) {
		wait := func() { time.Sleep(time.Second) }
		wait()
		synctest.Test(t, func(t *testing.T) {})
	})
}

func poll(func()) {}
`},
			want: []sleep{
				{file: "a_test.go", line: 10, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 12, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 23, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 29, fn: "TestB", what: "time.Sleep"},
			},
		},
		{
			name: "a helper that opens a bubble of its own",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func bubble(t *testing.T) { synctest.Test(t, func(t *testing.T) {}) }

func TestA(t *testing.T) {
	bubble(t)
	poll(func() { time.Sleep(time.Second) })
}

func poll(func()) {}
`},
			want: []sleep{{file: "a_test.go", line: 13, fn: "TestA", what: "time.Sleep"}},
		},
		{
			name: "a bubble opened through a function that hands its parameter on",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func bubble(t *testing.T, name string, f func(*testing.T)) {
	t.Run(name, func(t *testing.T) { synctest.Test(t, f) })
}

func TestA(t *testing.T) {
	bubble(t, "sleeps", func(t *testing.T) {
		time.Sleep(time.Hour)
		settle()
	})
	bubble(t, "named", testB)
}

func testB(t *testing.T) { time.Sleep(time.Hour) }

func settle() { time.Sleep(time.Millisecond) }
`},
		},
		{
			// a field, a key, a parameter, or a variable named as a helper
			// is not a use of the helper
			name: "other things named as a helper",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

type step struct{ settle func() }

func TestA(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { settle(); (step{settle: nil}).settle() })
}

func TestB(t *testing.T) {
	wait := time.Second
	_ = wait
	apply(func(settle int) int { return settle })
}

func apply(func(int) int) {}

func settle() { time.Sleep(time.Millisecond) }

func wait() { time.Sleep(time.Millisecond) }
`},
			want: []sleep{{file: "a_test.go", line: 25, fn: "wait", what: "time.Sleep"}},
		},
		{
			name: "other spellings of a sleep",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestA(t *testing.T) {
	pause := time.Sleep
	pause(time.Second)
	<-time.After(time.Second)
	select {
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	case <-done:
		<-time.After(time.Second)
	}
}

func TestB(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { <-time.After(time.Hour) })
}
`},
			want: []sleep{
				{file: "a_test.go", line: 10, fn: "TestA", what: "time.Sleep"},
				{file: "a_test.go", line: 12, fn: "TestA", what: "<-time.After"},
				{file: "a_test.go", line: 17, fn: "TestA", what: "<-time.After"},
			},
		},
		{
			// which methods a bubble reaches cannot be read from the syntax
			name: "methods and package-level closures",
			files: map[string]string{"a_test.go": `package a

import "time"

type fake struct{ delay time.Duration }

func (f *fake) Get() { time.Sleep(f.delay) }

func (f fake) Put() { time.Sleep(f.delay) }

var slow = func() { time.Sleep(time.Second) }
`},
			want: []sleep{
				{file: "a_test.go", line: 7, fn: "fake.Get", what: "time.Sleep"},
				{file: "a_test.go", line: 9, fn: "fake.Put", what: "time.Sleep"},
				{file: "a_test.go", line: 11, fn: "slow", what: "time.Sleep"},
			},
		},
		{
			name: "allowed with a reason, on the line or the one above",
			files: map[string]string{"a_test.go": `package a

import "time"

type fake struct{ delay time.Duration }

func (f *fake) Get() {
	time.Sleep(f.delay) //sleepcheck:allow a slow backend
}

func (f *fake) Put() {
	//sleepcheck:allow a slow backend
	time.Sleep(f.delay)
}
`},
		},
		{
			name: "allowed without a reason, too far above, or by the line above's own comment",
			files: map[string]string{"a_test.go": `package a

import "time"

func a() {
	time.Sleep(time.Second) //sleepcheck:allow
}

func b() {
	//sleepcheck:allow a slow backend

	time.Sleep(time.Second)
}

func c() {
	time.Sleep(time.Second) //sleepcheck:allow a slow backend
	time.Sleep(time.Second)
}
`},
			want: []sleep{
				{file: "a_test.go", line: 6, fn: "a", what: "time.Sleep", note: "its //sleepcheck:allow gives no reason"},
				{file: "a_test.go", line: 12, fn: "b", what: "time.Sleep"},
				{file: "a_test.go", line: 17, fn: "c", what: "time.Sleep"},
			},
		},
		{
			name: "the time package under another name, and other Sleeps",
			files: map[string]string{"a_test.go": `package a

import (
	"testing"
	stdtime "time"
)

type clock struct{}

func (clock) Sleep(stdtime.Duration) {}

func TestA(t *testing.T) {
	var time clock
	time.Sleep(stdtime.Second)
	stdtime.Sleep(stdtime.Second)
}
`},
			want: []sleep{{file: "a_test.go", line: 15, fn: "TestA", what: "time.Sleep"}},
		},
		{
			// same-named helpers of the two packages a directory's tests
			// can hold are different functions
			name: "an external test package beside the internal one",
			files: map[string]string{
				"in_test.go": `package a

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { settle() })
}

func settle() { time.Sleep(time.Millisecond) }
`,
				"out_test.go": `package a_test

import (
	"testing"
	"time"
)

func TestOut(t *testing.T) { settle() }

func settle() { time.Sleep(time.Millisecond) }
`,
			},
			want: []sleep{{file: "out_test.go", line: 10, fn: "settle", what: "time.Sleep"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srcs := map[string][]byte{}
			for name, src := range tt.files {
				srcs[name] = []byte(src)
			}
			got, err := dirSleeps("", srcs)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("sleeps:\n got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestDirSleepsRefusesUnparsedFile(t *testing.T) {
	if _, err := dirSleeps("", map[string][]byte{"a_test.go": []byte("package")}); err == nil {
		t.Error("no error for a file that does not parse")
	}
}

const sleepsOnRealClock = `package x

import (
	"testing"
	"time"
)

func TestX(t *testing.T) {
	time.Sleep(time.Millisecond)
}
`

func TestFindSleepsWalksTestFilesOnly(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{
		"x_test.go",
		"deep/er/x_test.go",
		"x.go",
		"node_modules/dep/x_test.go",
		"vendor/dep/x_test.go",
		"testdata/x_test.go",
		".cache/x_test.go",
		"_skipped/x_test.go",
	} {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(sleepsOnRealClock), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := findSleeps(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []sleep{
		{file: "deep/er/x_test.go", line: 9, fn: "TestX", what: "time.Sleep"},
		{file: "x_test.go", line: 9, fn: "TestX", what: "time.Sleep"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sleeps:\n got %+v\nwant %+v", got, want)
	}
}

func TestRun(t *testing.T) {
	root := t.TempDir()
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "x_test.go"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check := func() (string, int) {
		var out strings.Builder
		code := run(&out, root)
		return out.String(), code
	}

	write(sleepsOnRealClock)
	out, code := check()
	if code != 1 || !strings.Contains(out, "x_test.go:9: TestX waits on the real clock: time.Sleep outside a synctest bubble\n") || !strings.Contains(out, "synctest.Wait") {
		t.Errorf("a sleep: exit %d, output:\n%s", code, out)
	}

	write(strings.Replace(sleepsOnRealClock, "(time.Millisecond)", "(time.Millisecond) //sleepcheck:allow", 1))
	out, code = check()
	if code != 1 || !strings.Contains(out, "bubble (its //sleepcheck:allow gives no reason)\n") {
		t.Errorf("a sleep allowed without a reason: exit %d, output:\n%s", code, out)
	}

	write(strings.Replace(sleepsOnRealClock, "(time.Millisecond)", "(time.Millisecond) //sleepcheck:allow a slow backend", 1))
	if out, code := check(); code != 0 || out != "" {
		t.Errorf("an allowed sleep: exit %d, output:\n%s", code, out)
	}

	write("package")
	if out, code := check(); code != 2 || !strings.Contains(out, "x_test.go") {
		t.Errorf("a file that does not parse: exit %d, output:\n%s", code, out)
	}
}
