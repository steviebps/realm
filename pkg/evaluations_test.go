package realm

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/client"
	"github.com/steviebps/realm/internal/evaluations/evaluationstest"
)

type series = evaluationstest.Series

// chamberRealm returns a Realm for path that never refreshes, holding the
// chamber in data.
func chamberRealm(t testing.TB, path, data string) *Realm {
	t.Helper()
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	rlm, err := NewRealm(WithHttpClient(c), WithPath(path), WithLogger(zerolog.Nop()))
	if err != nil {
		t.Fatal(err)
	}
	ch, err := decodeChamber([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	rlm.snap.(*chamberSnapshot).set(context.Background(), ch, 0, nil)
	return rlm
}

// withTenant returns ctx evaluating for a context with the tenantId tenant.
func withTenant(rlm *Realm, tenant string) context.Context {
	return rlm.NewContextWithEvaluation(context.Background(), EvaluationContext{Attributes: map[string]string{"tenantId": tenant}})
}

func TestEvaluationsCountTheRuleServed(t *testing.T) {
	counts := evaluationstest.Since(t, "served-")
	rlm := chamberRealm(t, "evaluations/served", `{"rules":{"served-checkout":{"type":"boolean","value":false,"targeting":[
		{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true},
		{"clauses":[{"attribute":"tenantId","op":"in","values":["globex"]}],"value":true}]}}}`)
	for _, tenant := range []string{"acme", "acme", "globex", "initech"} {
		if _, err := rlm.Bool(withTenant(rlm, tenant), "served-checkout", false); err != nil {
			t.Fatal(err)
		}
	}

	want := map[series]int64{
		{Flag: "served-checkout", Rule: "beta"}:    2,
		{Flag: "served-checkout", Rule: "#2"}:      1,
		{Flag: "served-checkout", Rule: "default"}: 1,
	}
	counts.Expect(t, want)
}

// TestEvaluationsCountWithoutAllocating checks that counting adds no
// allocation to a flag read, once the flag has been read from its view.
func TestEvaluationsCountWithoutAllocating(t *testing.T) {
	rlm := chamberRealm(t, "evaluations/allocs", `{"rules":{"checkout":{"type":"boolean","value":false,"targeting":[
		{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]}}}`)
	for _, tenant := range []string{"acme", "initech"} {
		ctx := withTenant(rlm, tenant)
		if _, err := rlm.Bool(ctx, "checkout", false); err != nil {
			t.Fatal(err)
		}
		if n := testing.AllocsPerRun(100, func() { _, _ = rlm.Bool(ctx, "checkout", false) }); n != 0 {
			t.Errorf("Bool for %s allocates %v times per read, want 0", tenant, n)
		}
	}
}

func BenchmarkRealmBoolCounted(b *testing.B) {
	rlm := chamberRealm(b, "evaluations/bench", `{"rules":{"checkout":{"type":"boolean","value":false,"targeting":[
		{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true,"rollout":{"percentage":50}}]}}}`)
	ctx := rlm.NewContextWithEvaluation(context.Background(), EvaluationContext{Key: "user-1", Attributes: map[string]string{"tenantId": "acme"}})

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, _ = rlm.Bool(ctx, "checkout", false)
		}
	})
}

