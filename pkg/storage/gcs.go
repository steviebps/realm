package storage

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"iter"

	gcs "cloud.google.com/go/storage"
	"github.com/steviebps/realm/helper/logging"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

// GCSStorage stores entries as objects in a Google Cloud Storage bucket,
// using the same object layout as S3Storage (see bucketLayout).
type GCSStorage struct {
	bucketLayout
	client *gcs.Client
	bucket *gcs.BucketHandle
	tracer trace.Tracer
}

var (
	_ Storage = (*GCSStorage)(nil)
	_ Scanner = (*GCSStorage)(nil)
)

// NewGCSStorage creates Google Cloud Storage-backed storage. Options:
//
//	bucket    (required) bucket name
//	prefix    optional key prefix so several realms can share a bucket
//	endpoint  optional custom endpoint, such as a regional or Private Service
//	          Connect endpoint ("https://storage.us-east1.rep.googleapis.com/storage/v1/")
//
// Credentials come from the standard Google chain (Application Default
// Credentials: GOOGLE_APPLICATION_CREDENTIALS, gcloud, workload identity on
// Kubernetes, the metadata server). To use an emulator such as
// fake-gcs-server, set STORAGE_EMULATOR_HOST rather than endpoint: the client
// then sends no credentials, and reads objects from that host, which must be
// the emulator's public host (fake-gcs-server -public-host) or reads 404.
func NewGCSStorage(conf map[string]string) (Storage, error) {
	if conf["bucket"] == "" {
		return nil, fmt.Errorf("'bucket' must be set")
	}

	var opts []option.ClientOption
	if endpoint := conf["endpoint"]; endpoint != "" {
		opts = append(opts, option.WithEndpoint(endpoint))
	}
	client, err := gcs.NewClient(context.Background(), opts...)
	if err != nil {
		return nil, fmt.Errorf("could not create the GCS client: %w", err)
	}

	return newGCSStorage(client, conf), nil
}

func newGCSStorage(client *gcs.Client, conf map[string]string) *GCSStorage {
	return &GCSStorage{
		bucketLayout: newBucketLayout(conf["prefix"]),
		client:       client,
		// By default the client retries only reads, as a write it sends again
		// could replace another writer's. Here there is none: one server
		// writes to a bucket, and Update holds the key's lock meanwhile.
		bucket: client.Bucket(conf["bucket"]).Retryer(gcs.WithPolicy(gcs.RetryAlways)),
		tracer: otel.Tracer("github.com/steviebps/realm"),
	}
}

