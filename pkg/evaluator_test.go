package realm

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// TestEvaluatorSharesWhatItMakes checks that an Evaluator makes one thing of
// each value it serves, serves it to every context that gets the value, and
// allocates nothing once it has. TestConformance holds what it serves to
// Chamber.Evaluate's.
func TestEvaluatorSharesWhatItMakes(t *testing.T) {
	var c Chamber
	if err := json.Unmarshal([]byte(`{"rules":{
		"theme": {"type":"string","value":"light","targeting":[{"id":"acme","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":"dark"}]},
		"beta":  {"type":"boolean","value":false,"targeting":[{"value":true,"schedule":{"start":"2030-01-01T00:00:00Z"}}]}
	}}`), &c); err != nil {
		t.Fatal(err)
	}
	var made []string
	e := NewEvaluator(&c, func(key string, f EvaluatedFlag) string {
		made = append(made, key+" "+f.Rule())
		return fmt.Sprint(f.Value)
	})
	if len(made) != 0 {
		t.Errorf("made %q before serving any context", made)
	}
	at := time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC)
	context := func(tenant string) EvaluationContext {
		return EvaluationContext{Attributes: map[string]string{"tenantId": tenant}, at: at}
	}
	acme, _ := e.Append(nil, context("acme"))
	other, _ := e.Append(nil, context("other"))
	again, next := e.Append(nil, context("other"))
	if *acme[0] != "false" || *acme[1] != "dark" || *other[1] != "light" {
		t.Errorf("served acme %q and %q, and another tenant %q; want false, dark, and light", *acme[0], *acme[1], *other[1])
	}
	if acme[0] != other[0] || !slices.Equal(other, again) {
		t.Error("contexts served the same value do not share what was made of it")
	}
	if want := []string{"beta default", "theme acme", "theme default"}; !slices.Equal(made, want) {
		t.Errorf("made %q, want %q", made, want)
	}
	if want := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Errorf("next change at %v, want %v", next, want)
	}

	ec, dst := context("acme"), make([]*string, 0, 2)
	if n := testing.AllocsPerRun(100, func() { e.Append(dst, ec) }); n != 0 {
		t.Errorf("Append allocates %v times for values served before, want 0", n)
	}
}

// TestEvaluateNow checks that evaluating a context that names no time, as the
// server does, returns the next schedule change after now: an earlier one
// would have the server evaluate the chamber again at once, over and over.
func TestEvaluateNow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, end := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
		c := &Chamber{Rules: map[string]*Flag{"a": {
			Rule:      &Rule{Type: "boolean", Value: false},
			Targeting: []*TargetingRule{{Value: true, Schedule: &Schedule{Start: start, End: end}}},
		}}}
		if _, next := c.Evaluate(EvaluationContext{}); !next.Equal(end) {
			t.Errorf("Chamber.Evaluate: next change at %v, want %v", next, end)
		}
		e := NewEvaluator(c, func(_ string, f EvaluatedFlag) any { return f.Value })
		if _, next := e.Append(nil, EvaluationContext{}); !next.Equal(end) {
			t.Errorf("Evaluator.Append: next change at %v, want %v", next, end)
		}
	})
}

// BenchmarkEvaluator measures an evaluation of a whole chamber for one
// context: as Chamber.Evaluate makes it, and as an Evaluator does for the
// first context and for later ones. The first two also encode it.
func BenchmarkEvaluator(b *testing.B) {
	ec := EvaluationContext{Key: "user-1", Attributes: map[string]string{"tenant": "t1", "version": "2.4.0", "location": "us-1"}}
	encode := func(_ string, f EvaluatedFlag) []byte {
		data, err := json.Marshal(f)
		if err != nil {
			b.Error(err)
		}
		return data
	}
	for _, n := range []int{20, 200} {
		var c Chamber
		if err := json.Unmarshal(benchChamber(n), &c); err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("chamber/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				flags, _ := c.Evaluate(ec)
				if _, err := json.Marshal(flags); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("first context/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				NewEvaluator(&c, encode).Append(nil, ec)
			}
		})
		b.Run(fmt.Sprintf("later contexts/%d", n), func(b *testing.B) {
			e := NewEvaluator(&c, encode)
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				var dst []*[]byte
				for pb.Next() {
					dst, _ = e.Append(dst[:0], ec)
				}
			})
		})
	}
}