// TestEvaluationsCountOnlyValuesServed checks that every getter counts the
// values it serves, and that a read returning the caller's default (a flag
// that does not exist, is of another type, or of a type this SDK does not
// know) counts nothing.
func TestEvaluationsCountOnlyValuesServed(t *testing.T) {
	counts := evaluationstest.Since(t, "getters-")
	rlm := chamberRealm(t, "/evaluations/getters/", `{"rules":{
		"getters-on":{"type":"boolean","value":true},
		"getters-msg":{"type":"string","value":"hi"},
		"getters-rate":{"type":"number","value":0.5},
		"getters-cfg":{"type":"custom","value":{"a":1}},
		"getters-later":{"type":"futureType","value":1}}}`)
	ctx := rlm.NewContext(context.Background())

	if _, err := rlm.Bool(ctx, "getters-on", false); err != nil {
		t.Fatal(err)
	}
	if _, err := rlm.String(ctx, "getters-msg", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := rlm.Float64(ctx, "getters-rate", 0); err != nil {
		t.Fatal(err)
	}
	var cfg struct{ A int }
	if err := rlm.CustomValue(ctx, "getters-cfg", &cfg); err != nil {
		t.Fatal(err)
	}
	// none of these serves the flag's value
	if _, err := rlm.Bool(ctx, "getters-missing", false); err == nil {
		t.Error("Bool of a missing flag succeeded")
	}
	if _, err := rlm.Bool(ctx, "getters-msg", false); err == nil {
		t.Error("Bool of a string flag succeeded")
	}
	if _, err := rlm.Float64(ctx, "getters-later", 0); err == nil {
		t.Error("Float64 of a flag of an unknown type succeeded")
	}
	var wrong []string
	if err := rlm.CustomValue(ctx, "getters-cfg", &wrong); err == nil {
		t.Error("CustomValue into the wrong type succeeded")
	}

	want := map[series]int64{
		{Flag: "getters-on", Rule: "default"}:   1,
		{Flag: "getters-msg", Rule: "default"}:  1,
		{Flag: "getters-rate", Rule: "default"}: 1,
		{Flag: "getters-cfg", Rule: "default"}:  1,
	}
	counts.Expect(t, want)
}

// TestEvaluationsCountTogetherAcrossViews checks that with a path template,
// the views of every chamber count in the same series, by flag and rule
// alone, even where chambers define the flag differently.
func TestEvaluationsCountTogetherAcrossViews(t *testing.T) {
	counts := evaluationstest.Since(t, "views-")
	rlm := templateRealm(t, "/evaluations/tenants/{tenantId}/", nil)
	defs := map[string]string{
		"/evaluations/tenants/": `{"rules":{"views-checkout":{"type":"boolean","value":false}}}`,
		"/evaluations/tenants/acme/": `{"rules":{"views-checkout":{"type":"boolean","value":false,"targeting":[
			{"id":"beta","clauses":[{"attribute":"plan","op":"in","values":["pro"]}],"value":true}]}}}`,
	}
	views := map[string]*ChamberEntry{}
	for path, data := range defs {
		c, err := decodeChamber([]byte(data))
		if err != nil {
			t.Fatal(err)
		}
		views[path] = rlm.newView(path, c, 0)
	}
	holdViews(rlm, views)

	// acme's view serves beta, then its own default; globex's context
	// resolves to the parent's view, which serves the parent's default
	for _, attrs := range []map[string]string{
		{"tenantId": "acme", "plan": "pro"},
		{"tenantId": "acme"},
		{"tenantId": "globex"},
	} {
		ctx := rlm.NewContextWithEvaluation(context.Background(), EvaluationContext{Attributes: attrs})
		if _, err := rlm.Bool(ctx, "views-checkout", false); err != nil {
			t.Fatal(err)
		}
	}

	want := map[series]int64{
		{Flag: "views-checkout", Rule: "beta"}:    1,
		{Flag: "views-checkout", Rule: "default"}: 2,
	}
	counts.Expect(t, want)
}

// TestEvaluationsAccumulateAcrossChanges checks that a rule's count keeps
// growing when the chamber changes, following the rule by its id when the
// rules are reordered.
func TestEvaluationsAccumulateAcrossChanges(t *testing.T) {
	counts := evaluationstest.Since(t, "changes-")
	rlm := chamberRealm(t, "evaluations/changes", `{"rules":{"changes-checkout":{"type":"boolean","value":false,"targeting":[
		{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]}}}`)
	if _, err := rlm.Bool(withTenant(rlm, "acme"), "changes-checkout", false); err != nil {
		t.Fatal(err)
	}
	reordered, err := decodeChamber([]byte(`{"rules":{"changes-checkout":{"type":"boolean","value":false,"targeting":[
		{"id":"pilot","clauses":[{"attribute":"tenantId","op":"in","values":["globex"]}],"value":true},
		{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	rlm.snap.(*chamberSnapshot).set(context.Background(), reordered, 0, nil)
	for _, tenant := range []string{"acme", "globex"} {
		if _, err := rlm.Bool(withTenant(rlm, tenant), "changes-checkout", false); err != nil {
			t.Fatal(err)
		}
	}

	want := map[series]int64{
		{Flag: "changes-checkout", Rule: "beta"}:  2,
		{Flag: "changes-checkout", Rule: "pilot"}: 1,
	}
	counts.Expect(t, want)
}

// TestEvaluationsCountPausedTargetingAsDefault checks that a flag whose
// targeting is turned off counts its value as its default.
func TestEvaluationsCountPausedTargetingAsDefault(t *testing.T) {
	counts := evaluationstest.Since(t, "paused-")
	rlm := chamberRealm(t, "evaluations/paused", `{"rules":{"paused-checkout":{"type":"boolean","value":false,"pausedTargeting":[
		{"id":"beta","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]}}}`)
	if _, err := rlm.Bool(withTenant(rlm, "acme"), "paused-checkout", false); err != nil {
		t.Fatal(err)
	}
	want := map[series]int64{{Flag: "paused-checkout", Rule: "default"}: 1}
	counts.Expect(t, want)
}
