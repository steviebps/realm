package docs

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/steviebps/realm/sdk/schema"
)

// TestRenderContract renders the server's contract: every operation and
// type has its part of the page, every link within the page lands on one,
// and the page runs no script and has no style but the one StyleHash allows.
func TestRenderContract(t *testing.T) {
	page, err := Render(schema.OpenAPI, schema.Wire)
	if err != nil {
		t.Fatal(err)
	}
	html := string(page)

	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(` id="([^"]+)"`).FindAllStringSubmatch(html, -1) {
		ids[m[1]] = true
	}
	var doc document
	var wire jsonSchema
	if err := decode(schema.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	if err := decode(schema.Wire, &wire); err != nil {
		t.Fatal(err)
	}
	// decoding refuses a method the model does not have, so these are all
	var want []string
	for _, item := range doc.Paths {
		for _, op := range item.Value.operations() {
			want = append(want, op.Value.OperationID)
		}
	}
	for _, item := range doc.Webhooks {
		for _, op := range item.Value.operations() {
			want = append(want, op.Value.OperationID)
		}
	}
	for _, s := range doc.Components.Schemas {
		want = append(want, "schema-"+s.Name)
	}
	for _, s := range wire.Defs {
		want = append(want, "wire-"+s.Name)
	}
	if len(want) < 60 {
		t.Fatalf("found only %d operations and types in the documents", len(want))
	}
	for _, id := range want {
		if !ids[id] {
			t.Errorf("the page has no part with id %q", id)
		}
	}

	for _, m := range regexp.MustCompile(`href="#([^"]*)"`).FindAllStringSubmatch(html, -1) {
		if !ids[m[1]] {
			t.Errorf("the link to #%s lands nowhere", m[1])
		}
	}

	if strings.Contains(html, "<script") || regexp.MustCompile(` on[a-z]+=`).MatchString(html) {
		t.Error("the page has a script")
	}
	styles := regexp.MustCompile(`(?s)<style>(.*?)</style>`).FindAllStringSubmatch(html, -1)
	if len(styles) != 1 || strings.Contains(html, " style=") {
		t.Fatalf("the page has %d style elements (and style attributes: %t), want one", len(styles), strings.Contains(html, " style="))
	}
	if styles[0][1] != style {
		t.Error("the style element is not the style StyleHash is the hash of")
	}
}

// TestSchemaLines checks how schemas are put into words on a line.
func TestSchemaLines(t *testing.T) {
	r := &renderer{
		doc:  &document{Components: components{Schemas: ordered[*jsonSchema]{{"Errors", &jsonSchema{}}}}},
		wire: &jsonSchema{Defs: ordered[*jsonSchema]{{"Flag", &jsonSchema{}}}},
	}
	for _, tt := range []struct{ schema, want string }{
		{`{"type": "string"}`, "string"},
		{`{"type": ["array", "null"], "items": {"type": "string"}}`, "array of string or null"},
		{`{"type": "array", "items": {"$ref": "realm.schema.json#/$defs/Flag"}, "minItems": 1}`, "array of Flag, at least 1 item"},
		{`{"type": "array", "items": {"type": "string", "pattern": "^v"}}`, "array of string, each item matches ^v"},
		{`{"type": "object", "additionalProperties": {"$ref": "#/components/schemas/Errors"}}`, "map of Errors"},
		{`{"type": "object", "additionalProperties": {"type": "object", "additionalProperties": {"type": "string"}}}`, "map of map of string"},
		{`{"oneOf": [{"$ref": "#/components/schemas/Errors"}, {"type": "null"}]}`, "Errors or null"},
		{`{"enum": ["ok", "missing"]}`, `one of "ok", "missing"`},
		{`{"type": "string", "enum": ["a"]}`, `string, one of "a"`},
		{`{"const": "chamber"}`, `"chamber"`},
		{`{"type": "integer", "minimum": 1, "maximum": 100}`, "integer, ≥ 1, ≤ 100"},
		{`{"type": "number", "exclusiveMinimum": 0}`, "number, > 0"},
		{`{"type": "string", "minLength": 1, "maxLength": 64}`, "string, at least 1 character, at most 64 characters"},
		{`{"type": "string", "format": "date-time"}`, "string, format date-time"},
		{`{"type": "array", "items": {"type": "string"}, "uniqueItems": true}`, "array of string, no duplicates"},
		{`{"type": "object", "minProperties": 1}`, "object, at least 1 property"},
		{`{"propertyNames": {"enum": ["type", "enum"]}}`, `property names: one of "type", "enum"`},
		{`{"type": "object", "oneOf": [{"required": ["rules"]}, {"required": ["error"]}]}`, "object, has exactly one of rules, error"},
		{`{"type": "string", "contentMediaType": "application/json", "contentSchema": {"$ref": "#/components/schemas/Errors"}}`, "string, application/json of Errors"},
		{`{"type": "string", "not": {"anyOf": [{"const": "default"}, {"pattern": "^#"}]}}`, `string, not allowed: "default" or matches ^#`},
		{`{"not": {"type": "null"}}`, "not allowed: null"},
		{`{"description": "anything"}`, "any value"},
		{`true`, "any value"},
		{`{"allOf": [{"$ref": "#/components/schemas/Errors"}], "properties": {"path": true, "extra": {"type": "integer"}}}`, "Errors, with the properties below as well"},
	} {
		var s jsonSchema
		if err := decode([]byte(tt.schema), &s); err != nil {
			t.Fatalf("%s: %v", tt.schema, err)
		}
		v := r.schema(&s)
		if r.err != nil {
			t.Fatalf("%s: %v", tt.schema, r.err)
		}
		if got := text(string(v.Line())); got != tt.want {
			t.Errorf("%s = %q, want %q", tt.schema, got, tt.want)
		}
	}
}

// TestConditions checks that an if/then reads as when the if's property
// values hold, what the then says.
func TestConditions(t *testing.T) {
	r := &renderer{doc: &document{}, wire: &jsonSchema{}}
	var s jsonSchema
	if err := decode([]byte(`{
		"type": "object",
		"properties": {"op": {"type": "string"}, "values": {"type": "array"}},
		"if": {"required": ["op"], "properties": {"op": {"enum": ["semverGte", "semverLte"]}}},
		"then": {"properties": {"values": {"maxItems": 1}}}
	}`), &s); err != nil {
		t.Fatal(err)
	}
	v := r.schema(&s)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(v.Conditions) != 1 {
		t.Fatalf("%d conditions, want 1", len(v.Conditions))
	}
	c := v.Conditions[0]
	if got := text(string(c.When)); got != `op is "semverGte" or "semverLte"` {
		t.Errorf("when %q", got)
	}
	if len(c.Then.Fields) != 1 || c.Then.Fields[0].Name != "values" || text(string(c.Then.Fields[0].Schema.Line())) != "at most 1 item" {
		t.Errorf("then %+v", c.Then)
	}
	// only the properties' fields are kept, with the ones that are only
	// required in the if
	if len(v.Fields) != 2 || v.Fields[0].Name != "op" || v.Fields[1].Name != "values" {
		t.Errorf("fields %+v, want op and values, in order", v.Fields)
	}
}

// TestMarkdown checks the subset of markdown the descriptions use.
func TestMarkdown(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"Reads a chamber.", "<p>Reads a chamber.</p>"},
		{"One.\n\nTwo,\nstill two.", "<p>One.</p><p>Two, still two.</p>"},
		{"It depends:\n\n- `a`: one;\n- b & c.", "<p>It depends:</p><ul><li><code>a</code>: one;</li><li>b &amp; c.</li></ul>"},
		{"The token `realm_<id>_<secret>`.", "<p>The token <code>realm_&lt;id&gt;_&lt;secret&gt;</code>.</p>"},
		{"", ""},
	} {
		got, err := markdown(tt.in)
		if err != nil || string(got) != tt.want {
			t.Errorf("markdown(%q) = %q, %v, want %q", tt.in, got, err, tt.want)
		}
	}
	for _, in := range []string{
		"See [the docs](https://example.com).",
		"It is **bold**.",
		"A <b>tag</b>.",
		"# A heading",
		"1. first",
		"An `unclosed span.",
		"Text\n- and an item",
	} {
		if _, err := markdown(in); !errors.Is(err, errUnsupported) {
			t.Errorf("markdown(%q) = %v, want an error", in, err)
		}
	}
}

