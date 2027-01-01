package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/helper/logging"
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// chamberReader is the one place chambers are read for requests: what a GET
// of a chamber asks for (Read), a chamber's evaluation for a context, and
// what watch streams of either are sent. It decides two things every read
// route shares:
//
//   - What a principal may see. Reading a chamber needs CanRead on its path
//     only: its inherited view includes flags from parent chambers the
//     principal may not read, as a key scoped to one chamber must receive
//     what it inherits, and so does its lineage (inherit=layers), which
//     lists each parent's own flags: the chamber is built from them. Why a
//     chamber cannot be parsed is told only to principals that may read it
//     (see errorMessage, visibleError).
//   - Which reads are shared. Ordinary requests read storage directly, so a
//     client always sees its own writes, even through another replica.
//     Watch streams, which a write wakes all at once, share their reads and
//     the views built from them (see sharedViews), once per change, and so
//     do evaluations with an evaluate key, which browsers make on every
//     page and poll with: such a key cannot write, so its caller has no
//     write of its own to see.
//
// A read's revision (X-Realm-Revision, an event's id) is the highest storage
// revision among the chambers its view is built from (see
// storage.Lineage.Revision); a chamber read as stored carries its own.
type chamberReader struct {
	// chambers are the server's chambers.
	chambers *storage.Chambers
	// views holds the reads watch streams share.
	views *sharedViews
}

// newChamberReader returns the chamberReader of the server's chambers,
// whose shared reads follow the changes brk announces and take at most
// timeout each.
func newChamberReader(chambers *storage.Chambers, brk *broker, timeout time.Duration) *chamberReader {
	return &chamberReader{chambers: chambers, views: newSharedViews(chambers, brk, timeout)}
}

type readResult struct {
	// Data is the response's data: a chamber, a lineage (Layers), or names.
	Data json.RawMessage
	// ETag is the ETag of the chamber as stored, which writes are checked
	// against: set when q read it (inherit=false) or its lineage
	// (inherit=layers), and empty otherwise. The inherited view carries none,
	// as writes are not checked against it.
	ETag string
	// Revision is the storage revision of what was read (see
	// storage.Lineage.Revision): of the inherited view, or of the chamber as
	// stored; 0 when the storage does not track revisions, and for lineages
	// and lists.
	Revision uint64
}

// Read reads what q asks for on behalf of p: the inherited view, the
// chamber as stored, its lineage, or the names below it. Streams and
// subtrees are served by streamChamber and subtrees, which write as they
// read.
//
// It refuses with a forbiddenError a principal who may not read q.Path (one
// who may reads its lineage, parents included). It returns a NotFoundError
// when no chamber is stored at q.Path (lists are never refused for it), and
// a ChamberError, which p may not be told unless p may read it (see
// errorMessage), when the view cannot be built, or the chamber as stored is
// not JSON. errorStatus gives each error's status.
func (cr *chamberReader) Read(ctx context.Context, p *auth.Principal, q readQuery) (res readResult, err error) {
	if q.Mode == readLayers {
		// as layers reads have always been marked on the request's span
		trace.SpanFromContext(ctx).SetAttributes(attribute.String("realm.server.inherit", "layers"))
	}
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(ctx, "chamberReader Read", trace.WithAttributes(
		attribute.String("realm.server.path", q.Path), attribute.String("realm.server.read", q.Mode.String())))
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()
	if !p.CanRead(q.Path) {
		return readResult{}, forbiddenf("not allowed to read %s", q.Path)
	}
	switch q.Mode {
	case readInherited:
		entry, err := cr.chambers.View(ctx, q.Path)
		if err != nil {
			return readResult{}, err
		}
		return readResult{Data: entry.Value, Revision: entry.Version}, nil
	case readStored:
		entry, err := cr.chambers.Stored(ctx, q.Path)
		if err != nil {
			return readResult{}, err
		}
		return readResult{Data: entry.Value, ETag: etagOf(entry.Value), Revision: entry.Version}, nil
	case readLayers:
		return cr.layers(ctx, p, q.Path)
	case readList:
		return cr.list(ctx, q.Path)
	}
	return readResult{}, fmt.Errorf("a %s read is not served by Read", q.Mode)
}

