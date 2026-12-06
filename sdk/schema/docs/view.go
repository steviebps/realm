package docs

import (
	"fmt"
	"html/template"
	"reflect"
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

type operationView struct {
	Anchor      string
	Method      string
	Path        string
	Summary     string
	Description template.HTML
	// Auth says what credentials the operation takes; Public, that it
	// takes requests without any.
	Auth       template.HTML
	Public     bool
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

type responseView struct {
	Status      string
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
	return v.Description == "" && len(v.Fields) == 0 && v.Others == nil && v.Items == nil &&
		v.Content == nil && len(v.Variants) == 0 && len(v.Conditions) == 0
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
	wire *Schema
	// where names the part being rendered, for errors
	where string
	err   error
}

func (r *renderer) fail(err error) {
	if r.err == nil {
		r.err = fmt.Errorf("%s: %w", r.where, err)
	}
}

func (r *renderer) markdown(s string) template.HTML {
	h, err := markdown(s)
	if err != nil {
		r.fail(err)
	}
	return h
}

func (r *renderer) inline(s string) template.HTML {
	h, err := inline(s)
	if err != nil {
		r.fail(err)
	}
	return h
}

// link is a link to the type ref refers to: one of the document's schemas,
// or one of the wire schema's $defs.
func (r *renderer) link(ref string) template.HTML {
	var anchor, name string
	var ok bool
	switch {
	case strings.HasPrefix(ref, "#/components/schemas/"):
		name = strings.TrimPrefix(ref, "#/components/schemas/")
		_, ok = r.doc.Components.Schemas.get(name)
		anchor = "schema-" + name
	case strings.HasPrefix(ref, "realm.schema.json#/$defs/"), strings.HasPrefix(ref, "#/$defs/"):
		name = ref[strings.Index(ref, "#/$defs/")+len("#/$defs/"):]
		_, ok = r.wire.Defs.get(name)
		anchor = "wire-" + name
	}
	if !ok {
		r.fail(fmt.Errorf("%w: the reference %q", errUnsupported, ref))
	}
	return template.HTML(`<a href="#` + template.HTMLEscapeString(anchor) + `">` + string(code(name)) + `</a>`)
}

// schema puts s into words.
func (r *renderer) schema(s *Schema) schemaView {
	if s == nil {
		return schemaView{Summary: "any value"}
	}
	if s.Bool != nil {
		if *s.Bool {
			return schemaView{Summary: "any value"}
		}
		return schemaView{Summary: "nothing"}
	}
	v := schemaView{Description: r.markdown(s.Description)}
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
	for _, kind := range kinds {
		switch kind {
		case "array":
			summary = append(summary, r.nested(&v, "array of ", "each item ", s.Items, &v.Items, "array"))
		case "object":
			if len(s.Properties) == 0 && s.AdditionalProperties != nil && s.AdditionalProperties.Bool == nil && s.PropertyNames == nil {
				summary = append(summary, r.nested(&v, "map of ", "each value ", s.AdditionalProperties, &v.Others, "map"))
			} else {
				summary = append(summary, "object")
			}
		default:
			summary = append(summary, kind)
		}
	}

	switch {
	case s.Const != nil && len(summary) == 0:
		summary = append(summary, string(code(string(s.Const))))
	case s.Const != nil:
		v.Facts = append(v.Facts, "always "+code(string(s.Const)))
	}
	if s.Enum != nil {
		values := make([]string, len(s.Enum))
		for i, e := range s.Enum {
			values[i] = string(code(string(e)))
		}
		if len(summary) == 0 {
			summary = append(summary, "one of "+strings.Join(values, ", "))
		} else {
			v.Facts = append(v.Facts, template.HTML("one of "+strings.Join(values, ", ")))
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
		v.Facts = append(v.Facts, template.HTML(string(code(media))+" of "+string(r.nested(&v, "", "", s.ContentSchema, &v.Content, "a value below"))))
	}

	// the properties; with an allOf of references, properties that are only
	// true are the references' own, listed so unevaluatedProperties allows
	// them
	refs := 0
	for _, a := range s.AllOf {
		if a.Ref != "" {
			refs++
		}
	}
	required := map[string]bool{}
	for _, name := range s.Required {
		required[name] = true
	}
	for _, p := range s.Properties {
		if refs > 0 && p.Value.Bool != nil && *p.Value.Bool {
			continue
		}
		v.Fields = append(v.Fields, fieldView{Name: p.Name, Required: required[p.Name], Schema: r.schema(p.Value)})
	}
	if len(s.Properties) == 0 && len(s.Required) > 0 {
		names := make([]string, len(s.Required))
		for i, n := range s.Required {
			names[i] = string(code(n))
		}
		v.Facts = append(v.Facts, template.HTML("has "+strings.Join(names, " and ")))
	}
	if len(s.Properties) > 0 && s.AdditionalProperties != nil && s.AdditionalProperties.Bool == nil {
		others := r.schema(s.AdditionalProperties)
		v.Others = &others
	}
	v.Closed = isFalse(s.AdditionalProperties) || isFalse(s.UnevaluatedProperties)
	if s.UnevaluatedProperties != nil && !isFalse(s.UnevaluatedProperties) {
		r.fail(fmt.Errorf("%w: unevaluatedProperties other than false", errUnsupported))
	}

	// allOf: the references it includes, and conditions
	for _, a := range s.AllOf {
		switch {
		case a.Ref != "" && reflect.DeepEqual(*a, Schema{Ref: a.Ref}):
			summary = append(summary, string(r.link(a.Ref)))
		case a.If != nil:
			v.Conditions = append(v.Conditions, r.condition(a))
		default:
			r.fail(fmt.Errorf("%w: an allOf member other than a reference or an if/then", errUnsupported))
		}
	}
	if refs > 0 && len(v.Fields) > 0 {
		v.Facts = append(v.Facts, "with the properties below as well")
	}
	if s.If != nil {
		v.Conditions = append(v.Conditions, r.condition(s))
	}

	for _, set := range []struct {
		label, joiner string
		schemas       []*Schema
	}{{"One of", "exactly one of", s.OneOf}, {"Any of", "at least one of", s.AnyOf}} {
		if set.schemas == nil {
			continue
		}
		// variants that only require properties: which are present
		if names, ok := requiredOnly(set.schemas); ok {
			v.Facts = append(v.Facts, template.HTML("has "+set.joiner+" "+strings.Join(names, ", ")))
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
			v.Facts = append(v.Facts, "not allowed: "+r.inline(s.Not.Description))
		} else if not := r.schema(s.Not); not.Simple() {
			v.Facts = append(v.Facts, "not allowed: "+not.Line())
		} else {
			r.fail(fmt.Errorf("%w: a not beyond a line", errUnsupported))
		}
	}

	v.Summary = template.HTML(strings.Join(summary, " or "))
	if v.Summary == "" && len(v.Facts) == 0 && len(v.Fields) == 0 && v.Others == nil && v.Items == nil &&
		v.Content == nil && len(v.Variants) == 0 && len(v.Conditions) == 0 {
		v.Summary = "any value"
	}
	return v
}

// nested puts a schema inside s into words: on s's summary line when it
// fits (with its facts, introduced by each, among s's), or else in *at,
// below, with the summary short.
func (r *renderer) nested(v *schemaView, of, each string, s *Schema, at **schemaView, short string) string {
	if s == nil {
		return strings.TrimSuffix(of, " of ")
	}
	inner := r.schema(s)
	if !inner.Simple() {
		*at = &inner
		return short
	}
	for _, f := range inner.Facts {
		v.Facts = append(v.Facts, template.HTML(each)+f)
	}
	return of + string(inner.Summary)
}

// condition puts an if/then into words: when, from the if's property
// values, and the then.
func (r *renderer) condition(s *Schema) conditionView {
	var when []string
	ifs := s.If
	for _, p := range ifs.Properties {
		value := p.Value
		switch {
		case value.Const != nil:
			when = append(when, string(code(p.Name))+" is "+string(code(string(value.Const))))
		case value.Enum != nil:
			values := make([]string, len(value.Enum))
			for i, e := range value.Enum {
				values[i] = string(code(string(e)))
			}
			when = append(when, string(code(p.Name))+" is "+strings.Join(values, " or "))
		default:
			r.fail(fmt.Errorf("%w: an if on a property other than by const or enum", errUnsupported))
		}
	}
	// what an if requires only keeps it from holding when the property is
	// missing: the conditions above say as much
	rest := *ifs
	rest.Properties, rest.Required = nil, nil
	if !reflect.DeepEqual(rest, Schema{}) || len(when) == 0 {
		r.fail(fmt.Errorf("%w: an if other than on property values", errUnsupported))
	}
	return conditionView{When: template.HTML(strings.Join(when, " and ")), Then: r.schema(s.Then)}
}

// requiredOnly returns the properties each of schemas requires, when each
// requires just one property and says nothing else.
func requiredOnly(schemas []*Schema) ([]string, bool) {
	names := make([]string, len(schemas))
	for i, s := range schemas {
		if s.Bool != nil || len(s.Required) != 1 || !reflect.DeepEqual(*s, Schema{Required: s.Required}) {
			return nil, false
		}
		names[i] = string(code(s.Required[0]))
	}
	return names, true
}

// facts are the bounds and forms s puts on values.
func facts(s *Schema) []template.HTML {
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

func isFalse(s *Schema) bool {
	return s != nil && s.Bool != nil && !*s.Bool
}
