// Package panics keeps a panic in a goroutine from ending the process, which a
// panic does when its own goroutine does not recover it.
//
// A function that starts goroutines and waits for them raises their panic in
// its own, where its caller can recover it, as the server does for each request
// (Catcher). Work that several callers share, and that outlives them, has
// nobody to raise it in, and fails with an error instead (Contain). So does
// what a background loop calls, which logs its failures itself (Catch).
package panics

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"

	"github.com/steviebps/realm/helper/logging"
)

// caught is a panic that was recovered.
type caught struct {
	value any
	stack []byte
}

// recovered returns v, which recover returned, with the stack it left: call it
// from the deferred function that recovered. One that Repanic raised keeps the
// stack of where it began.
func recovered(v any) *caught {
	if c, ok := v.(*caught); ok {
		return c
	}
	return &caught{value: v, stack: debug.Stack()}
}

// Error returns the stack too, so that a crash the panic is raised again in
// says where it began.
func (c *caught) Error() string { return fmt.Sprintf("%v\n\n%s", c.value, c.stack) }

// Log logs the panic v, which recover returned, as an error with msg: its value,
// and the stack it left, which is where it began for one that a Catcher raised.
// Call it from the deferred function that recovered.
func Log(ctx context.Context, v any, msg string) {
	c := recovered(v)
	logging.Ctx(ctx).ErrorCtx(ctx).Str("panic", fmt.Sprint(c.value)).Str("stack", string(c.stack)).Msg(msg)
}

// Contain recovers a panic of the function that defers it, which must defer
// Contain itself, logs it (see Log), and sets *err to an error that says its
// value and not its stack. It leaves *err alone when there is no panic.
func Contain(ctx context.Context, err *error) {
	if v := recover(); v != nil {
		c := recovered(v)
		Log(ctx, c, "recovered a panic")
		*err = fmt.Errorf("panic: %v", c.value)
	}
}

// Catch recovers a panic of the function that defers it, which must defer Catch
// itself, and sets *err to an error that says the panic's value and the stack it
// left. It leaves *err alone when there is no panic.
func Catch(err *error) {
	if v := recover(); v != nil {
		*err = recovered(v)
	}
}

// Catcher holds the first panic its Catch recovers. The zero value is ready to
// use, and Catch may be called concurrently.
type Catcher struct {
	once  sync.Once
	first *caught
}

// Catch does what the function Catch does, and keeps the panic for Repanic.
func (c *Catcher) Catch(err *error) {
	if v := recover(); v != nil {
		p := recovered(v)
		*err = p
		c.once.Do(func() { c.first = p })
	}
}

// Repanic panics with the error of the first panic caught, and does nothing
// when there was none. Every function that defers Catch must have returned.
func (c *Catcher) Repanic() {
	if c.first != nil {
		panic(c.first)
	}
}