// TestRenderRefuses checks that what the page cannot show fails the render
// rather than going missing from the page.
func TestRenderRefuses(t *testing.T) {
	const wire = `{"$defs": {"Flag": {"type": "object"}}, "$ref": "#/$defs/Flag"}`
	doc := func(op, schemas string) string {
		return `{"openapi": "3.2.0", "info": {"title": "t", "version": "1"},
			"tags": [{"name": "a"}],
			"paths": {"/x": {"get": ` + op + `}},
			"components": {"schemas": ` + schemas + `}}`
	}
	const op = `{"operationId": "x", "tags": ["a"], "responses": {"200": {"description": "ok"}}}`
	if _, err := Render([]byte(doc(op, `{}`)), []byte(wire)); err != nil {
		t.Fatalf("a minimal document: %v", err)
	}
	webhook := func(fields string) string {
		return `{"webhooks": {"w": {"post": {"operationId": "w", "responses": {}, ` + fields + `}}},` + doc(op, `{}`)[1:]
	}
	if _, err := Render([]byte(webhook(`"security": []`)), []byte(wire)); err != nil {
		t.Fatalf("a webhook: %v", err)
	}
	for name, tt := range map[string]struct{ openapi, wire string }{
		"an unknown keyword":        {doc(op, `{"A": {"type": "array", "maxContains": 2}}`), wire},
		"an unknown wire keyword":   {doc(op, `{}`), `{"$defs": {"Flag": {"dependentRequired": {}}}}`},
		"an unknown field":          {doc(`{"operationId": "x", "tags": ["a"], "callbacks": {}, "responses": {}}`, `{}`), wire},
		"a reference to nothing":    {doc(op, `{"A": {"$ref": "#/components/schemas/B"}}`), wire},
		"a wire reference":          {doc(op, `{"A": {"$ref": "realm.schema.json#/$defs/Rule"}}`), wire},
		"an undeclared tag":         {doc(`{"operationId": "x", "tags": ["b"], "responses": {}}`, `{}`), wire},
		"an untagged operation":     {doc(`{"operationId": "x", "responses": {}}`, `{}`), wire},
		"a markdown link":           {doc(`{"operationId": "x", "tags": ["a"], "description": "[a](b)", "responses": {}}`, `{}`), wire},
		"an if on more than values": {doc(op, `{"A": {"if": {"minProperties": 1}, "then": {}}}`), wire},
		"an allOf of a schema":      {doc(op, `{"A": {"allOf": [{"type": "string"}]}}`), wire},
		"a webhook with security":   {webhook(`"security": [{"apiKey": []}]`), wire},
		"a webhook without":         {webhook(`"summary": "w"`), wire},
		"a tagged webhook":          {webhook(`"security": [], "tags": ["a"]`), wire},
		"a shared anchor":           {doc(`{"operationId": "schema-A", "tags": ["a"], "responses": {}}`, `{"A": {}}`), wire},
	} {
		if _, err := Render([]byte(tt.openapi), []byte(tt.wire)); !errors.Is(err, errUnsupported) {
			t.Errorf("%s: %v, want the API reference to refuse it", name, err)
		}
	}
}

// text is HTML's text, its entities decoded.
func text(html string) string {
	s := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(html, "")
	return strings.NewReplacer("&gt;", ">", "&lt;", "<", "&amp;", "&", "&#34;", `"`, "&quot;", `"`).Replace(s)
}