// layers reads the lineage of the chamber at path for p, who may read it
// (see layersView).
func (cr *chamberReader) layers(ctx context.Context, p *auth.Principal, path string) (readResult, error) {
	lin, err := cr.chambers.Lineage(ctx, path)
	if err != nil {
		return readResult{}, err
	}
	resp, viewErr := layersView(lin, p)
	if viewErr != nil {
		logging.Ctx(ctx).WarnCtx(ctx).Str("path", path).Err(viewErr).Msg("the inherited view cannot be built")
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return readResult{}, err
	}
	res := readResult{Data: data}
	// the ETag of the chamber as stored, from the same read as its layers,
	// so an editor can save against exactly what it shows
	if raw := lin.Layers[0].Raw; raw != nil {
		res.ETag = etagOf(raw)
	}
	return res, nil
}

// list reads the names below path: sorted, never null, and at the root
// without realm's metadata.
func (cr *chamberReader) list(ctx context.Context, path string) (readResult, error) {
	names, err := cr.chambers.Store().List(ctx, path)
	if err != nil {
		return readResult{}, err
	}
	if path == "/" {
		names = slices.DeleteFunc(names, isReservedName)
	}
	if names == nil {
		names = []string{}
	}
	slices.Sort(names)
	data, err := json.Marshal(names)
	if err != nil {
		return readResult{}, err
	}
	return readResult{Data: data}, nil
}

// evaluation is every flag of a chamber resolved for one context.
type evaluation struct {
	flags map[string]realm.EvaluatedFlag
	// revision is the revision of the view evaluated (0 when the storage
	// does not track revisions).
	revision uint64
}

// Evaluate resolves every flag of the inherited view of the chamber at path
// for ec, from reads that watch streams share when shared is set. It returns
// a NotFoundError when no chamber is stored at path.
func (cr *chamberReader) Evaluate(ctx context.Context, path string, ec realm.EvaluationContext, shared bool) (evaluation, error) {
	var c *realm.Chamber
	var rev uint64
	if shared {
		v, err := cr.views.served(ctx, path)
		if err != nil {
			return evaluation{}, err
		}
		c, rev = v.Chamber, v.Revision
	} else {
		lin, err := cr.chambers.Lineage(ctx, path)
		if err != nil {
			return evaluation{}, err
		}
		if c, err = lin.Merge(); err != nil {
			return evaluation{}, err
		}
		rev = lin.Revision()
	}
	flags, _ := c.Evaluate(ec)
	return evaluation{flags: flags, revision: rev}, nil
}

// Evaluated returns the event an evaluation stream of the chamber at path
// sends for ec, built in buf from shared reads, and leaves in buf.values
// what the event holds. It returns a NotFoundError when no chamber is stored
// at path, so the stream waits for one.
func (cr *chamberReader) Evaluated(ctx context.Context, path string, ec realm.EvaluationContext, buf *eventBuffer) (streamPayload, error) {
	v, err := cr.views.served(ctx, path)
	if err != nil {
		return streamPayload{}, err
	}
	var changesAt time.Time
	buf.values, changesAt = v.evaluator().Append(buf.values, ec)
	payload := buf.writeFlags(v.Revision)
	payload.changesAt = changesAt
	return payload, nil
}

// Watched returns what a watch stream of the chamber at path sends: its
// inherited view, encoded as Chamber returns it, from shared reads. It
// returns a NotFoundError when no chamber is stored at path, so the stream
// waits for one.
func (cr *chamberReader) Watched(ctx context.Context, path string) (streamPayload, error) {
	v, err := cr.views.served(ctx, path)
	if err != nil {
		return streamPayload{}, err
	}
	return v.chamberEvent()
}

// encodeChamber encodes c as storage.Chambers.View does, so streams send
// what reads return.
func encodeChamber(c *realm.Chamber) ([]byte, error) {
	buf := new(bytes.Buffer)
	if err := utils.WriteInterfaceWith(buf, c, false); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
