package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/internal/evaluations"
	realm "github.com/steviebps/realm/pkg"
)

// evaluatePrefix is the route of the evaluation endpoint.
const evaluatePrefix = "/v1/evaluate/"

// maxEvaluateBody bounds the size of an evaluation context.
const maxEvaluateBody = 64 << 10

// maxStreamedContext bounds the size of a stream's, which the server holds
// decoded, in several times the memory, for as long as the stream is open.
const maxStreamedContext = 8 << 10

// evaluateRequest is the context flags are evaluated for.
type evaluateRequest struct {
	Key        string            `json:"key"`
	Attributes map[string]string `json:"attributes"`
}

// evaluateResponse holds the value each flag resolves to, without its rules.
type evaluateResponse struct {
	Flags map[string]realm.EvaluatedFlag `json:"flags"`
}

// handleEvaluate evaluates every flag of a chamber, including inherited ones,
// for the context in the request body:
//
//	POST /v1/evaluate/<path>             → {"flags": {"<name>": {"type", "value"}}}
//	POST /v1/evaluate/<path>?watch=true  → the same as server-sent events, re-sent when the values change
//	                                       (after a write, or when a targeting rule's schedule starts or ends)
//
// Each flag of a response counts in realm.flag.evaluations under the rule
// that served it; a stream counts each flag of its first event, then
// a flag again only when an event serves it by another rule.
func handleEvaluate(reader *chamberReader, brk *broker) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		ctx := r.Context()
		fail := func(err error) { respondErr(ctx, w, err) }
		path, err := chamberPath(r, strings.TrimSuffix(evaluatePrefix, "/"))
		if r.Method != http.MethodPost {
			fail(errMethodNotAllowed)
			return
		}
		if err != nil {
			fail(err)
			return
		}
		p := auth.FromContext(ctx)
		if !p.CanEvaluate(path) {
			fail(forbiddenf("not allowed to evaluate %s", path))
			return
		}
		// Browsers send Origin with every POST, and anyone can copy a key out
		// of front-end code. Only evaluate keys are safe to publish, so refuse
		// read and write keys and the admin key here, while shipping one is
		// still a mistake in development rather than a leak.
		if p.IsSecretKey() && r.Header.Get("Origin") != "" {
			msg := string(p.Access) + " keys must not be used in browsers, where anyone can copy them; use an evaluate key"
			if p.Kind == auth.KindAdminKey {
				msg = "the admin key must not be used in browsers, where anyone can copy it; use an evaluate key"
			}
			fail(forbiddenf("%s", msg))
			return
		}

		limit := int64(maxEvaluateBody)
		if isWatchRequest(r) {
			limit = maxStreamedContext
		}
		body := http.MaxBytesReader(w, r.Body, limit)
		var req evaluateRequest
		if err := json.NewDecoder(body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			if err := bodyError(err); errorStatus(err) != http.StatusBadRequest {
				fail(err)
			} else {
				fail(withStatus(http.StatusBadRequest, fmt.Errorf("invalid evaluation context: %w", errors.Unwrap(err))))
			}
			return
		}
		ec := realm.EvaluationContext{Key: req.Key, Attributes: req.Attributes}

		if isWatchRequest(r) {
			// net/http keeps the buffer of an HTTP/2 request's body until it
			// is read to the end, which Decode does not do
			if _, err := io.Copy(io.Discard, body); err != nil {
				fail(bodyError(err))
				return
			}
			var streamed streamedRules
			// evaluate keys are published in web pages, so anyone can open
			// these streams
			streamEvents(w, r, brk, path, true, func(ctx context.Context, buf *eventBuffer) (streamPayload, error) {
				payload, err := reader.Evaluated(ctx, path, ec, buf)
				payload.sent = func() { streamed.count(buf.values) }
				return payload, err
			})
			return
		}

		// Browsers evaluate with evaluate keys on every page and poll with
		// them, so their evaluations share the reads streams share; such a
		// key cannot write, so its caller has no write of its own to see
		// (see chamberReader).
		ev, err := reader.Evaluate(ctx, path, ec, p.IsEvaluateKey())
		if err != nil {
			fail(err)
			return
		}
		countEvaluations(ev.flags)
		setRevision(w, ev.revision)
		handleOkJSON(ctx, w, evaluateResponse{Flags: ev.flags})
	})
}

// countEvaluations counts each of flags in realm.flag.evaluations under the
// rule that served it.
func countEvaluations(flags map[string]realm.EvaluatedFlag) {
	for key, f := range flags {
		evaluations.Of(key, f.Rule()).Add()
	}
}

// streamedValue is what evaluation streams send of a value of a flag, which
// those served the value share.
type streamedValue struct {
	// member is the flag as a member of evaluateResponse.Flags.
	member []byte
	// series counts the values of the rule that serves it.
	series *evaluations.Series
}

// newStreamedValue returns what streams send of f, held at key.
func newStreamedValue(key string, f realm.EvaluatedFlag) streamedValue {
	// neither fails: f was decoded from JSON
	member, _ := json.Marshal(key)
	value, _ := json.Marshal(f)
	return streamedValue{member: slices.Concat(member, []byte{':'}, value), series: evaluations.Of(key, f.Rule())}
}

// writeFlags writes to b.text the event of an evaluation stream that serves
// b.values, whose data is an evaluateResponse, and returns it.
func (b *eventBuffer) writeFlags(rev uint64) streamPayload {
	b.text = append(appendEventStart(b.text, "flags", rev), "data: "...)
	start := len(b.text)
	b.text = append(b.text, `{"flags":{`...)
	for i, v := range b.values {
		if i > 0 {
			b.text = append(b.text, ',')
		}
		b.text = append(b.text, v.member...)
	}
	b.text = append(b.text, "}}"...)
	sum := payloadSum(b.text[start:])
	b.text = append(b.text, "\n\n"...)
	return streamPayload{event: b.text, sum: sum}
}

// streamedRules counts in realm.flag.evaluations what an evaluation stream
// sends: each flag of its first event, then a flag again only when an event
// serves it by another rule. It holds the series of each flag of the last
// event sent, in order of key. Every rule of a flag has a series of its own.
type streamedRules []*evaluations.Series

// count counts values, those of an event the stream sent, in order of key.
func (s *streamedRules) count(values []*streamedValue) {
	last := *s
	if slices.EqualFunc(last, values, func(series *evaluations.Series, v *streamedValue) bool { return series == v.series }) {
		return
	}
	now := make(streamedRules, len(values))
	for i, v := range values {
		now[i] = v.series
		if at := slices.Index(last, v.series); at >= 0 {
			last = last[at+1:] // what follows in values follows in last too
		} else {
			v.series.Add()
		}
	}
	*s = now
}

// withCORS lets pages on any origin call the routes under prefix with a
// bearer token (an evaluate key). Credentials are never allowed cross-origin,
// so sessions cannot be used from other sites. Preflight requests are
// answered before authentication, since browsers send them without
// credentials.
func withCORS(prefix string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix) {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		// let pages read the revision of their evaluation, and how long a 503
		// asks them to wait before retrying
		w.Header().Set("Access-Control-Expose-Headers", api.RevisionHeader+", Retry-After")
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Set("Access-Control-Allow-Methods", "POST")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent) //nolint:forbidigo // a CORS preflight's answer is its headers: it carries no envelope
			return
		}
		h.ServeHTTP(w, r)
	})
}
