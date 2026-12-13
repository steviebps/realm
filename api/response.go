package api

import "encoding/json"

type HTTPErrorResponse struct {
	Errors []string `json:"errors"`
}

type HTTPResponse struct {
	Data json.RawMessage `json:"data"`
}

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

// OnBehalfOfHeader names the request header with which a chamber write
// (POST, PATCH, or DELETE of /v1/chambers/…) names the user it is made for.
// History records the user beside the caller, as the caller's claim: realm
// verifies nothing. With authentication on, only a delegate key may send it
// (see auth.Principal.CanNameUser); with it off, any caller may. Other
// requests ignore it. Go clients send it with client.WithOnBehalfOf.
const OnBehalfOfHeader = "X-Realm-On-Behalf-Of"
