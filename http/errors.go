package http

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// statusError is an error whose response carries status, whatever the error
// it wraps would map to (see errorStatus).
type statusError struct {
	status int
	err    error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

// withStatus returns err, to be answered with status.
func withStatus(status int, err error) error {
	return &statusError{status: status, err: err}
}

// errMethodNotAllowed refuses a method a route does not serve.
var errMethodNotAllowed = withStatus(http.StatusMethodNotAllowed, errors.New(http.StatusText(http.StatusMethodNotAllowed)))

// forbiddenError refuses a request the principal may not make.
type forbiddenError struct{ msg string }

func (e *forbiddenError) Error() string { return e.msg }

// forbiddenf returns a forbiddenError saying why.
func forbiddenf(format string, args ...any) error {
	return &forbiddenError{msg: fmt.Sprintf(format, args...)}
}

// bodyError returns the error to answer a request whose body could not be
// read with err: 408 when it did not arrive in time, 413 when it was too
// large, else 400.
func bodyError(err error) error {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		return withStatus(http.StatusRequestTimeout, errors.New("the request body did not arrive in time"))
	case errors.As(err, &tooLarge):
		return withStatus(http.StatusRequestEntityTooLarge, fmt.Errorf("request body must be at most %d bytes", tooLarge.Limit))
	}
	return withStatus(http.StatusBadRequest, err)
}

// storageTimeoutMessage is what the caller of a request that ran out of time
// is told.
const storageTimeoutMessage = "the storage did not answer in time; if this was a change, it may have been made"

// statusClientLeft is the status recorded for a request that failed because
// its client left, as nginx does. No client is there to receive it.
const statusClientLeft = 499

// recordedStatus returns the status to log and count for a request that failed
// with err: status, or statusClientLeft in place of a server error that is
// only the client's leaving.
func recordedStatus(ctx context.Context, status int, err error) int {
	if status >= http.StatusInternalServerError && errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled) {
		return statusClientLeft
	}
	return status
}

// errorStatus returns the status of the response to a request that failed
// with err: the status err carries (withStatus), else the status of the
// first of these it is: a refusal of the principal (403), a write's failed
// precondition (412), a request that cannot be served as made (400), a
// change made under it, or an access change the access log refuses (409), a
// missing chamber or record (404), a value too large to store or read (413), a
// deadline that passed (503). Anything else, a chamber that cannot be parsed
// included, is a server error (500). It is 200 when err is nil.
func errorStatus(err error) int {
	var se *statusError
	var fe *forbiddenError
	var pf *preconditionError
	var sealed *sealedError
	var ce *constraintError
	var nf *storage.NotFoundError
	switch {
	case err == nil:
		return http.StatusOK
	case errors.As(err, &se):
		return se.status
	case errors.As(err, &fe):
		return http.StatusForbidden
	case errors.As(err, &pf):
		return http.StatusPreconditionFailed
	case errors.As(err, &sealed), errors.As(err, &ce),
		errors.Is(err, errPatchMissing), errors.Is(err, errDeleteEverything),
		errors.Is(err, storage.ErrInvalidPath), errors.Is(err, auth.ErrInvalidKeyRequest),
		errors.Is(err, auth.ErrInvalidNamedUser), errors.Is(err, auth.ErrInvalidGrant):
		return http.StatusBadRequest
	case errors.Is(err, storage.ErrConflict), errors.Is(err, auth.ErrAccessChangesRefused), errors.Is(err, auth.ErrNothingToRepair),
		errors.Is(err, auth.ErrNothingToConfirm):
		return http.StatusConflict
	case errors.As(err, &nf), errors.Is(err, os.ErrNotExist):
		return http.StatusNotFound
	case errors.Is(err, storage.ErrTooLarge), errors.Is(err, storage.ErrSubtreeTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// hiddenChamberError is what principals that may not read a chamber that
// cannot be parsed are told instead of why.
const hiddenChamberError = "a chamber it inherits from cannot be parsed"

// hiddenLayerError is what a lineage says of a parent chamber that cannot be
// parsed to principals that may not read it, instead of why.
const hiddenLayerError = "the chamber cannot be parsed"

// mayKnowWhy reports whether p may be told err, why a read failed or a view
// cannot be built: unless it names a chamber that cannot be parsed, which p
// may not read.
func mayKnowWhy(p *auth.Principal, err error) bool {
	var ce *storage.ChamberError
	return !errors.As(err, &ce) || p.CanRead(ce.Path)
}

// visibleError returns what p may be told of err, why a view cannot be
// built (see mayKnowWhy).
func visibleError(p *auth.Principal, err error) string {
	if !mayKnowWhy(p, err) {
		return hiddenChamberError
	}
	return err.Error()
}

// errorMessage returns what p is told of err, which a response with status
// answers. Why a chamber cannot be parsed is told only to those who may read
// it, so that it can be fixed; others are told only that one cannot be (see
// mayKnowWhy), or nothing beyond the status of a server error. Other server
// errors, which can hold storage internals, say only their status, save 503,
// which says when to retry.
func errorMessage(p *auth.Principal, status int, err error) string {
	var nf *storage.NotFoundError
	var ce *storage.ChamberError
	serverError := status >= http.StatusInternalServerError && status != http.StatusServiceUnavailable
	switch {
	case errors.As(err, &ce) && !mayKnowWhy(p, err):
		if serverError {
			return http.StatusText(status)
		}
		return hiddenChamberError
	case errors.As(err, &ce):
		return err.Error()
	case errors.As(err, &nf):
		return nf.Error()
	case serverError, errors.Is(err, os.ErrNotExist):
		return http.StatusText(status)
	case errors.Is(err, context.DeadlineExceeded):
		return storageTimeoutMessage
	}
	return err.Error()
}

// respondErr responds to a request that failed with err, before its
// response started: with errorStatus(err), and what the request's principal
// may be told of err (errorMessage). It marks the request's span as failed,
// counts the error, and notes err for the request's access log line, which
// logs server errors in full (see noteFailure). A 503 carries Retry-After, the
// caller's when it set one.
func respondErr(ctx context.Context, w http.ResponseWriter, err error) {
	status := errorStatus(err)
	msg := errorMessage(auth.FromContext(ctx), status, err)
	status = recordedStatus(ctx, status, err)
	if h := w.Header(); status == http.StatusServiceUnavailable && h.Get("Retry-After") == "" {
		h.Set("Retry-After", "5")
	}
	trace.SpanFromContext(ctx).SetStatus(codes.Error, err.Error())
	noteFailure(ctx, status, err)
	writeError(ctx, w, status, msg)
}

// writeError writes an error response with status saying msg, and counts it.
// Handlers respond with respondErr, which decides both.
func writeError(ctx context.Context, w http.ResponseWriter, status int, msg string) {
	errorCounter.Add(ctx, 1, metric.WithAttributes(attribute.Int("http.status_code", status)))
	respondJSON(w, status, api.HTTPErrorAndDataResponse{Errors: []string{msg}})
}

func chamberPath(r *http.Request, prefix string) (string, error) {
	path := logicalPath(r, prefix)
	trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("realm.server.logicalPath", path))
	if storage.IsReservedPath(path) {
		return path, withStatus(http.StatusBadRequest, fmt.Errorf("paths under %q are reserved", storage.ReservedPrefix))
	}
	if err := storage.ValidateChamberPath(path); err != nil {
		return path, withStatus(http.StatusBadRequest, err)
	}
	return path, nil
}
