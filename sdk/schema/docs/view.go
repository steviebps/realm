package docs

import (
	"fmt"
	"html/template"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// page is what the template shows.
type page struct {
	Title          string
	Version        string
	OpenAPIVersion string
	Summary        string
	Description    template.HTML
	License        string
	Servers        []serverView
	Schemes        []schemeView
	DefaultAuth    template.HTML
	Tags           []tagView
	Webhooks       []operationView
	Types          []typeView
	Wire           wireView
	Style          template.CSS
}

type serverView struct {
	URL         string
	Description template.HTML
}

type schemeView struct {
	Anchor      string
	Name        string
	Kind        template.HTML
	Description template.HTML
}

type tagView struct {
	Anchor      string
	Name        string
	Description template.HTML
	Operations  []operationView
}

// operationView is an operation, or a webhook, whose Path is its name and
// which has no Auth or Curl: the server calls it.
type operationView struct {
	Anchor      string
	Method      string
	Path        string
	Summary     string
	Description template.HTML
	// Auth says what credentials the operation takes.
	Auth       template.HTML
	Parameters []fieldView
	Body       *bodyView
	Responses  []responseView
	Curl       string
}

type bodyView struct {
	Required    bool
	Description template.HTML
	Media       []mediaView
}

// responseView is a response. Class is its status's: s2 for 2XX, s4 for
// 4XX, …; Success, that it is 2XX or 3XX.
type responseView struct {
	Status      string
	Class       string
	Success     bool
	Description template.HTML
	Headers     []fieldView
	Media       []mediaView
}

// mediaView is one media type of a body: its schema, or for a stream the
// schema of each of its items (Stream). Schema is nil for a body the
// document does not describe.
type mediaView struct {
	Type   string
	Stream bool
	Schema *schemaView
}

type typeView struct {
	Anchor string
	Name   string
	Schema schemaView
}

type wireView struct {
	Title       string
	Description template.HTML
	Root        template.HTML
	Types       []typeView
}

// fieldView is a named value: a property, parameter, or header. In says
// where a parameter goes.
type fieldView struct {
	Name     string
	In       string
	Required bool
	Schema   schemaView
}

// schemaView is a schema put into words: a Summary of its type (such as
// "array of Flag"), Facts about its values, and the parts too large for a
// line, each shown below it.
type schemaView struct {
	Summary     template.HTML
	Description template.HTML
	Facts       []template.HTML
	Fields      []fieldView
	// Closed says that the object has no properties but Fields.
	Closed bool
	// Others is the schema of the values of any other property (a map's
	// values), Items of an array's items, and Content of the JSON a string
	// holds, when they are too large to summarize.
	Others  *schemaView
	Items   *schemaView
	Content *schemaView
	// Variants are the schemas of oneOf ("one of") or anyOf ("any of").
	VariantsLabel string
	Variants      []schemaView
	Conditions    []conditionView
}

// conditionView is an if/then: When, the value Then describes.
type conditionView struct {
	When template.HTML
	Then schemaView
}

// Simple reports whether v fits on a line: a summary and facts only.
func (v schemaView) Simple() bool {
	return v.Description == "" && !v.hasParts()
}

// hasParts reports whether v has parts shown below its line.
func (v schemaView) hasParts() bool {
	return len(v.Fields) > 0 || v.Others != nil || v.Items != nil || v.Content != nil ||
		len(v.Variants) > 0 || len(v.Conditions) > 0
}

// Line is v on one line: its summary and facts.
func (v schemaView) Line() template.HTML {
	parts := []string{}
	if v.Summary != "" {
		parts = append(parts, string(v.Summary))
	}
	for _, f := range v.Facts {
		parts = append(parts, string(f))
	}
	return template.HTML(strings.Join(parts, ", "))
}

// renderer builds the page from the two documents. It keeps the first
// error, so the building code reads straight through.
type renderer struct {
	doc  *document
	wire *jsonSchema
	// where names the part being rendered, for errors; inWire, that it is
	// part of the wire schema, which references are relative to
	where  string
	inWire bool
	// anchors are the ids of the page's parts, each made once (anchor)
	anchors map[string]bool
	err     error
}

func (r *renderer) fail(err error) {
	if r.err == nil {
		r.err = fmt.Errorf("%s: %w", r.where, err)
	}
}

// check is h, recording err (as from markdown or inline).
func (r *renderer) check(h template.HTML, err error) template.HTML {
	if err != nil {
		r.fail(err)
	}
	return h
}

// anchor is the id of the part of the page that shows name, of a kind
// (auth, tag, schema, or wire; an operation's id is its operationId, of
// kind ""). An id made twice is an error: a link could not tell the parts
// apart.
func (r *renderer) anchor(kind, name string) string {
	id := anchorID(kind, name)
	if name == "" || r.anchors[id] {
		r.fail(fmt.Errorf("%w: the anchor %q is empty or used twice", errUnsupported, id))
	}
	r.anchors[id] = true
	return id
}

func anchorID(kind, name string) string {
	if kind == "" {
		return name
	}
	return kind + "-" + name
}

// anchorLink is a link to the part anchor makes of kind and name.
func anchorLink(kind, name string) template.HTML {
	return template.HTML(`<a href="#` + template.HTMLEscapeString(anchorID(kind, name)) + `">` + string(code(name)) + `</a>`)
}

// link is a link to the type ref refers to, from the document being
// rendered: one of the OpenAPI document's schemas, or one of the wire
// schema's $defs.
func (r *renderer) link(ref string) template.HTML {
	wirePrefix := "realm.schema.json#/$defs/"
	if r.inWire {
		wirePrefix = "#/$defs/"
	}
	var kind, name string
	var ok bool
	switch {
	case !r.inWire && strings.HasPrefix(ref, "#/components/schemas/"):
		kind, name = "schema", strings.TrimPrefix(ref, "#/components/schemas/")
		_, ok = r.doc.Components.Schemas.get(name)
	case strings.HasPrefix(ref, wirePrefix):
		kind, name = "wire", strings.TrimPrefix(ref, wirePrefix)
		_, ok = r.wire.Defs.get(name)
	}
	if !ok {
		r.fail(fmt.Errorf("%w: the reference %q", errUnsupported, ref))
	}
	return anchorLink(kind, name)
}

// field is a named value: its schema, with description (when it has one)
// in place of the schema's.
func (r *renderer) field(name, in string, required bool, description string, s *jsonSchema) fieldView {
	v := r.schema(s)
	if description != "" {
		v.Description = r.check(markdown(description))
	}
	return fieldView{Name: name, In: in, Required: required, Schema: v}
}

// schema puts s into words.
func (r *renderer) schema(s *jsonSchema) schemaView {
	if s == nil {
		return schemaView{Summary: "any value"}
	}
	if s.Bool != nil {
		if *s.Bool {
			return schemaView{Summary: "any value"}
		}
		return schemaView{Summary: "nothing"}
	}
	v := schemaView{Description: r.check(markdown(s.Description))}
	var summary []string
	if s.Ref != "" {
		summary = append(summary, string(r.link(s.Ref)))
	}

	// a schema without a type says nothing of one (its properties describe
	// an object only if it is one), except that items need an array
	kinds := []string(s.Type)
	if len(kinds) == 0 && s.Items != nil {
		kinds = []string{"array"}
	}
	// other properties' values: a map's, on its line, or else below
	others := s.AdditionalProperties
	if others != nil && others.Bool != nil {
		others = nil
	}
	mapped := false
	for _, kind := range kinds {
		switch kind {
		case "array":
			summary = append(summary, r.nested(&v, "array", "each item ", s.Items, &v.Items))
		case "object":
			if len(s.Properties) == 0 && others != nil && s.PropertyNames == nil {
				summary = append(summary, r.nested(&v, "map", "each value ", others, &v.Others))
				mapped = true
			} else {
				summary = append(summary, "object")
			}
		default:
			summary = append(summary, kind)
		}
	}

	switch {
	case s.Const != nil && len(summary) == 0:
		summary = append(summary, codes(s.Const)[0])
	case s.Const != nil:
		v.Facts = append(v.Facts, template.HTML("always "+codes(s.Const)[0]))
	}
	if s.Enum != nil {
		if one := "one of " + strings.Join(codes(s.Enum...), ", "); len(summary) == 0 {
			summary = append(summary, one)
		} else {
			v.Facts = append(v.Facts, template.HTML(one))
		}
	}
	v.Facts = append(v.Facts, facts(s)...)

	if s.PropertyNames != nil {
		names := r.schema(s.PropertyNames)
		if !names.Simple() {
			r.fail(fmt.Errorf("%w: propertyNames beyond a line", errUnsupported))
		}
		v.Facts = append(v.Facts, "property names: "+names.Line())
	}
	if s.ContentMediaType != "" || s.ContentSchema != nil {
		media := s.ContentMediaType
		if media == "" {
			media = "content"
		}
		v.Facts = append(v.Facts, template.HTML(r.nested(&v, string(code(media)), "", s.ContentSchema, &v.Content)))
	}

	// the properties; with an allOf of references, properties that are only
	// true are the references' own, listed so unevaluatedProperties allows
	// them
	refs := slices.ContainsFunc(s.AllOf, func(a *jsonSchema) bool { return a.Ref != "" })
	for _, p := range s.Properties {
		if refs && p.Value.Bool != nil && *p.Value.Bool {
			continue
		}
		v.Fields = append(v.Fields, fieldView{Name: p.Name, Required: slices.Contains(s.Required, p.Name), Schema: r.schema(p.Value)})
	}
	if len(s.Properties) == 0 && len(s.Required) > 0 {
		v.Facts = append(v.Facts, template.HTML("has "+strings.Join(codes(s.Required...), " and ")))
	}
	if others != nil && !mapped {
		view := r.schema(others)
		v.Others = &view
	}
	v.Closed = isFalse(s.AdditionalProperties) || isFalse(s.UnevaluatedProperties)
	if s.UnevaluatedProperties != nil && !isFalse(s.UnevaluatedProperties) {
		r.fail(fmt.Errorf("%w: unevaluatedProperties other than false", errUnsupported))
	}

	// allOf: the references it includes, and conditions
	for _, a := range s.AllOf {
		switch {
		case a.Ref != "" && onlyHas(a, jsonSchema{Ref: a.Ref}):
			summary = append(summary, string(r.link(a.Ref)))
		case a.If != nil:
			v.Conditions = append(v.Conditions, r.condition(a))
		default:
			r.fail(fmt.Errorf("%w: an allOf member other than a reference or an if/then", errUnsupported))
		}
	}
	if refs && len(v.Fields) > 0 {
		v.Facts = append(v.Facts, "with the properties below as well")
	}
	if s.If != nil {
		v.Conditions = append(v.Conditions, r.condition(s))
	}

	for _, set := range []struct {
		label, joiner string
		schemas       []*jsonSchema
	}{{"One of", "exactly one of", s.OneOf}, {"Any of", "at least one of", s.AnyOf}} {
		if set.schemas == nil {
			continue
		}
		// variants that only require properties: which are present
		if names, ok := requiredOnly(set.schemas); ok {
			v.Facts = append(v.Facts, template.HTML("has "+set.joiner+" "+strings.Join(codes(names...), ", ")))
			continue
		}
		variants := make([]schemaView, len(set.schemas))
		lines := make([]string, len(set.schemas))
		simple := true
		for i, x := range set.schemas {
			variants[i] = r.schema(x)
			lines[i] = string(variants[i].Line())
			simple = simple && variants[i].Simple()
		}
		if simple {
			summary = append(summary, strings.Join(lines, " or "))
		} else {
			v.VariantsLabel, v.Variants = set.label, variants
		}
	}

	if s.Not != nil {
		if s.Not.Description != "" {
			v.Facts = append(v.Facts, "not allowed: "+r.check(inline(s.Not.Description)))
		} else if not := r.schema(s.Not); not.Simple() {
			v.Facts = append(v.Facts, "not allowed: "+not.Line())
		} else {
			r.fail(fmt.Errorf("%w: a not beyond a line", errUnsupported))
		}
	}

	v.Summary = template.HTML(strings.Join(summary, " or "))
	if v.Summary == "" && len(v.Facts) == 0 && !v.hasParts() {
		v.Summary = "any value"
	}
	return v
}

// nested puts s, a schema within v's (its items, say), into words: as
// "kind of" its summary on v's line when it fits there (its facts, after
// each, among v's), or else below, in *at, the line saying only kind.
func (r *renderer) nested(v *schemaView, kind, each string, s *jsonSchema, at **schemaView) string {
	if s == nil {
		return kind
	}
	inner := r.schema(s)
	if !inner.Simple() {
		*at = &inner
		return kind
	}
	for _, f := range inner.Facts {
		v.Facts = append(v.Facts, template.HTML(each)+f)
	}
	return kind + " of " + string(inner.Summary)
}

// condition puts an if/then into words: when, from the if's property
// values, and the then.
func (r *renderer) condition(s *jsonSchema) conditionView {
	var when []string
	ifs := s.If
	for _, p := range ifs.Properties {
		value := p.Value
		switch {
		case value.Const != nil:
			when = append(when, string(code(p.Name))+" is "+codes(value.Const)[0])
		case value.Enum != nil:
			when = append(when, string(code(p.Name))+" is "+strings.Join(codes(value.Enum...), " or "))
		default:
			r.fail(fmt.Errorf("%w: an if on a property other than by const or enum", errUnsupported))
		}
	}
	// what an if requires only keeps it from holding when the property is
	// missing: the conditions above say as much
	if !onlyHas(ifs, jsonSchema{Properties: ifs.Properties, Required: ifs.Required}) || len(when) == 0 {
		r.fail(fmt.Errorf("%w: an if other than on property values", errUnsupported))
	}
	return conditionView{When: template.HTML(strings.Join(when, " and ")), Then: r.schema(s.Then)}
}

// requiredOnly returns the properties each of schemas requires, when each
// requires just one property and says nothing else.
func requiredOnly(schemas []*jsonSchema) ([]string, bool) {
	names := make([]string, len(schemas))
	for i, s := range schemas {
		if len(s.Required) != 1 || !onlyHas(s, jsonSchema{Required: s.Required}) {
			return nil, false
		}
		names[i] = s.Required[0]
	}
	return names, true
}

// onlyHas reports whether s is want: whether it has only the keywords
// want gives it.
func onlyHas(s *jsonSchema, want jsonSchema) bool {
	return reflect.DeepEqual(*s, want)
}

// codes is each of values as code: names, or JSON values as written.
func codes[T ~string | ~[]byte](values ...T) []string {
	out := make([]string, len(values))
	for i, x := range values {
		out[i] = string(code(string(x)))
	}
	return out
}

// facts are the bounds and forms s puts on values.
func facts(s *jsonSchema) []template.HTML {
	var f []template.HTML
	if s.Format != "" {
		f = append(f, "format "+code(s.Format))
	}
	if s.Pattern != "" {
		f = append(f, "matches "+code(s.Pattern))
	}
	for _, b := range []struct {
		value *float64
		op    string
	}{{s.ExclusiveMinimum, "&gt; "}, {s.Minimum, "≥ "}, {s.Maximum, "≤ "}} {
		if b.value != nil {
			f = append(f, template.HTML(b.op+strconv.FormatFloat(*b.value, 'f', -1, 64)))
		}
	}
	for _, c := range []struct {
		value  *int
		bound  string
		thing  string
		plural string
	}{
		{s.MinLength, "at least", "character", "characters"},
		{s.MaxLength, "at most", "character", "characters"},
		{s.MinItems, "at least", "item", "items"},
		{s.MaxItems, "at most", "item", "items"},
		{s.MinProperties, "at least", "property", "properties"},
	} {
		if c.value != nil {
			thing := c.plural
			if *c.value == 1 {
				thing = c.thing
			}
			f = append(f, template.HTML(fmt.Sprintf("%s %d %s", c.bound, *c.value, thing)))
		}
	}
	if s.UniqueItems {
		f = append(f, "no duplicates")
	}
	return f
}

func isFalse(s *jsonSchema) bool {
	return s != nil && s.Bool != nil && !*s.Bool
}
