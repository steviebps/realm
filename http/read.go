package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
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
	"go.opentelemetry.io/otel/metric"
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
//     what it inherits. Seeing a parent chamber itself (inherit=layers) needs
//     CanRead on each. Why a chamber cannot be parsed is told only to
//     principals that may read it (see readStatus, visibleError).
//   - Which reads are shared. Ordinary requests read storage directly, so a
//     client always sees its own writes, even through another replica.
//     Watch streams, which a write wakes all at once, share their reads and
//     the views built from them (see sharedViews), once per change.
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

// readResult is what Read read: the response's data, and its headers.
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

// forbiddenError refuses a read the principal may not make.
type forbiddenError struct{ msg string }

func (e *forbiddenError) Error() string { return e.msg }

// Read reads what q asks for on behalf of p: the inherited view, the
// chamber as stored, its lineage, or the names below it. Streams and
// subtrees are served by streamChamber and subtrees, which write as they
// read.
//
// It refuses with a forbiddenError a principal who may not read q.Path, or
// for a lineage, every parent chamber in it. It returns a NotFoundError when
// no chamber is stored at q.Path (lists are never refused for it), and a
// ChamberError, which p may not be told unless p may read it (see
// readStatus), when the view cannot be built. readStatus gives each error's
// status.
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
		return readResult{}, &forbiddenError{fmt.Sprintf("not allowed to read %s", q.Path)}
	}
	switch q.Mode {
	case readInherited:
		entry, err := cr.chambers.View(ctx, q.Path)
		if err != nil {
			return readResult{}, err
		}
		return readResult{Data: entry.Value, Revision: entry.Version}, nil
	case readStored:
		entry, err := cr.chambers.Store().Get(ctx, q.Path)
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

// layers reads the lineage of the chamber at path (see layersView), once p
// is known to read path.
func (cr *chamberReader) layers(ctx context.Context, p *auth.Principal, path string) (readResult, error) {
	lin, err := cr.chambers.Lineage(ctx, path)
	if err != nil {
		return readResult{}, err
	}
	for _, l := range lin.Layers[1:] {
		if !p.CanRead(l.Path) {
			return readResult{}, &forbiddenError{fmt.Sprintf("not allowed to read the parent chambers of %s", path)}
		}
	}
	resp := layersView(lin)
	if resp.Error != "" {
		logging.Ctx(ctx).WarnCtx(ctx).Str("path", path).Str("error", resp.Error).Msg("the inherited view cannot be built")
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
	// changesAt is the next time a schedule could change the values, or the
	// zero time when none can.
	changesAt time.Time
}

// Evaluate resolves every flag of the inherited view of the chamber at path
// for ec, from reads that watch streams share when shared is set. It returns
// a NotFoundError when no chamber is stored at path.
func (cr *chamberReader) Evaluate(ctx context.Context, path string, ec realm.EvaluationContext, shared bool) (evaluation, error) {
	var c *realm.Chamber
	var rev uint64
	if shared {
		v, err := cr.views.view(ctx, path)
		if err != nil {
			return evaluation{}, err
		}
		if !v.Stored {
			return evaluation{}, &storage.NotFoundError{Key: path}
		}
		if v.Err != nil {
			return evaluation{}, v.Err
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
	flags, changesAt := c.Evaluate(ec)
	return evaluation{flags: flags, revision: rev, changesAt: changesAt}, nil
}

// Watched returns what a watch stream of the chamber at path sends: its
// inherited view, encoded as Chamber returns it, from shared reads. It
// returns a NotFoundError when no chamber is stored at path, so the stream
// waits for one.
func (cr *chamberReader) Watched(ctx context.Context, path string) (streamPayload, error) {
	c, err := cr.views.encoded(ctx, path)
	if err != nil {
		return streamPayload{}, err
	}
	return streamPayload{data: c.data, revision: c.revision}, nil
}

// encodedChamber is a view encoded as storage.Chambers.View encodes it.
type encodedChamber struct {
	data     []byte
	revision uint64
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

// hiddenChamberError is what principals that may not read a chamber that
// cannot be parsed are told instead of why.
const hiddenChamberError = "a chamber it inherits from cannot be parsed"

// mayKnowWhy reports whether p may be told err, why a read failed or a view
// cannot be built: unless it names a chamber that cannot be parsed, which p
// may not read.
func mayKnowWhy(p *auth.Principal, err error) bool {
	var ce *storage.ChamberError
	return !errors.As(err, &ce) || p.CanRead(ce.Path)
}

// visibleError returns what p may be told of err, why a view cannot be
// built (see mayKnowWhy).
func visibleError(p *auth.Principal, err error) string {
	if !mayKnowWhy(p, err) {
		return hiddenChamberError
	}
	return err.Error()
}

// readStatus returns the status of a read that failed with err, and
// whether p may be told why: a chamber that cannot be parsed (the chamber
// read, or one it inherits from) is a server error whose cause p sees only
// when p may read that chamber, so that it can be fixed; other server
// errors are logged, not sent.
func readStatus(p *auth.Principal, err error) (status int, shown bool) {
	var nf *storage.NotFoundError
	var ce *storage.ChamberError
	var fe *forbiddenError
	switch {
	case errors.As(err, &fe):
		return http.StatusForbidden, true
	case errors.As(err, &nf), errors.Is(err, os.ErrNotExist):
		return http.StatusNotFound, true
	case errors.Is(err, storage.ErrInvalidPath):
		return http.StatusBadRequest, true
	case errors.As(err, &ce):
		return http.StatusInternalServerError, mayKnowWhy(p, err)
	default:
		return http.StatusInternalServerError, false
	}
}

// failRead responds to a read that failed with err as readStatus says.
func failRead(ctx context.Context, w http.ResponseWriter, p *auth.Principal, err error) {
	status, shown := readStatus(p, err)
	span := trace.SpanFromContext(ctx)
	span.SetStatus(codes.Error, err.Error())
	noteFailure(ctx, status, err)
	var nf *storage.NotFoundError
	switch {
	case errors.As(err, &nf):
		handleError(ctx, w, status, createResponseWithErrors(nil, []string{nf.Error()}))
	case errors.Is(err, os.ErrNotExist):
		handleError(ctx, w, status, createResponseWithErrors(nil, []string{http.StatusText(status)}))
	case status == http.StatusInternalServerError && shown:
		// say which chamber is broken and why, as the layers view does;
		// handleError would hide it
		errorCounter.Add(ctx, 1, metric.WithAttributes(attribute.Int("http.status_code", status)))
		handleWithStatus(w, status, createResponseWithErrors(nil, []string{err.Error()}))
	default:
		handleError(ctx, w, status, createResponseWithErrors(nil, []string{err.Error()}))
	}
}