// Get implements [Storage].
func (s *GCSStorage) Get(ctx context.Context, logicalPath string) (*StorageEntry, error) {
	ctx, span := s.tracer.Start(ctx, "GCSStorage Get", trace.WithAttributes(attribute.String("realm.gcs.logicalPath", logicalPath)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("get operation")

	if err := ValidatePath(logicalPath); err != nil {
		recordError(span, err)
		return nil, err
	}

	r, err := s.bucket.Object(s.objectKey(logicalPath)).NewReader(ctx)
	if err != nil {
		err = gcsError(logicalPath, err)
		recordError(span, err)
		return nil, err
	}
	defer r.Close()

	value, err := io.ReadAll(r)
	if err != nil {
		recordError(span, err)
		return nil, err
	}

	return &StorageEntry{Key: logicalPath, Value: value}, nil
}

// Put implements [Storage].
func (s *GCSStorage) Put(ctx context.Context, e StorageEntry) error {
	ctx, span := s.tracer.Start(ctx, "GCSStorage Put", trace.WithAttributes(attribute.String("realm.gcs.entry.key", e.Key)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("logicalPath", e.Key).Msg("put operation")

	if err := ValidatePath(e.Key); err != nil {
		recordError(span, err)
		return err
	}

	w := s.bucket.Object(s.objectKey(e.Key)).NewWriter(ctx)
	md5Array := md5.Sum(e.Value)
	w.MD5 = md5Array[:]
	w.ContentType = "application/json"
	// The client buffers a chunk, 16 MiB by default, to send it again when the
	// request fails. A chunk larger than the entry holds it all, so that it
	// goes in one request; one of its exact size would start a resumable
	// upload of several.
	w.ChunkSize = len(e.Value) + 1

	if _, err := w.Write(e.Value); err != nil {
		recordError(span, err)
		return fmt.Errorf("failed to put: %w", err)
	}

	if err := w.Close(); err != nil {
		recordError(span, err)
		return fmt.Errorf("failed to put: %w", err)
	}

	return nil
}

// Delete implements [Storage].
func (s *GCSStorage) Delete(ctx context.Context, logicalPath string) error {
	ctx, span := s.tracer.Start(ctx, "GCSStorage Delete", trace.WithAttributes(attribute.String("realm.gcs.logicalPath", logicalPath)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("delete operation")

	if err := ValidatePath(logicalPath); err != nil {
		recordError(span, err)
		return err
	}

	err := s.bucket.Object(s.objectKey(logicalPath)).Delete(ctx)
	if err != nil {
		err = gcsError(logicalPath, err)
		recordError(span, err)
		if isNotFoundErr(err) {
			return err
		}
		return fmt.Errorf("failed to delete: %w", err)
	}

	return nil
}

// gcsError maps the client's "object does not exist" to a NotFoundError for
// logicalPath. The client may wrap it (the JSON API does), so it is matched
// with errors.Is.
func gcsError(logicalPath string, err error) error {
	if errors.Is(err, gcs.ErrObjectNotExist) {
		return &NotFoundError{logicalPath}
	}
	return err
}

// List implements [Storage].
func (s *GCSStorage) List(ctx context.Context, prefix string) ([]string, error) {
	ctx, span := s.tracer.Start(ctx, "GCSStorage List", trace.WithAttributes(attribute.String("realm.gcs.prefix", prefix)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("prefix", prefix).Msg("list operation")

	if err := ValidatePath(prefix); err != nil {
		recordError(span, err)
		return nil, err
	}

	listing := s.listing(prefix)
	query := &gcs.Query{Prefix: listing.Prefix, Delimiter: "/"}
	// Only names are needed, so the listing fetches nothing else. "Name" is
	// a known attribute, so this cannot fail.
	_ = query.SetAttrSelection([]string{"Name"})
	iter := s.bucket.Objects(ctx, query)
	for {
		attrs, err := iter.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			recordError(span, err)
			return nil, fmt.Errorf("failed to list objects: %w", err)
		}
		if attrs.Prefix != "" {
			listing.addPrefix(attrs.Prefix)
		} else {
			listing.addObject(attrs.Name)
		}
	}

	return listing.result(), nil
}

// Scan yields the entry at prefix and every entry below it, in key order (see
// Scanner): one listing of the objects under it, then a Get of each entry,
// scanFetchWindow at a time.
func (s *GCSStorage) Scan(ctx context.Context, prefix string) iter.Seq2[*StorageEntry, error] {
	return s.scan(ctx, s.tracer, "GCSStorage Scan", prefix, s.listRange, s.Get)
}

// ScanKeys yields the keys Scan would yield, from the listing alone.
func (s *GCSStorage) ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return scanKeysOf(s.scan(ctx, s.tracer, "GCSStorage ScanKeys", prefix, s.listRange, nil))
}

// listRange lists the object keys under prefix from start (see
// bucketLister). It lists in key order from StartOffset, until add returns
// false.
func (s *GCSStorage) listRange(ctx context.Context, prefix, start string, add func(string) bool) error {
	ctx, span := s.tracer.Start(ctx, "GCSStorage listRange", trace.WithAttributes(attribute.String("realm.gcs.prefix", prefix), attribute.String("realm.gcs.start", start)))
	defer span.End()

	query := &gcs.Query{Prefix: prefix, StartOffset: start}
	// "Name" is a known attribute, so this cannot fail
	_ = query.SetAttrSelection([]string{"Name"})
	objects := s.bucket.Objects(ctx, query)
	for {
		attrs, err := objects.Next()
		if errors.Is(err, iterator.Done) {
			return nil
		}
		if err != nil {
			recordError(span, err)
			return fmt.Errorf("failed to list objects: %w", err)
		}
		if !add(attrs.Name) {
			return nil
		}
	}
}

// Close implements [Storage].
func (s *GCSStorage) Close(ctx context.Context) error {
	return s.client.Close()
}
