package http

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// handleHistory serves chamber change history:
//
//	GET /v1/history/<path>               → revision summaries, newest first
//	GET /v1/history/<path>?revision=<n>  → one revision including its chamber
func handleHistory(meta *metaStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		ctx := r.Context()
		fail := func(err error) { respondErr(ctx, w, err) }
		if r.Method != http.MethodGet {
			fail(errMethodNotAllowed)
			return
		}
		path, err := chamberPath(r, "/v1/history")
		if err != nil {
			fail(err)
			return
		}
		if !auth.FromContext(ctx).CanRead(path) {
			fail(forbiddenf("not allowed to read %s", path))
			return
		}

		var body any
		if revStr := r.URL.Query().Get("revision"); revStr != "" {
			rev, convErr := strconv.Atoi(revStr)
			if convErr != nil || rev < 1 {
				fail(withStatus(http.StatusBadRequest, errors.New("revision must be a positive integer")))
				return
			}
			body, err = meta.revision(ctx, path, rev)
		} else {
			body, err = meta.history(ctx, path)
		}
		if err != nil {
			fail(err)
			return
		}

		handleOkJSON(ctx, w, body)
	})
}

// catalogValues is the request and response body for a single attribute.
type catalogValues struct {
	Values map[string]*string `json:"values"`
}

// handleCatalog serves the attribute catalog that maps targeting values to
// human-readable labels for the UI:
//
//	GET    /v1/catalog              → every attribute and its labeled values
//	GET    /v1/catalog/<attribute>  → {"values": {"<value>": "<label>"}}
//	POST   /v1/catalog/<attribute>  → replace (PUT is accepted too)
//	PATCH  /v1/catalog/<attribute>  → upsert labels; a null label removes a value
//	DELETE /v1/catalog/<attribute>  → remove the attribute
//
// Reading needs CanReadCatalog; labeling values (PATCH), CanLabelCatalog;
// replacing or removing a whole attribute, whose labels the caller might
// not see, IsAdmin. A PATCH answers with the attribute's labels, or, to a
// caller who may not read the catalog, with those of the values it sent.
func handleCatalog(meta *metaStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		ctx := r.Context()
		span := trace.SpanFromContext(ctx)

		attr := routeParam(r, "/v1/catalog")
		span.SetAttributes(attribute.String("realm.server.catalog.attribute", attr))

		fail := func(err error) { respondErr(ctx, w, err) }
		p := auth.FromContext(ctx)
		switch r.Method {
		case http.MethodGet:
			if !p.CanReadCatalog() {
				fail(forbiddenf("not allowed to read the catalog"))
				return
			}
		case http.MethodPatch:
			if !p.CanLabelCatalog() {
				fail(forbiddenf("not allowed to label catalog values"))
				return
			}
		default:
			if !p.IsAdmin() {
				fail(forbiddenf("only administrators may change the catalog"))
				return
			}
		}
		if attr == "" && r.Method != http.MethodGet {
			fail(errMethodNotAllowed)
			return
		}

		readBody := func() (*catalogValues, bool) {
			var body catalogValues
			if err := utils.ReadRequiredInterfaceWith(r.Body, &body); err != nil {
				if errors.Is(err, io.EOF) {
					err = errors.New("request body must not be empty")
				}
				fail(bodyError(err))
				return nil, false
			}
			return &body, true
		}

		switch r.Method {
		case http.MethodGet:
			c, err := meta.catalog(ctx)
			if err != nil {
				fail(err)
				return
			}
			if attr == "" {
				handleOkJSON(ctx, w, c)
				return
			}
			values, ok := c[attr]
			if !ok {
				fail(withStatus(http.StatusNotFound, fmt.Errorf("attribute %q is not in the catalog", attr)))
				return
			}
			handleOkJSON(ctx, w, map[string]any{"values": values})

		case http.MethodPost, http.MethodPut:
			body, ok := readBody()
			if !ok {
				return
			}
			values := make(map[string]string, len(body.Values))
			for v, label := range body.Values {
				if label == nil {
					fail(withStatus(http.StatusBadRequest, fmt.Errorf("label for %q must not be null when replacing", v)))
					return
				}
				values[v] = *label
			}
			if _, err := meta.updateCatalog(ctx, func(c Catalog) error {
				c[attr] = values
				return nil
			}); err != nil {
				fail(err)
				return
			}
			handleNoContent(w)

		case http.MethodPatch:
			body, ok := readBody()
			if !ok {
				return
			}
			c, err := meta.updateCatalog(ctx, func(c Catalog) error {
				values := c[attr]
				if values == nil {
					values = make(map[string]string, len(body.Values))
				}
				for v, label := range body.Values {
					if label == nil {
						delete(values, v)
						continue
					}
					values[v] = *label
				}
				c[attr] = values
				return nil
			})
			if err != nil {
				fail(err)
				return
			}
			values := c[attr]
			if !p.CanReadCatalog() {
				// the other values' labels can name tenants p may not see
				values = make(map[string]string, len(body.Values))
				for v := range body.Values {
					if label, ok := c[attr][v]; ok {
						values[v] = label
					}
				}
			}
			handleOkJSON(ctx, w, map[string]any{"values": values})

		case http.MethodDelete:
			if _, err := meta.updateCatalog(ctx, func(c Catalog) error {
				if _, ok := c[attr]; !ok {
					return &storage.NotFoundError{Key: attr}
				}
				delete(c, attr)
				return nil
			}); err != nil {
				fail(err)
				return
			}
			handleNoContent(w)

		default:
			fail(errMethodNotAllowed)
		}
	})
}
