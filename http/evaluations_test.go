package http

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/steviebps/realm/internal/evaluations/evaluationstest"
)

type series = evaluationstest.Series

// TestEvaluateCountsEachFlagServed checks that the evaluation endpoint
// counts each flag it serves, inherited ones included, by flag and rule
// alone, and that a failed evaluation counts nothing.
func TestEvaluateCountsEachFlagServed(t *testing.T) {
	counts := evaluationstest.Since(t, "counted-")
	srv := newInheritableTestServer(t)
	putChamber(t, srv.URL, "counted/", `{"rules":{"counted-theme":{"type":"string","value":"light"}}}`)
	putChamber(t, srv.URL, "counted/web/", `{"rules":{"counted-beta":{"type":"boolean","value":false,"targeting":[
		{"id":"pilots","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]}}}`)

	for _, tenant := range []string{"acme", "acme", "initech"} {
		body := `{"attributes":{"tenantId":"` + tenant + `"}}`
		if status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/evaluate/counted/web/", body, ""); status != http.StatusOK {
			t.Fatalf("status = %d (%v)", status, out.Errors)
		}
	}
	if status, _ := call(t, nil, http.MethodPost, srv.URL+"/v1/evaluate/counted/missing/", `{}`, ""); status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", status)
	}

	want := map[series]int64{
		{Flag: "counted-beta", Rule: "pilots"}:   2,
		{Flag: "counted-beta", Rule: "default"}:  1,
		{Flag: "counted-theme", Rule: "default"}: 3,
	}
	counts.Expect(t, want)
}

// TestEvaluateStreamCountsChangesOfRule checks that an evaluation stream
// counts each flag of its first event, then a flag again only when an event
// it sends serves it by another rule: not for a change that sends nothing,
// nor for one that changes only the flag's value, or another flag.
func TestEvaluateStreamCountsChangesOfRule(t *testing.T) {
	counts := evaluationstest.Since(t, "streamed-")
	srv := newInheritableTestServer(t)
	putChamber(t, srv.URL, "streamed/", `{"rules":{"streamed-theme":{"type":"string","value":"light"},"streamed-banner":{"type":"string","value":"hi"}}}`)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/evaluate/streamed/?watch=true", strings.NewReader(`{"attributes":{"tenantId":"acme"}}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := dataEvents(bufio.NewScanner(resp.Body))
	waitData(t, events, 2*time.Second)

	// each write is followed by the event it sends, except the first, which
	// does not change acme's values
	writes := []struct{ theme, want string }{
		{`{"id":"others","clauses":[{"attribute":"tenantId","op":"in","values":["other"]}],"value":"dark"}`, ""},
		{`{"id":"dark-acme","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":"dark"}`, `"dark"`},
		{`{"id":"dark-acme","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":"black"}`, `"black"`},
	}
	for _, w := range writes {
		putChamber(t, srv.URL, "streamed/", `{"rules":{"streamed-theme":{"type":"string","value":"light","targeting":[`+w.theme+`]},"streamed-banner":{"type":"string","value":"hi"}}}`)
		if w.want == "" {
			continue
		}
		if next := waitData(t, events, 2*time.Second); !strings.Contains(next, w.want) {
			t.Fatalf("next event = %s, want %s", next, w.want)
		}
	}

	// the last event counted nothing, so the counts of those before it are in
	want := map[series]int64{
		{Flag: "streamed-theme", Rule: "default"}:   1,
		{Flag: "streamed-theme", Rule: "dark-acme"}: 1,
		{Flag: "streamed-banner", Rule: "default"}:  1,
	}
	counts.Expect(t, want)
}
