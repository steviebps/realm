package realm

import (
	"maps"
	"slices"
	"sort"
	"sync/atomic"
	"time"
)

// Evaluator evaluates one chamber for many contexts. It serves each what
// [Chamber.Evaluate] does, but keeps what its caller makes of each value (its
// JSON, say), so that contexts served the same value share it. It may be used
// by many goroutines at once.
type Evaluator[T any] struct {
	// flags are the chamber's in order of key, without those that Evaluate
	// omits.
	flags []evaluatorFlag[T]
	// bounds are when the chamber's schedules start and end, in order.
	bounds []time.Time
	of     func(key string, f EvaluatedFlag) T
}

type evaluatorFlag[T any] struct {
	key  string
	flag *Flag
	// made holds what was made of the values of the default, then of each
	// targeting rule, so that rule's (resolve's index) is at rule+1. Each is
	// nil until the rule first serves a context.
	made []atomic.Pointer[T]
}

// NewEvaluator returns an evaluator of c, which must not change afterwards.
// It calls of the first time each rule of a flag, or its default, serves a
// context, with the flag's key and what it serves. Contexts evaluated at once
// may call it for the same value.
func NewEvaluator[T any](c *Chamber, of func(key string, f EvaluatedFlag) T) *Evaluator[T] {
	e := &Evaluator[T]{of: of, bounds: slices.SortedFunc(scheduleBounds(c.Rules), time.Time.Compare)}
	for _, key := range slices.Sorted(maps.Keys(c.Rules)) {
		if f := c.Rules[key]; f.evaluates() {
			e.flags = append(e.flags, evaluatorFlag[T]{key: key, flag: f, made: make([]atomic.Pointer[T], 1+len(f.Targeting))})
		}
	}
	return e
}

// Append appends what was made of the value that each flag serves ec, in
// order of key, and returns the extended slice, with the time that
// [Chamber.Evaluate] returns. It allocates nothing when dst has room and
// each value has been served before.
func (e *Evaluator[T]) Append(dst []*T, ec EvaluationContext) ([]*T, time.Time) {
	if ec.at.IsZero() {
		ec.at = time.Now()
	}
	for i := range e.flags {
		f := &e.flags[i]
		_, rule := f.flag.resolve(f.key, ec)
		v := f.made[rule+1].Load()
		if v == nil {
			made := e.of(f.key, f.flag.evaluated(rule))
			v = &made
			f.made[rule+1].Store(v)
		}
		dst = append(dst, v)
	}
	next := sort.Search(len(e.bounds), func(i int) bool { return e.bounds[i].After(ec.at) })
	if next == len(e.bounds) {
		return dst, time.Time{}
	}
	return dst, e.bounds[next]
}
