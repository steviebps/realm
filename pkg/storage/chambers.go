package storage

import (
	"bytes"
	"context"
	"iter"
	"slices"
	"strings"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Chambers is the server's chambers: the storage that holds them as
// written, whether each chamber inherits the flags of the chambers above it,
// and the chambers and views already parsed and encoded, which every read
// of a lineage or a layer reuses while the chambers are unchanged. Every
// inherited view, lineage, and subtree a server serves is read here, so they
// cannot disagree.
//
// Writes, and realm's metadata, go to Store, which holds entries exactly as
// written; nothing needs invalidating after them (see viewCache).
type Chambers struct {
	store       Storage
	inheritable bool
	tracer      trace.Tracer
	cache       *viewCache
}

// NewChambers returns the chambers held in store, which inherit from the
// chambers above them when inheritable. It does not create the root chamber
// (see Open).
func NewChambers(store Storage, inheritable bool) *Chambers {
	return &Chambers{
		store:       store,
		inheritable: inheritable,
		tracer:      otel.Tracer("github.com/steviebps/realm"),
		cache:       newViewCache(maxParsedBytes, maxViewBytes),
	}
}

// Store returns the storage that holds the chambers as written, and realm's
// metadata beside them: what Update reads and writes.
func (c *Chambers) Store() Storage { return c.store }

// Inheritable reports whether chambers inherit the flags of the chambers
// above them, so that seals and constraints bind those below.
func (c *Chambers) Inheritable() bool { return c.inheritable }

// Close closes the storage.
func (c *Chambers) Close(ctx context.Context) error { return c.store.Close(ctx) }

// View returns the inherited view of the chamber at logicalPath, encoded:
// its flags merged with those it inherits (see Lineage.Merge), or the
// chamber exactly as stored when chambers do not inherit. The entry's
// Version is the view's revision (see Lineage.Revision). It returns a
// NotFoundError when no chamber is stored at logicalPath, and why the view
// cannot be built (wrapping a ChamberError) when it cannot.
func (c *Chambers) View(ctx context.Context, logicalPath string) (*StorageEntry, error) {
	ctx, span := c.tracer.Start(ctx, "Chambers View", trace.WithAttributes(attribute.String("realm.chambers.logicalPath", logicalPath)))
	defer span.End()
	logging.Ctx(ctx).DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("view operation")

	if !c.inheritable {
		entry, err := c.store.Get(ctx, logicalPath)
		if err != nil {
			recordError(span, err)
		}
		return entry, err
	}
	lin, err := c.lineage(ctx, logicalPath)
	if err != nil {
		recordError(span, err)
		return nil, err
	}
	// a view merged from the very chambers just read encodes the same
	if value, ok := c.cache.view(lin); ok {
		span.SetAttributes(attribute.Bool("realm.chambers.cached", true))
		return &StorageEntry{Key: logicalPath, Value: bytes.Clone(value), Version: lin.Revision()}, nil
	}
	merged, err := lin.Merge()
	if err != nil {
		recordError(span, err)
		return nil, err
	}
	buf := new(bytes.Buffer)
	if err := utils.WriteInterfaceWith(buf, merged, false); err != nil {
		recordError(span, err)
		return nil, err
	}
	c.cache.storeView(lin, bytes.Clone(buf.Bytes()))
	return &StorageEntry{Key: logicalPath, Value: buf.Bytes(), Version: lin.Revision()}, nil
}

// Lineage returns the lineage of the chamber stored at logicalPath: the
// chamber, with its stored bytes in Raw, then each ancestor its inherited
// view consults, nearest first (the chamber alone when chambers do not
// inherit). View is built from the same lineage, so the two cannot
// disagree. It returns a NotFoundError, without reading the ancestors, when
// no chamber is stored at logicalPath.
func (c *Chambers) Lineage(ctx context.Context, logicalPath string) (*Lineage, error) {
	ctx, span := c.tracer.Start(ctx, "Chambers Lineage", trace.WithAttributes(attribute.String("realm.chambers.logicalPath", logicalPath)))
	defer span.End()

	lin, err := c.lineage(ctx, logicalPath)
	if err != nil {
		recordError(span, err)
		return nil, err
	}
	span.SetAttributes(attribute.Int("realm.chambers.layers", len(lin.Layers)))
	return lin, nil
}

// lineage is Lineage, untraced.
func (c *Chambers) lineage(ctx context.Context, logicalPath string) (*Lineage, error) {
	return storedLineage(ctx, logicalPath, c.store.Get, c.cache.parseLayer, c.Layer, c.inheritable)
}

// Layer returns the chamber stored at the canonical path p, as ReadLayer
// does, reusing the chamber last parsed at p while it is unchanged. The
// chamber may be shared with other reads, so it must not be modified. Layer
// is a LayerReader.
func (c *Chambers) Layer(ctx context.Context, p string) (Layer, error) {
	return readLayerWith(ctx, c.store, p, c.cache.parseLayer)
}

// LineageFrom builds the lineage of the canonical path p from the chambers
// read returns (see buildLineage), inheriting as these chambers do: the
// lineage of a chamber as it is (with Layer), as other reads share it, or as
// a write would leave it. The chamber at p need not be stored.
func (c *Chambers) LineageFrom(ctx context.Context, read LayerReader, p string) (*Lineage, error) {
	return buildLineage(ctx, read, p, c.inheritable)
}

// LineageForUpdate returns the lineage of the canonical path p for a caller
// that decides, ahead of an Update of p, what to write there: it reads the
// chamber itself as Update does (see UpdateReader), so that the two agree on
// what is stored, and its ancestors with Layer. The chamber need not be
// stored (see Lineage.Stored); when it is, its layer has Raw set.
func (c *Chambers) LineageForUpdate(ctx context.Context, p string) (*Lineage, error) {
	return c.LineageFrom(ctx, func(ctx context.Context, q string) (Layer, error) {
		if q != p {
			return c.Layer(ctx, q)
		}
		entry, err := readForUpdate(ctx, c.store, p)
		if entry == nil || err != nil {
			return Layer{Path: p}, err
		}
		layer := c.cache.parseLayer(p, entry)
		layer.Raw = entry.Value
		return layer, nil
	}, p)
}

// ViewFrom builds the view of the canonical path p from the chambers read
// returns, as View builds it (see View, the type): when no chamber is
// stored at p, from the chambers above it alone.
func (c *Chambers) ViewFrom(ctx context.Context, read LayerReader, p string) (View, error) {
	return buildView(ctx, read, p, c.inheritable)
}

// ReadTree yields the view of each path in paths, which ListTree returned
// for Store: the root's view always, then the view of each path below it
// that holds a chamber, parents before children, each the view ViewFrom
// builds with Layer. A view that cannot be built is yielded with its Err,
// and the walk carries on; a failed read ends it with that error.
//
// It reads each chamber at most once, keeping only those above the root and
// along the path being walked. When Store is a Scanner, it reads the
// chambers at and below the root with one Scan instead of a Get each, once
// it has read the root's ancestors, which lie outside the scan, with Get; how
// much of the subtree the scan itself holds at once is up to the backend
// (see each one's Scan). A chamber created after ListTree listed the paths is
// left out, and one deleted since is not Stored. A failed read of the root's
// ancestors is reported before a failed scan.
func (c *Chambers) ReadTree(ctx context.Context, paths []string) iter.Seq2[View, error] {
	var scan func(context.Context, string) iter.Seq2[*StorageEntry, error]
	if sc, ok := c.store.(Scanner); ok {
		scan = sc.Scan
	}
	return walkTree(ctx, c.Layer, c.inheritable, paths, scan)
}

// Affecting yields every chamber that the values at or below the canonical
// paths come from, each once: the chambers at and below them and, when
// chambers inherit, those above that they consult. A chamber that cannot be
// parsed has its Err set. A path above, or one of paths, may be yielded with
// neither Chamber nor Err when no chamber is stored there, or none could be
// (see KeyValidator). A failed read ends it with that error.
func (c *Chambers) Affecting(ctx context.Context, paths []string) iter.Seq2[Layer, error] {
	return func(yield func(Layer, error) bool) {
		// a path below another is read with it
		var roots []string
		for _, p := range slices.Sorted(slices.Values(paths)) {
			if n := len(roots); n == 0 || !strings.HasPrefix(p, roots[n-1]) {
				roots = append(roots, p)
			}
		}
		read := map[string]bool{}
		for _, root := range roots {
			if c.inheritable {
				for _, a := range consultedAncestors(root) {
					if read[a] {
						continue
					}
					read[a] = true
					layer := Layer{Path: a}
					if validateKey(c.store, a) == nil {
						var err error
						if layer, err = c.Layer(ctx, a); err != nil {
							yield(Layer{}, err)
							return
						}
					}
					if !yield(layer, nil) {
						return
					}
				}
			}
			empty := true
			if validateKey(c.store, root) == nil {
				for entry, err := range Entries(ctx, c.store, root) {
					if err != nil {
						yield(Layer{}, err)
						return
					}
					empty = false
					if !yield(ParseLayer(entry.Key, entry), nil) {
						return
					}
				}
			}
			if empty && !yield(Layer{Path: root}, nil) {
				return
			}
		}
	}
}
