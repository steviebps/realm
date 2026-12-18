package realm

import (
	"strings"
	"sync"
	"sync/atomic"

	"github.com/steviebps/realm/internal/evaluations"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// DefaultRuleName is the rule realm.flag.evaluations reports when a flag
// serves its default value: no targeting rule applied, or its targeting is
// turned off.
const DefaultRuleName = "default"

// ruleNameAt names the targeting rule at index rule of Targeting, as
// realm.flag.evaluations reports it: its id, or its position ("#2") when it
// has none; -1 (resolve's for the default) names the default.
func (f *Flag) ruleNameAt(rule int) string {
	if rule < 0 {
		return DefaultRuleName
	}
	return ruleName(f.Targeting[rule].ID, rule)
}

// valueAt returns the value the targeting rule at index rule serves, or the
// default's when rule is -1.
func (f *Flag) valueAt(rule int) any {
	if rule < 0 {
		return f.Value
	}
	return f.Targeting[rule].Value
}

// attributeName maps a flag key to the name its span attributes end in, so
// that no monitoring tool reads a dot as nesting or needs a name quoted.
func attributeName(key string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' {
			return r
		}
		return '_'
	}, key)
}

// spanAttributes returns the attributes a span gets when each rule of f,
// held at key, serves it (docs/design/monitoring.md), indexed as
// flagRecord.series is: the rule's name, and for a boolean or number flag,
// the value.
func spanAttributes(key string, f *Flag) [][]attribute.KeyValue {
	name := attributeName(key)
	ruleKey, valueKey := attribute.Key("realm.rule."+name), attribute.Key("realm.flag."+name)
	rules := make([][]attribute.KeyValue, len(f.Targeting)+1)
	// one array behind every rule's attributes, each capped so none grows
	// into the next
	all := make([]attribute.KeyValue, 0, 2*len(rules))
	for i := range rules {
		start := len(all)
		all = append(all, ruleKey.String(f.ruleNameAt(i-1)))
		switch v := f.valueAt(i - 1).(type) {
		case bool:
			all = append(all, valueKey.Bool(v))
		case float64:
			all = append(all, valueKey.Float64(v))
		}
		rules[i] = all[start:len(all):len(all)]
	}
	return rules
}

// viewEvaluations records the values a view's flags serve: it counts them,
// at the view's path, in realm.flag.evaluations, and sets them on the
// reading span. It finds a flag's counters on the flag's first evaluation,
// and its span attributes on the first that a span records, so that
// recording one after that only adds to an atomic counter and hands the
// span attributes it already holds, without allocating.
type viewEvaluations struct {
	path string
	// flags maps each flag evaluated so far to its *flagRecord.
	flags sync.Map
}

// flagRecord is what a flag records when its default, then each of its
// targeting rules, serves it, so that rule's (resolve's index, -1 for the
// default) is at rule+1.
type flagRecord struct {
	series []*evaluations.Series
	// attributes are spanAttributes', once a span records the flag. Every
	// span they are set on copies them and never changes them.
	attributes atomic.Pointer[[][]attribute.KeyValue]
}

// record counts a value of the flag f, held at key, that the targeting rule
// at index rule served, or its default when rule is -1, and sets it on span
// when span records. A nil viewEvaluations records nothing; a nil span is
// not set on.
func (v *viewEvaluations) record(span trace.Span, key string, f *Flag, rule int) {
	if v == nil {
		return
	}
	found, ok := v.flags.Load(key)
	if !ok {
		found = v.add(key, f)
	}
	r := found.(*flagRecord)
	r.series[rule+1].Add()
	if span == nil || !span.IsRecording() {
		return
	}
	attrs := r.attributes.Load()
	if attrs == nil {
		attrs = r.addAttributes(key, f)
	}
	span.SetAttributes((*attrs)[rule+1]...)
}

// add finds the series of the flag f, held at key, and keeps them. It is
// apart from record so that record's own variables stay off the heap.
func (v *viewEvaluations) add(key string, f *Flag) any {
	r := &flagRecord{series: make([]*evaluations.Series, len(f.Targeting)+1)}
	for i := range r.series {
		r.series[i] = evaluations.Of(v.path, key, f.ruleNameAt(i-1))
	}
	found, _ := v.flags.LoadOrStore(key, r)
	return found
}

// addAttributes builds the span attributes of the flag f, held at key, and
// keeps them, unless another read just did. It is apart from record for the
// reason add is.
func (r *flagRecord) addAttributes(key string, f *Flag) *[][]attribute.KeyValue {
	attrs := spanAttributes(key, f)
	if r.attributes.CompareAndSwap(nil, &attrs) {
		return &attrs
	}
	return r.attributes.Load()
}
