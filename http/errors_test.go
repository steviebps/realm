package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/pkg/storage"
)

// TestErrorStatus checks the status each error a handler fails with maps
// to, wrapped or not.
func TestErrorStatus(t *testing.T) {
	broken := &storage.ChamberError{Path: "/a/", Err: errors.New("bad")}
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"no error", nil, http.StatusOK},
		{"a status it carries", withStatus(http.StatusTeapot, storage.ErrConflict), http.StatusTeapot},
		{"a method not served", errMethodNotAllowed, http.StatusMethodNotAllowed},
		{"refused", forbiddenf("no"), http.StatusForbidden},
		{"a failed precondition", &preconditionError{}, http.StatusPreconditionFailed},
		{"sealed", &sealedError{}, http.StatusBadRequest},
		{"constraints", &constraintError{}, http.StatusBadRequest},
		{"patching nothing", errPatchMissing, http.StatusBadRequest},
		{"deleting everything", errDeleteEverything, http.StatusBadRequest},
		{"an invalid path", fmt.Errorf("x: %w", storage.ErrInvalidPath), http.StatusBadRequest},
		{"an invalid key request", fmt.Errorf("%w: no name", auth.ErrInvalidKeyRequest), http.StatusBadRequest},
		{"a change under it", storage.ErrConflict, http.StatusConflict},
		{"busy", &busyError{}, http.StatusConflict},
		{"missing", &storage.NotFoundError{Key: "/a/"}, http.StatusNotFound},
		{"missing file", fmt.Errorf("open: %w", os.ErrNotExist), http.StatusNotFound},
		{"too large to store", storage.ErrTooLarge, http.StatusRequestEntityTooLarge},
		{"a subtree too large", fmt.Errorf("%w; read a smaller subtree", storage.ErrSubtreeTooLarge), http.StatusRequestEntityTooLarge},
		{"a broken chamber", broken, http.StatusInternalServerError},
		{"a broken chamber above a write", withStatus(http.StatusConflict, broken), http.StatusConflict},
		{"an outage", errors.New("unreachable"), http.StatusInternalServerError},
		{"storage too slow", fmt.Errorf("get: %w", context.DeadlineExceeded), http.StatusServiceUnavailable},
		{"a body that came late", bodyError(fmt.Errorf("read: %w", os.ErrDeadlineExceeded)), http.StatusRequestTimeout},
		{"a body too large", bodyError(&http.MaxBytesError{Limit: 10}), http.StatusRequestEntityTooLarge},
		{"a body that is not JSON", bodyError(io.ErrUnexpectedEOF), http.StatusBadRequest},
	}
	for _, tt := range tests {
		if got := errorStatus(tt.err); got != tt.want {
			t.Errorf("%s: status %d, want %d", tt.name, got, tt.want)
		}
	}
}

// TestRespondErr checks what a response to each kind of error says, and to
// whom.
func TestRespondErr(t *testing.T) {
	broken := &storage.ChamberError{Path: "/prod/", Err: errors.New("bad value")}
	below := &auth.Principal{Kind: auth.KindKey, ID: "k", Access: auth.AccessWrite, Path: "/prod/eu/"}
	tests := []struct {
		name   string
		p      *auth.Principal
		err    error
		status int
		says   string
	}{
		{"a client mistake says why", auth.Anonymous, withStatus(http.StatusBadRequest, errors.New("bad query")), http.StatusBadRequest, "bad query"},
		{"a refusal says why", auth.Anonymous, forbiddenf("not allowed to read /x/"), http.StatusForbidden, "not allowed to read /x/"},
		{"a missing chamber names it", auth.Anonymous, fmt.Errorf("reading: %w", &storage.NotFoundError{Key: "/x/"}), http.StatusNotFound, (&storage.NotFoundError{Key: "/x/"}).Error()},
		{"a missing file says only so", auth.Anonymous, fmt.Errorf("open /var/x: %w", os.ErrNotExist), http.StatusNotFound, "Not Found"},
		{"a server error hides its cause", auth.Anonymous, errors.New("dial tcp 10.0.0.1: refused"), http.StatusInternalServerError, "Internal Server Error"},
		{"a 503 says when to retry", auth.Anonymous, withStatus(http.StatusServiceUnavailable, errors.New("try again later")), http.StatusServiceUnavailable, "try again later"},
		{"storage too slow, without its cause", auth.Anonymous, fmt.Errorf("dial tcp 10.0.0.1: %w", context.DeadlineExceeded), http.StatusServiceUnavailable, storageTimeoutMessage},
		{"a broken chamber, to one who may read it", auth.Anonymous, broken, http.StatusInternalServerError, broken.Error()},
		{"a broken chamber, to one who may not", below, broken, http.StatusInternalServerError, "Internal Server Error"},
		{"a write below a broken chamber, to one who may read it", auth.Anonymous, withStatus(http.StatusConflict, broken), http.StatusConflict, broken.Error()},
		{"a write below a broken chamber, to one who may not", below, withStatus(http.StatusConflict, broken), http.StatusConflict, hiddenChamberError},
		{"no principal", nil, withStatus(http.StatusConflict, broken), http.StatusConflict, hiddenChamberError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if tt.p != nil {
				ctx = auth.WithPrincipal(ctx, tt.p)
			}
			rec := httptest.NewRecorder()
			respondErr(ctx, rec, tt.err)
			if rec.Code != tt.status {
				t.Errorf("status %d, want %d", rec.Code, tt.status)
			}
			var body api.HTTPErrorAndDataResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Errors) != 1 || body.Errors[0] != tt.says || body.Data != nil {
				t.Errorf("body %s, want it to say only %q", rec.Body, tt.says)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type %q", ct)
			}
			if after := rec.Header().Get("Retry-After"); (after != "") != (tt.status == http.StatusServiceUnavailable) {
				t.Errorf("Retry-After %q with status %d, want one with a 503 only", after, tt.status)
			}
		})
	}
}

// TestChamberPath checks the path every chamber route reads, and the paths
// they all refuse.
func TestChamberPath(t *testing.T) {
	tests := []struct {
		target, want string
		ok           bool
	}{
		{"/v1/history/prod/eu", "/prod/eu/", true},
		{"/v1/history/", "/", true},
		{"/v1/history/_realm/keys/", "", false},
		{"/v1/history/prod/../_realm/", "", false},
	}
	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodGet, "http://x"+tt.target, nil)
		got, err := chamberPath(r, "/v1/history")
		if tt.ok != (err == nil) || (tt.ok && got != tt.want) {
			t.Errorf("%s: %q, %v; want %q, ok %v", tt.target, got, err, tt.want, tt.ok)
		}
		if err != nil && errorStatus(err) != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", tt.target, errorStatus(err))
		}
	}
}
