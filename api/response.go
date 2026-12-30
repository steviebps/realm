// Package api holds what realm's server and its clients share of the HTTP
// API: the envelope of its responses, and the names of its headers.
package api

import "encoding/json"

// HTTPErrorResponse is the envelope of a response to a request that failed,
// for a client that reads only its errors.
type HTTPErrorResponse struct {
	Errors []string `json:"errors"`
}

// HTTPResponse is the envelope of a response to a request that succeeded,
// for a client that reads only its data.
type HTTPResponse struct {
	Data json.RawMessage `json:"data"`
}

// HTTPErrorAndDataResponse is the envelope of an API response: Data holds
// the result of a request that succeeded, and Errors says why one failed.
// The server fills one of them, never both.
type HTTPErrorAndDataResponse struct {
	Data   json.RawMessage `json:"data,omitempty"`
	Errors []string        `json:"errors,omitempty"`
}

// RevisionHeader names the response header that carries the storage revision
// of a chamber read or an evaluation: the highest revision among the chamber
// and the parents its inherited view merges. Watch streams carry the same
// revision as each event's id. It is absent when the storage does not track
// revisions (only transactional backends do).
const RevisionHeader = "X-Realm-Revision"

// PositionHeader names the response header of a subtree read that says how
// far through the storage's changes the views it holds are complete. A client
// sends the value back, as it was given, in the since query parameter of a
// subtree watch, which then sends only what changed after it. It is absent
// when the server cannot resume streams, or does not know yet how far it has
// heard of the storage's changes.
const PositionHeader = "X-Realm-Position"

// OnBehalfOfHeader names the request header with which a chamber write
// (POST, PATCH, or DELETE of /v1/chambers/…) names the user it is made for.
// History records the user beside the caller, as the caller's claim: realm
// verifies nothing. With authentication on, only a delegate key may send it
// (see auth.Principal.CanNameUser); with it off, any caller may. Other
// requests ignore it. Go clients send it with client.WithOnBehalfOf.
const OnBehalfOfHeader = "X-Realm-On-Behalf-Of"
