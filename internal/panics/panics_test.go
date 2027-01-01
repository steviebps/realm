package panics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steviebps/realm/helper/logging"
)

// run returns what f does, or what c catches of it.
func run(c *Catcher, f func() error) (err error) {
	defer c.Catch(&err)
	return f()
}

func TestCatcher(t *testing.T) {
	failed := errors.New("failed")
	fails := func() error { return failed }
	boom := func() error { panic("boom") }
	bang := func() error { panic("bang") }
	tests := []struct {
		name string
		run  []func() error
		want string // what Repanic's panic says, or "" for none
	}{
		{"nothing ran", nil, ""},
		{"an error is not a panic", []func() error{fails}, ""},
		{"a panic after an error", []func() error{fails, boom}, "boom"},
		{"the first of two panics", []func() error{boom, bang}, "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c Catcher
			for _, f := range tt.run {
				if err := run(&c, f); err == nil {
					t.Error("err = nil, want an error")
				}
			}
			defer func() {
				err, _ := recover().(error)
				switch {
				case tt.want == "" && err != nil:
					t.Errorf("Repanic raised %v, want nothing", err)
				case tt.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.want) || !strings.Contains(err.Error(), "panics_test.go")):
					t.Errorf("Repanic raised %v, want %q with the stack it left", err, tt.want)
				}
			}()
			c.Repanic()
		})
	}

	var c Catcher
	if err := run(&c, fails); err != failed {
		t.Errorf("err = %v, want the function's own error", err)
	}
	if err := run(&c, func() error { return nil }); err != nil {
		t.Errorf("err = %v, want nil", err)
	}
}

func TestCatch(t *testing.T) {
	catch := func(f func() error) (err error) {
		defer Catch(&err)
		return f()
	}
	failed := errors.New("failed")
	for _, want := range []error{nil, failed} {
		if err := catch(func() error { return want }); err != want {
			t.Errorf("err = %v, want %v", err, want)
		}
	}
	err := catch(func() error { panic("boom") })
	if got := fmt.Sprint(err); !strings.HasPrefix(got, "boom\n") || !strings.Contains(got, "TestCatch.func") {
		t.Errorf("err = %v, want the panic's value and the stack it left", err)
	}
}

// TestCatcherKeepsWhereAPanicBegan checks that what Repanic raises is the panic
// as it began, even when another Catcher raised it on the way.
func TestCatcherKeepsWhereAPanicBegan(t *testing.T) {
	var inner, outer Catcher
	_ = run(&outer, func() error {
		_ = run(&inner, func() error { panic("boom") })
		inner.Repanic()
		return nil
	})
	defer func() {
		if v := recover(); v == nil || v != inner.first {
			t.Errorf("Repanic raised %v, want the first Catcher's panic as it is", v)
		}
	}()
	outer.Repanic()
}

func TestContain(t *testing.T) {
	contain := func(ctx context.Context, f func() error) (err error) {
		defer Contain(ctx, &err)
		return f()
	}
	var logs bytes.Buffer
	ctx := logging.New(&logs).WithContext(t.Context())
	failed := errors.New("failed")
	for _, want := range []error{nil, failed} {
		if err := contain(ctx, func() error { return want }); err != want || logs.Len() != 0 {
			t.Errorf("err = %v with %q logged, want %v and nothing logged", err, &logs, want)
		}
	}

	boom := func() error { panic("boom") }
	tests := []struct {
		name string
		f    func() error
	}{
		{"a panic", boom},
		{"a panic raised again", func() error {
			var c Catcher
			_ = run(&c, boom)
			c.Repanic()
			return nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs.Reset()
			if err := contain(ctx, tt.f); fmt.Sprint(err) != "panic: boom" {
				t.Errorf("err = %v, want the panic's value alone", err)
			}
			var line struct{ Level, Panic, Stack string }
			if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
				t.Fatalf("logged %q, want one line: %v", &logs, err)
			}
			if line.Level != "error" || line.Panic != "boom" || !strings.Contains(line.Stack, "TestContain") {
				t.Errorf("logged %+v, want the panic's value and the stack it left", line)
			}
		})
	}
}
