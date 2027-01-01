// Package panics carries a panic out of the goroutines a function starts and
// into the function's own, where its caller can recover it, as the server does
// for each request. A goroutine's panic that the goroutine does not recover
// ends the process.
package panics

import (
	"fmt"
	"runtime/debug"
	"sync"
)

// Catcher holds the first panic its Catch recovers. The zero value is ready to
// use, and Catch may be called concurrently.
type Catcher struct {
	once  sync.Once
	first error
}

// Catch recovers a panic of the function that defers it, which must defer Catch
// itself, and sets *err to an error that says the panic's value and the stack it
// left. It leaves *err alone when there is no panic.
func (c *Catcher) Catch(err *error) {
	if v := recover(); v != nil {
		caught := fmt.Errorf("%v\n\n%s", v, debug.Stack())
		*err = caught
		c.once.Do(func() { c.first = caught })
	}
}

// Repanic panics with the error of the first panic caught, and does nothing
// when there was none. Every function that defers Catch must have returned.
func (c *Catcher) Repanic() {
	if c.first != nil {
		panic(c.first)
	}
}
