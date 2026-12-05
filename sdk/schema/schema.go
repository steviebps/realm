// Package schema holds realm's API contract, for the server to serve and
// for tests to check against: the wire schema (realm.schema.json), a JSON
// Schema of the JSON types realm reads and writes, and the OpenAPI document
// (openapi.json), which describes the HTTP API and refers to the wire
// schema's types by relative reference.
package schema

import _ "embed"

// Wire is the wire schema, realm.schema.json: a JSON Schema (draft 2020-12)
// of the JSON types realm writes and its writes accept.
//
//go:embed realm.schema.json
var Wire []byte

// OpenAPI is the OpenAPI document of the HTTP API, openapi.json. Its
// schemas refer to the wire schema as "realm.schema.json", relative to the
// document, so the two are served side by side.
//
//go:embed openapi.json
var OpenAPI []byte

// The names the two are served by, side by side, so the OpenAPI document's
// relative references resolve.
const (
	WireFile    = "realm.schema.json"
	OpenAPIFile = "openapi.json"
)
