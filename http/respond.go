package http

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/utils"
)

func createResponseWithErrors(data json.RawMessage, errors []string) api.HTTPErrorAndDataResponse {
	response := api.HTTPErrorAndDataResponse{}
	if data != nil {
		response.Data = data
	}
	if len(errors) > 0 {
		response.Errors = errors
	}

	return response
}

// A handler answers a request that succeeded with one of the handle
// functions below. None takes a status, so that no handler picks a failure's
// by hand: a failed request is answered with respondErr.

// handleNoContent responds 204.
func handleNoContent(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
}

// handleCreated responds 201 with no data.
func handleCreated(w http.ResponseWriter) {
	respondJSON(w, http.StatusCreated, nil)
}

// handleOkJSON responds 200 with v as the response's data, or 500 if v
// cannot be marshaled.
func handleOkJSON(ctx context.Context, w http.ResponseWriter, v any) {
	respondData(ctx, w, http.StatusOK, v)
}

// handleCreatedJSON responds 201 with v as the response's data, or 500 if v
// cannot be marshaled.
func handleCreatedJSON(ctx context.Context, w http.ResponseWriter, v any) {
	respondData(ctx, w, http.StatusCreated, v)
}

// handleOkRaw responds 200 with data, which is JSON already, as the
// response's data.
func handleOkRaw(w http.ResponseWriter, data json.RawMessage) {
	respondJSON(w, http.StatusOK, createResponseWithErrors(data, nil))
}

func respondData(ctx context.Context, w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		respondErr(ctx, w, err)
		return
	}
	respondJSON(w, status, createResponseWithErrors(raw, nil))
}

func respondJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = utils.WriteInterfaceWith(w, body, true)
}

// respondProbe answers a health probe, which reads the status and no
// envelope: 200 when healthy, 503 otherwise, with text as a line.
func respondProbe(w http.ResponseWriter, healthy bool, text string) {
	status := http.StatusOK
	if !healthy {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text + "\n"))
}
