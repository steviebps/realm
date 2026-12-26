// Package docs renders realm's API reference: one HTML page, without
// scripts, made from the OpenAPI document and the wire schema it refers to
// (package schema). The server renders it once and serves it at /v1/docs,
// so the reference is always the contract of the server serving it.
//
// The page shows every operation and webhook (its parameters, body, and
// responses, a stream's events included) and every type, the wire schema's conditions
// among them, put into words. Decoding is strict: a field, keyword, or
// markdown the renderer cannot show is an error, which the tests of the
// documents report, rather than a part of the reference left out.
package docs

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"slices"
	"strings"
)

//go:embed page.html.tmpl
var pageTemplate string

//go:embed style.css
var style string

var tmpl = template.Must(template.New("page").Funcs(template.FuncMap{"lower": strings.ToLower}).Parse(pageTemplate))

// StyleHash is the hash of the page's one style element, as a
// Content-Security-Policy source ('sha256-…'): the page has no other
// styles, and no scripts.
var StyleHash = func() string {
	sum := sha256.Sum256([]byte(style))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

// Render renders the API reference of openapi, an OpenAPI document, and
// wire, the wire schema it refers to as "realm.schema.json".
func Render(openapi, wire []byte) ([]byte, error) {
	r := &renderer{doc: &document{}, wire: &jsonSchema{}, anchors: map[string]bool{}}
	if err := decode(openapi, r.doc); err != nil {
		return nil, fmt.Errorf("openapi.json: %w", err)
	}
	if err := decode(wire, r.wire); err != nil {
		return nil, fmt.Errorf("realm.schema.json: %w", err)
	}
	p := r.page()
	if r.err != nil {
		return nil, r.err
	}
	var b bytes.Buffer
	if err := tmpl.Execute(&b, p); err != nil {
		return nil, err
	}
	return bytes.Clone(b.Bytes()), nil
}

func (r *renderer) page() page {
	d := r.doc
	r.where = "openapi.json"
	p := page{
		Title:          d.Info.Title,
		Version:        d.Info.Version,
		OpenAPIVersion: d.OpenAPI,
		Summary:        d.Info.Summary,
		Description:    r.check(markdown(d.Info.Description)),
		Style:          template.CSS(style),
	}
	if d.Info.License != nil {
		p.License = d.Info.License.Name
	}
	for _, s := range d.Servers {
		p.Servers = append(p.Servers, serverView{s.URL, r.check(inline(s.Description))})
	}
	for _, s := range d.Components.SecuritySchemes {
		p.Schemes = append(p.Schemes, schemeView{
			Anchor:      r.anchor("auth", s.Name),
			Name:        s.Name,
			Kind:        schemeKind(s.Value),
			Description: r.check(markdown(s.Value.Description)),
		})
	}
	p.DefaultAuth, _ = r.auth(nil)

	// operations, under their tags, in the document's order
	byTag := map[string][]operationView{}
	for _, item := range d.Paths {
		for _, op := range item.Value.operations() {
			r.where = op.Name + " " + item.Name
			view := r.operation(item.Name, op.Name, item.Value, op.Value)
			auth, public := r.auth(op.Value.Security)
			view.Auth, view.Curl = auth, curl(op.Name, item.Name, !public, op.Value.RequestBody)
			if len(op.Value.Tags) != 1 {
				r.fail(fmt.Errorf("%w: %s has %d tags, not one", errUnsupported, op.Value.OperationID, len(op.Value.Tags)))
				continue
			}
			byTag[op.Value.Tags[0]] = append(byTag[op.Value.Tags[0]], view)
		}
	}
	for _, t := range d.Tags {
		p.Tags = append(p.Tags, tagView{r.anchor("tag", t.Name), t.Name, r.check(markdown(t.Description)), byTag[t.Name]})
		delete(byTag, t.Name)
	}
	for name := range byTag {
		r.fail(fmt.Errorf("%w: operations tagged %q, a tag the document does not declare", errUnsupported, name))
	}

	for _, item := range d.Webhooks {
		for _, op := range item.Value.operations() {
			r.where = "webhook " + item.Name
			// nil is the document's default, which is for calls of the server
			if op.Value.Security == nil || len(op.Value.Security) > 0 || len(op.Value.Tags) > 0 {
				r.fail(fmt.Errorf("%w: a webhook with security or tags", errUnsupported))
			}
			p.Webhooks = append(p.Webhooks, r.operation(item.Name, op.Name, item.Value, op.Value))
		}
	}

	for _, s := range d.Components.Schemas {
		r.where = "openapi.json schema " + s.Name
		p.Types = append(p.Types, typeView{r.anchor("schema", s.Name), s.Name, r.schema(s.Value)})
	}
	r.where, r.inWire = "realm.schema.json", true
	p.Wire = wireView{Title: r.wire.Title, Description: r.check(markdown(r.wire.Description)), Root: r.link(r.wire.Ref)}
	for _, s := range r.wire.Defs {
		r.where = "realm.schema.json $defs " + s.Name
		p.Wire.Types = append(p.Wire.Types, typeView{r.anchor("wire", s.Name), s.Name, r.schema(s.Value)})
	}
	return p
}

func (r *renderer) operation(path, method string, item pathItem, op *operation) operationView {
	v := operationView{
		Anchor:      r.anchor("", op.OperationID),
		Method:      method,
		Path:        path,
		Summary:     op.Summary,
		Description: r.check(markdown(op.Description)),
	}
	// the path's parameters, then the operation's, which replace any of the
	// path's of the same name and place
	params := []parameter{}
	for _, list := range [][]parameter{item.Parameters, op.Parameters} {
		for _, prm := range list {
			prm = r.parameter(prm)
			params = slices.DeleteFunc(params, func(q parameter) bool { return q.Name == prm.Name && q.In == prm.In })
			params = append(params, prm)
		}
	}
	for _, prm := range params {
		v.Parameters = append(v.Parameters, r.field(prm.Name, prm.In, prm.Required, prm.Description, prm.Schema))
	}

	if b := op.RequestBody; b != nil {
		v.Body = &bodyView{Required: b.Required, Description: r.check(markdown(b.Description)), Media: r.media(b.Content)}
	}
	for _, res := range op.Responses {
		resp := r.response(res.Value)
		view := responseView{
			Status:      res.Name,
			Class:       "s" + res.Name[:1],
			Description: r.check(markdown(resp.Description)),
			Media:       r.media(resp.Content),
		}
		view.Success = view.Class == "s2" || view.Class == "s3"
		for _, h := range resp.Headers {
			hdr := r.header(h.Value)
			view.Headers = append(view.Headers, r.field(h.Name, "", hdr.Required, hdr.Description, hdr.Schema))
		}
		v.Responses = append(v.Responses, view)
	}
	return v
}

func (r *renderer) media(content ordered[mediaType]) []mediaView {
	var media []mediaView
	for _, m := range content {
		view := mediaView{Type: m.Name}
		switch {
		case m.Value.Schema != nil && m.Value.ItemSchema != nil:
			r.fail(fmt.Errorf("%w: %s with both a schema and an itemSchema", errUnsupported, m.Name))
		case m.Value.Schema != nil:
			s := r.schema(m.Value.Schema)
			view.Schema = &s
		case m.Value.ItemSchema != nil:
			s := r.schema(m.Value.ItemSchema)
			view.Schema, view.Stream = &s, true
		}
		media = append(media, view)
	}
	return media
}

// parameter, response, and header resolve a reference to one of the
// document's components (the page shows them in place).
func (r *renderer) parameter(p parameter) parameter {
	return resolve(r, p.Ref, "#/components/parameters/", r.doc.Components.Parameters, p)
}

func (r *renderer) response(p response) response {
	return resolve(r, p.Ref, "#/components/responses/", r.doc.Components.Responses, p)
}

func (r *renderer) header(p header) header {
	return resolve(r, p.Ref, "#/components/headers/", r.doc.Components.Headers, p)
}

func resolve[T any](r *renderer, ref, prefix string, from ordered[T], v T) T {
	if ref == "" {
		return v
	}
	found, ok := from.get(strings.TrimPrefix(ref, prefix))
	if !strings.HasPrefix(ref, prefix) || !ok {
		r.fail(fmt.Errorf("%w: the reference %q", errUnsupported, ref))
	}
	return found
}

// auth says what credentials requirements take, and whether any of them
// takes none. Nil requirements are the document's.
func (r *renderer) auth(requirements []requirement) (template.HTML, bool) {
	if requirements == nil {
		requirements = r.doc.Security
	}
	var ways []string
	public := false
	for _, req := range requirements {
		if len(req) == 0 {
			public = true
			continue
		}
		names := make([]string, 0, len(req))
		for name := range req {
			if _, ok := r.doc.Components.SecuritySchemes.get(name); !ok {
				r.fail(fmt.Errorf("%w: the security scheme %q", errUnsupported, name))
			}
			names = append(names, string(anchorLink("auth", name)))
		}
		slices.Sort(names)
		ways = append(ways, strings.Join(names, " and "))
	}
	switch {
	case public && len(ways) == 0:
		return "none", true
	case public:
		return template.HTML(strings.Join(ways, " or ") + ", or none"), true
	}
	return template.HTML(strings.Join(ways, " or ")), false
}

func schemeKind(s securityScheme) template.HTML {
	switch {
	case s.Type == "http" && s.Scheme == "bearer":
		return "<code>Authorization: Bearer</code> header"
	case s.Type == "apiKey":
		return template.HTML(template.HTMLEscapeString(s.In) + " " + string(code(s.Name)))
	}
	return template.HTML(template.HTMLEscapeString(s.Type + " " + s.Scheme))
}

// curl is a command that sends the operation, to the server and with the
// token the CLI reads ($REALM_ADDRESS, $REALM_TOKEN).
func curl(method, path string, auth bool, body *requestBody) string {
	cmd := "curl"
	if method != "GET" {
		cmd += " -X " + method
	}
	lines := []string{cmd + ` "$REALM_ADDRESS` + path + `"`}
	if auth {
		lines = append(lines, `-H "Authorization: Bearer $REALM_TOKEN"`)
	}
	if body != nil && len(body.Content) > 0 {
		lines = append(lines, `-H "Content-Type: `+body.Content[0].Name+`"`, "--data @body.json")
	}
	return strings.Join(lines, " \\\n  ")
}
