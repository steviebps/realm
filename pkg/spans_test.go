package realm

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// spanConformance mirrors sdk/conformance/spans.json.
type spanConformance struct {
	Chamber  json.RawMessage `json:"chamber"`
	Contexts []struct {
		Context struct {
			Key        string            `json:"key"`
			Attributes map[string]string `json:"attributes"`
		} `json:"context"`
		Attributes map[string]any `json:"attributes"`
	} `json:"contexts"`
}

// recorded returns the attributes of the span that reads runs in, once it
// ends, as their JSON values.
func recorded(t *testing.T, ctx context.Context, reads func(ctx context.Context)) map[string]any {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	ctx, span := tp.Tracer("test").Start(ctx, "request")
	reads(ctx)
	span.End()
	ended := sr.Ended()
	if len(ended) != 1 {
		t.Fatalf("%d spans ended, want 1", len(ended))
	}
	got := map[string]any{}
	for _, kv := range ended[0].Attributes() {
		got[string(kv.Key)] = kv.Value.AsInterface()
	}
	return got
}

// readAll reads every flag of the chamber in rlm with the getter of its
// type, failing the test when a getter does not serve it.
func readAll(t *testing.T, rlm *Realm, ctx context.Context) {
	t.Helper()
	c, _ := rlm.read(ctx)
	for key, f := range c.rules {
		var err error
		switch f.Type {
		case "boolean":
			_, err = rlm.Bool(ctx, key, false)
		case "number":
			_, err = rlm.Float64(ctx, key, 0)
		case "string":
			_, err = rlm.String(ctx, key, "")
		case "custom":
			var v any
			err = rlm.CustomValue(ctx, key, &v)
		default:
			t.Fatalf("%s is of type %q", key, f.Type)
		}
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
}

func TestSpanConformance(t *testing.T) {
	b, err := os.ReadFile("../sdk/conformance/spans.json")
	if err != nil {
		t.Fatal(err)
	}
	var c spanConformance
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	rlm := chamberRealm(t, "spans/conformance", string(c.Chamber))
	for i, cc := range c.Contexts {
		ctx := rlm.NewContextWithEvaluation(context.Background(), EvaluationContext{Key: cc.Context.Key, Attributes: cc.Context.Attributes})
		got := recorded(t, ctx, func(ctx context.Context) { readAll(t, rlm, ctx) })
		if !maps.EqualFunc(got, cc.Attributes, func(a, b any) bool { return a == b }) {
			t.Errorf("context %d: span attributes = %v, want %v", i, got, cc.Attributes)
		}
	}
}

// TestSpanAttributesOnlyForValuesServed checks that a read returning the
// caller's default (a flag that does not exist, is of another type, or of a
// type this SDK does not know) sets nothing on the span, and that a flag
// read again holds the value served last.
func TestSpanAttributesOnlyForValuesServed(t *testing.T) {
	rlm := chamberRealm(t, "spans/served", `{"rules":{
		"checkout":{"type":"boolean","value":false,"targeting":[
			{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]},
		"msg":{"type":"string","value":"hi"},
		"cfg":{"type":"custom","value":{"a":1}},
		"later":{"type":"futureType","value":1}}}`)
	got := recorded(t, context.Background(), func(ctx context.Context) {
		if _, err := rlm.Bool(ctx, "missing", false); err == nil {
			t.Error("Bool of a missing flag succeeded")
		}
		if _, err := rlm.Bool(ctx, "msg", false); err == nil {
			t.Error("Bool of a string flag succeeded")
		}
		if _, err := rlm.Float64(ctx, "later", 0); err == nil {
			t.Error("Float64 of a flag of an unknown type succeeded")
		}
		var wrong []string
		if err := rlm.CustomValue(ctx, "cfg", &wrong); err == nil {
			t.Error("CustomValue into the wrong type succeeded")
		}
		for _, tenant := range []string{"acme", "initech"} {
			ec := EvaluationContext{Attributes: map[string]string{"tenantId": tenant}}
			if _, err := rlm.Bool(rlm.NewContextWithEvaluation(ctx, ec), "checkout", false); err != nil {
				t.Fatal(err)
			}
		}
	})
	want := map[string]any{"realm.flag.checkout": false, "realm.rule.checkout": "default"}
	if !maps.EqualFunc(got, want, func(a, b any) bool { return a == b }) {
		t.Errorf("span attributes = %v, want %v", got, want)
	}
}

// TestSpanAttributesNotFromChamberEntry checks that a ChamberEntry's own
// getters, which take no context, set nothing on a span.
func TestSpanAttributesNotFromChamberEntry(t *testing.T) {
	rlm := chamberRealm(t, "spans/entry", `{"rules":{"on":{"type":"boolean","value":true}}}`)
	got := recorded(t, context.Background(), func(ctx context.Context) {
		c, ec := rlm.read(ctx)
		if _, err := c.BoolValueFor("on", ec, false); err != nil {
			t.Fatal(err)
		}
	})
	if len(got) != 0 {
		t.Errorf("span attributes = %v, want none", got)
	}
}

// TestSpanAttributesKeptOff checks the way docs/design/monitoring.md gives
// to keep realm's attributes off a span: reading with a context whose span
// does not record.
func TestSpanAttributesKeptOff(t *testing.T) {
	rlm := chamberRealm(t, "spans/off", `{"rules":{"on":{"type":"boolean","value":true}}}`)
	got := recorded(t, context.Background(), func(ctx context.Context) {
		ctx = trace.ContextWithSpanContext(ctx, trace.SpanContextFromContext(ctx))
		if _, err := rlm.Bool(ctx, "on", false); err != nil {
			t.Fatal(err)
		}
	})
	if len(got) != 0 {
		t.Errorf("span attributes = %v, want none", got)
	}
}

// recordingSpan is a span that records, and keeps nothing, so that a test
// measures only what a flag read allocates.
type recordingSpan struct{ trace.Span }

func (recordingSpan) IsRecording() bool { return true }

func (recordingSpan) SetAttributes(...attribute.KeyValue) {}

// TestSpanAttributesWithoutAllocating checks that a flag read allocates
// nothing to set its attributes on a span, whether the span records or
// not, once the flag has been read from its view.
func TestSpanAttributesWithoutAllocating(t *testing.T) {
	rlm := chamberRealm(t, "spans/allocs", `{"rules":{
		"checkout":{"type":"boolean","value":false,"targeting":[
			{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]},
		"rate":{"type":"number","value":0.5}}}`)
	sampledOut := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	_, notRecording := sampledOut.Tracer("test").Start(context.Background(), "request")
	spans := map[string]trace.Span{
		"no span":       nil,
		"not recording": notRecording,
		"recording":     recordingSpan{trace.SpanFromContext(context.Background())},
	}
	for name, span := range spans {
		ctx := withTenant(rlm, "acme")
		if span != nil {
			ctx = trace.ContextWithSpan(ctx, span)
		}
		if _, err := rlm.Bool(ctx, "checkout", false); err != nil {
			t.Fatal(err)
		}
		if _, err := rlm.Float64(ctx, "rate", 0); err != nil {
			t.Fatal(err)
		}
		if n := testing.AllocsPerRun(100, func() {
			_, _ = rlm.Bool(ctx, "checkout", false)
			_, _ = rlm.Float64(ctx, "rate", 0)
		}); n != 0 {
			t.Errorf("%s: reads allocate %v times, want 0", name, n)
		}
	}
}

func BenchmarkRealmBoolRecording(b *testing.B) {
	rlm := chamberRealm(b, "spans/bench", `{"rules":{"checkout":{"type":"boolean","value":false,"targeting":[
		{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true,"rollout":{"percentage":50}}]}}}`)
	ctx := rlm.NewContextWithEvaluation(context.Background(), EvaluationContext{Key: "user-1", Attributes: map[string]string{"tenantId": "acme"}})
	ctx = trace.ContextWithSpan(ctx, recordingSpan{trace.SpanFromContext(context.Background())})

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, _ = rlm.Bool(ctx, "checkout", false)
		}
	})
}
