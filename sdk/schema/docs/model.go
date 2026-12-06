package docs

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
)

// The model of the two documents, as far as the page shows them. Decoding
// is strict (see decodeStrict): a field or keyword the model does not have
// is an error, so the page cannot quietly leave out part of a document.
// Objects whose order the authors chose (paths, properties, responses, …)
// are decoded in that order (see ordered).

// document is an OpenAPI document.
type document struct {
	OpenAPI    string            `json:"openapi"`
	Info       info              `json:"info"`
	Tags       []tag             `json:"tags"`
	Servers    []server          `json:"servers"`
	Security   []requirement     `json:"security"`
	Paths      ordered[pathItem] `json:"paths"`
	Components components        `json:"components"`
}

type info struct {
	Title       string   `json:"title"`
	Version     string   `json:"version"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	License     *license `json:"license"`
}

type license struct {
	Name       string `json:"name"`
	Identifier string `json:"identifier"`
	URL        string `json:"url"`
}

type tag struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type server struct {
	URL         string `json:"url"`
	Description string `json:"description"`
}

// requirement is one way to authenticate: the security schemes it needs,
// all of them; an empty requirement needs none.
type requirement map[string][]string

type pathItem struct {
	Parameters           []parameter         `json:"parameters"`
	Get                  *operation          `json:"get"`
	Put                  *operation          `json:"put"`
	Post                 *operation          `json:"post"`
	Patch                *operation          `json:"patch"`
	Delete               *operation          `json:"delete"`
	AdditionalOperations ordered[*operation] `json:"additionalOperations"`
}

// operations returns the item's operations by method, in the order the
// page lists them: the fixed methods, then the additional ones.
func (p pathItem) operations() []entry[*operation] {
	var ops []entry[*operation]
	for _, op := range []entry[*operation]{
		{"GET", p.Get}, {"PUT", p.Put}, {"POST", p.Post}, {"PATCH", p.Patch}, {"DELETE", p.Delete},
	} {
		if op.Value != nil {
			ops = append(ops, op)
		}
	}
	return append(ops, p.AdditionalOperations...)
}

type operation struct {
	OperationID string            `json:"operationId"`
	Tags        []string          `json:"tags"`
	Summary     string            `json:"summary"`
	Description string            `json:"description"`
	Parameters  []parameter       `json:"parameters"`
	RequestBody *requestBody      `json:"requestBody"`
	Responses   ordered[response] `json:"responses"`
	// Security is nil when the operation takes the document's.
	Security []requirement `json:"security"`
}

type parameter struct {
	Ref         string  `json:"$ref"`
	Name        string  `json:"name"`
	In          string  `json:"in"`
	Description string  `json:"description"`
	Required    bool    `json:"required"`
	Schema      *Schema `json:"schema"`
}

type requestBody struct {
	Description string             `json:"description"`
	Required    bool               `json:"required"`
	Content     ordered[mediaType] `json:"content"`
}

type response struct {
	Ref         string             `json:"$ref"`
	Description string             `json:"description"`
	Headers     ordered[header]    `json:"headers"`
	Content     ordered[mediaType] `json:"content"`
}

type header struct {
	Ref         string  `json:"$ref"`
	Description string  `json:"description"`
	Required    bool    `json:"required"`
	Schema      *Schema `json:"schema"`
}

// mediaType is one media type of a body: a Schema for the whole body, or an
// ItemSchema for each item of a sequence, such as each event of a stream.
type mediaType struct {
	Schema     *Schema `json:"schema"`
	ItemSchema *Schema `json:"itemSchema"`
}

type components struct {
	Schemas         ordered[*Schema]        `json:"schemas"`
	Parameters      ordered[parameter]      `json:"parameters"`
	Headers         ordered[header]         `json:"headers"`
	Responses       ordered[response]       `json:"responses"`
	SecuritySchemes ordered[securityScheme] `json:"securitySchemes"`
}

type securityScheme struct {
	Type        string `json:"type"`
	Scheme      string `json:"scheme"`
	In          string `json:"in"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Schema is a JSON Schema (draft 2020-12), with the keywords the documents
// use. A boolean schema (true allows anything) has Bool set.
type Schema struct {
	Bool *bool `json:"-"`

	// the root of a schema document
	Dialect string           `json:"$schema"`
	ID      string           `json:"$id"`
	Title   string           `json:"title"`
	Defs    ordered[*Schema] `json:"$defs"`

	Ref         string            `json:"$ref"`
	Description string            `json:"description"`
	Type        types             `json:"type"`
	Const       json.RawMessage   `json:"const"`
	Enum        []json.RawMessage `json:"enum"`
	Format      string            `json:"format"`
	Pattern     string            `json:"pattern"`

	Minimum          *float64 `json:"minimum"`
	Maximum          *float64 `json:"maximum"`
	ExclusiveMinimum *float64 `json:"exclusiveMinimum"`
	MinLength        *int     `json:"minLength"`
	MaxLength        *int     `json:"maxLength"`
	MinItems         *int     `json:"minItems"`
	MaxItems         *int     `json:"maxItems"`
	UniqueItems      bool     `json:"uniqueItems"`
	MinProperties    *int     `json:"minProperties"`

	Properties            ordered[*Schema] `json:"properties"`
	Required              []string         `json:"required"`
	AdditionalProperties  *Schema          `json:"additionalProperties"`
	UnevaluatedProperties *Schema          `json:"unevaluatedProperties"`
	PropertyNames         *Schema          `json:"propertyNames"`
	Items                 *Schema          `json:"items"`

	OneOf []*Schema `json:"oneOf"`
	AnyOf []*Schema `json:"anyOf"`
	AllOf []*Schema `json:"allOf"`
	Not   *Schema   `json:"not"`
	If    *Schema   `json:"if"`
	Then  *Schema   `json:"then"`

	ContentMediaType string  `json:"contentMediaType"`
	ContentSchema    *Schema `json:"contentSchema"`
}

// UnmarshalJSON decodes a schema object, or a boolean schema, strictly.
func (s *Schema) UnmarshalJSON(b []byte) error {
	switch string(bytes.TrimSpace(b)) {
	case "true", "false":
		v := string(bytes.TrimSpace(b)) == "true"
		*s = Schema{Bool: &v}
		return nil
	}
	type plain Schema
	return decodeStrict(b, (*plain)(s))
}

// types is a schema's type keyword: one type, or a list of them.
type types []string

func (t *types) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*t = types{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(t))
}

// entry is one member of a JSON object.
type entry[T any] struct {
	Name  string
	Value T
}

// ordered is a JSON object decoded in the order its members are written.
type ordered[T any] []entry[T]

func (o *ordered[T]) UnmarshalJSON(b []byte) error {
	dec := jsontext.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.ReadToken(); err != nil {
		return err
	} else if tok.Kind() != '{' {
		return fmt.Errorf("want an object, not %s", tok.Kind())
	}
	*o = (*o)[:0]
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		name := tok.String()
		raw, err := dec.ReadValue()
		if err != nil {
			return err
		}
		var v T
		if err := decodeStrict(raw, &v); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		*o = append(*o, entry[T]{name, v})
	}
	_, err := dec.ReadToken()
	return err
}

// get returns the member named name.
func (o ordered[T]) get(name string) (T, bool) {
	for _, e := range o {
		if e.Name == name {
			return e.Value, true
		}
	}
	var zero T
	return zero, false
}

// decodeStrict decodes b into v, refusing fields v does not have.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// errUnsupported is the error for what the page has no way to show: a
// field or keyword the model does not have, or a form of one it cannot
// put into words.
var errUnsupported = errors.New("the API reference does not render this: teach sdk/schema/docs")
