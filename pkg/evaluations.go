package realm

import (
	"strings"
	"sync"

	"github.com/steviebps/realm/internal/evaluations"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// DefaultRuleName is the rule realm.flag.evaluations reports when a flag
// serves its default value: no targeting rule applied, or its targeting is
// turned off.
const DefaultRuleName = "default"

// The prefixes of the span attributes a Realm's getters set for each flag
// they serve (see docs/design/monitoring.md): the value of a boolean or
// number flag, and the rule that served it.
const (
	flagAttributePrefix = "realm.flag."
	ruleAttributePrefix = "realm.rule."
)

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

// attributeName maps a flag key to the name its span attributes end in:
// every character outside A-Z, a-z, 0-9, and _ becomes _, so that no
// monitoring tool reads a dot as nesting or needs a name quoted.
func attributeName(key string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' {
			return r
		}
		return '_'
	}, key)
}

// spanAttributes returns the attributes a span gets when the targeting rule
// at index rule (-1 for the default) serves f, held at key: the rule's
// name, and for a boolean or number flag, the value.
func spanAttributes(key string, f *Flag, rule int) []attribute.KeyValue {
	name := attributeName(key)
	attrs := []attribute.KeyValue{attribute.String(ruleAttributePrefix+name, f.ruleNameAt(rule))}
	switch v := f.valueAt(rule).(type) {
	case bool:
		attrs = append(attrs, attribute.Bool(flagAttributePrefix+name, v))
	case float64:
		attrs = append(attrs, attribute.Float64(flagAttributePrefix+name, v))
	}
	return attrs
}

// viewEvaluations records the values a view's flags serve: it counts them,
// at the view's path, in realm.flag.evaluations, and sets them on the
// reading span. It finds what a flag's rules record on the flag's first
// evaluation, so that recording one after that only adds to an atomic
// counter and hands the span attributes it already holds, without
// allocating.
type viewEvaluations struct {
	path string
	// flags maps each flag evaluated so far to what its default, then each
	// of its targeting rules, records (a *[]ruleRecord), so that rule's
	// (resolve's index, -1 for the default) is at rule+1.
	flags sync.Map
}

// ruleRecord is what one rule of a flag records when it serves the flag.
type ruleRecord struct {
	series *evaluations.Series
	// attributes are shared by every span the rule's value is set on;
	// spans copy them, never change them.
	attributes []attribute.KeyValue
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
	r := &(*found.(*[]ruleRecord))[rule+1]
	r.series.Add()
	if span != nil && span.IsRecording() {
		span.SetAttributes(r.attributes...)
	}
}

// add finds what each rule of the flag f, held at key, records, and keeps
// it. It is apart from record so that record's own variables stay off the
// heap.
func (v *viewEvaluations) add(key string, f *Flag) any {
	records := make([]ruleRecord, len(f.Targeting)+1)
	for i := range records {
		records[i] = ruleRecord{
			series:     evaluations.Of(v.path, key, f.ruleNameAt(i-1)),
			attributes: spanAttributes(key, f, i-1),
		}
	}
	found, _ := v.flags.LoadOrStore(key, &records)
	return found
}
