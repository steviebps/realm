package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/internal/evaluations"
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// evaluatePrefix is the route of the evaluation endpoint.
const evaluatePrefix = "/v1/evaluate/"

// maxEvaluateBody bounds the size of an evaluation context.
const maxEvaluateBody = 64 << 10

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
// Each flag of a response counts in realm.flag.evaluations at path, under
// the rule that served it; a stream counts each flag of its first event, then
// a flag again only when an event serves it by another rule.
func handleEvaluate(reader *chamberReader, brk *broker) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		ctx := r.Context()
		path := logicalPath(r, strings.TrimSuffix(evaluatePrefix, "/"))
		span := trace.SpanFromContext(ctx)
		span.SetAttributes(attribute.String("realm.server.logicalPath", path))
		fail := func(status int, err error) {
			noteFailure(ctx, status, err)
			handleError(ctx, w, status, createResponseWithErrors(nil, []string{err.Error()}))
		}

		if r.Method != http.MethodPost {
			fail(http.StatusMethodNotAllowed, errors.New(http.StatusText(http.StatusMethodNotAllowed)))
			return
		}
		if storage.IsReservedPath(path) {
			fail(http.StatusBadRequest, fmt.Errorf("paths under %q are reserved", storage.ReservedPrefix))
			return
		}
		if err := storage.ValidatePath(path); err != nil {
			fail(http.StatusBadRequest, err)
			return
		}
		p := auth.FromContext(ctx)
		if !p.CanEvaluate(path) {
			forbidden(w, r, fmt.Sprintf("not allowed to evaluate %s", path))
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
			forbidden(w, r, msg)
			return
		}

		var req evaluateRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEvaluateBody)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			status, err := readFailure(err)
			if status == http.StatusBadRequest {
				err = fmt.Errorf("invalid evaluation context: %w", err)
			}
			fail(status, err)
			return
		}
		ec := realm.EvaluationContext{Key: req.Key, Attributes: req.Attributes}

		if isWatchRequest(r) {
			streamed := &streamedRules{path: path, rules: map[string]string{}}
			// evaluate keys are published in web pages, so anyone can open
			// these streams
			streamEvents(w, r, brk, path, "flags", true, func(ctx context.Context) (streamPayload, error) {
				ev, err := reader.Evaluate(ctx, path, ec, true)
				if err != nil {
					return streamPayload{}, err
				}
				data, err := json.Marshal(evaluateResponse{Flags: ev.flags})
				return streamPayload{data: data, revision: ev.revision, changesAt: ev.changesAt,
					sent: func() { streamed.count(ev.flags) }}, err
			})
			return
		}

		ev, err := reader.Evaluate(ctx, path, ec, false)
		if err != nil {
			failRead(ctx, w, p, err)
			return
		}
		countEvaluations(path, ev.flags)
		setRevision(w, ev.revision)
		handleOkJSON(ctx, w, evaluateResponse{Flags: ev.flags})
	})
}

// countEvaluations counts each of flags, served at path, in
// realm.flag.evaluations under the rule that served it.
func countEvaluations(path string, flags map[string]realm.EvaluatedFlag) {
	for key, f := range flags {
		evaluations.Of(path, key, f.Rule()).Add()
	}
}

// streamedRules counts in realm.flag.evaluations what an evaluation stream
// at path sends: each flag of its first event, then a flag again only when
// an event serves it by another rule.
type streamedRules struct {
	path string
	// rules holds the rule that served each flag in the last event sent.
	rules map[string]string
}

// count counts flags, the evaluation of an event the stream sent.
func (s *streamedRules) count(flags map[string]realm.EvaluatedFlag) {
	for key := range s.rules {
		if _, ok := flags[key]; !ok {
			delete(s.rules, key)
		}
	}
	for key, f := range flags {
		if rule, ok := s.rules[key]; ok && rule == f.Rule() {
			continue
		}
		s.rules[key] = f.Rule()
		evaluations.Of(s.path, key, f.Rule()).Add()
	}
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
		// let pages read the revision of their evaluation, and how long a
		// refused stream (503) asks them to wait before retrying
		w.Header().Set("Access-Control-Expose-Headers", api.RevisionHeader+", Retry-After")
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Set("Access-Control-Allow-Methods", "POST")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
	})
}
