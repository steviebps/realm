package storage

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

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
// then sends no credentials.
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

	return &GCSStorage{
		bucketLayout: newBucketLayout(conf["prefix"]),
		client:       client,
		bucket:       client.Bucket(conf["bucket"]),
		tracer:       otel.Tracer("github.com/steviebps/realm"),
	}, nil
}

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
		recordError(span, err)
		return nil, gcsError(logicalPath, err)
	}
	defer r.Close()

	value, err := io.ReadAll(r)
	if err != nil {
		recordError(span, err)
		return nil, err
	}

	return &StorageEntry{Key: logicalPath, Value: value}, nil
}

func (s *GCSStorage) Put(ctx context.Context, e StorageEntry) error {
	ctx, span := s.tracer.Start(ctx, "GCSStorage Put", trace.WithAttributes(attribute.String("realm.gcs.entry.key", e.Key)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("logicalPath", e.Key).Msg("put operation")

	if err := ValidatePath(e.Key); err != nil {
		recordError(span, err)
		return err
	}

	// Cancelling the writer's context is how an upload is abandoned: it ends
	// the upload if Write fails before Close.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	w := s.bucket.Object(s.objectKey(e.Key)).NewWriter(ctx)
	md5Array := md5.Sum(e.Value)
	w.MD5 = md5Array[:]
	w.ContentType = "application/json"
	// Entries are small: upload each in one request, without the 16 MiB
	// buffer a Writer otherwise allocates to resume chunked uploads. That
	// buffer also serves retries, which writes without preconditions never
	// get.
	w.ChunkSize = 0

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
		recordError(span, err)
		if err = gcsError(logicalPath, err); isNotFoundErr(err) {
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

func (s *GCSStorage) List(ctx context.Context, prefix string) ([]string, error) {
	ctx, span := s.tracer.Start(ctx, "GCSStorage List", trace.WithAttributes(attribute.String("realm.gcs.prefix", prefix)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("prefix", prefix).Msg("list operation")

	if err := ValidatePath(prefix); err != nil {
		recordError(span, err)
		return nil, err
	}

	listPrefix := s.listPrefix(prefix)
	query := &gcs.Query{Prefix: listPrefix, Delimiter: "/"}
	// Only names are needed, so the listing fetches nothing else.
	if err := query.SetAttrSelection([]string{"Name"}); err != nil {
		recordError(span, err)
		return nil, err
	}
	iter := s.bucket.Objects(ctx, query)

	keys := make([]string, 0)
	for {
		attrs, err := iter.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			recordError(span, err)
			return nil, fmt.Errorf("failed to list objects: %w", err)
		}

		switch {
		case attrs.Prefix != "":
			// "subdirectory"
			keys = append(keys, strings.TrimPrefix(attrs.Prefix, listPrefix))
		case attrs.Name == entryIn(listPrefix):
			// file
			keys = append(keys, ".")
		}
	}

	slices.Sort(keys)

	return keys, nil
}

func (s *GCSStorage) Close(ctx context.Context) error {
	return s.client.Close()
}
