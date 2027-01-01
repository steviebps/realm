package panics

import (
	"errors"
	"strings"
	"testing"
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
