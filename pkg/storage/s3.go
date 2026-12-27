package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/steviebps/realm/helper/logging"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// S3Storage stores entries as objects in an Amazon S3 (or S3-compatible)
// bucket, using the same object layout as GCSStorage (see bucketLayout).
type S3Storage struct {
	bucketLayout
	client *s3.Client
	bucket string
	tracer trace.Tracer
}

var (
	_ Storage = (*S3Storage)(nil)
	_ Scanner = (*S3Storage)(nil)
)

// NewS3Storage creates S3-backed storage. Options:
//
//	bucket          (required) bucket name: a general purpose bucket, as
//	                subtree reads list it in key order (directory buckets do not)
//	region          AWS region; defaults to the SDK's resolution (AWS_REGION, profile, …)
//	prefix          optional key prefix so several realms can share a bucket
//	endpoint        optional custom endpoint for S3-compatible stores (MinIO, LocalStack)
//	force_path_style "true" to use path-style addressing (needed by most S3-compatible stores)
//
// Credentials come from the standard AWS chain (environment, shared config,
// IRSA / pod identity on Kubernetes, instance role).
func NewS3Storage(conf map[string]string) (Storage, error) {
	if conf["bucket"] == "" {
		return nil, fmt.Errorf("'bucket' must be set")
	}

	var loadOpts []func(*awsconfig.LoadOptions) error
	if region := conf["region"]; region != "" {
		loadOpts = append(loadOpts, awsconfig.WithRegion(region))
	}
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(), loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("could not load AWS config: %w", err)
	}

	forcePathStyle := false
	if v := conf["force_path_style"]; v != "" {
		if forcePathStyle, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("'force_path_style' must be a boolean: %w", err)
		}
	}

	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint := conf["endpoint"]; endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		o.UsePathStyle = forcePathStyle
	})

	return &S3Storage{
		bucketLayout: newBucketLayout(conf["prefix"]),
		client:       client,
		bucket:       conf["bucket"],
		tracer:       otel.Tracer("github.com/steviebps/realm"),
	}, nil
}

// Get implements [Storage].
func (s *S3Storage) Get(ctx context.Context, logicalPath string) (*StorageEntry, error) {
	ctx, span := s.tracer.Start(ctx, "S3Storage Get", trace.WithAttributes(attribute.String("realm.s3.logicalPath", logicalPath)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("get operation")

	if err := ValidatePath(logicalPath); err != nil {
		recordError(span, err)
		return nil, err
	}

	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(logicalPath)),
	})
	if err != nil {
		recordError(span, err)
		var nsk *types.NoSuchKey
		if errors.As(err, &nsk) {
			return nil, &NotFoundError{logicalPath}
		}
		return nil, err
	}
	defer out.Body.Close()

	value, err := io.ReadAll(out.Body)
	if err != nil {
		recordError(span, err)
		return nil, err
	}

	return &StorageEntry{Key: logicalPath, Value: value}, nil
}

// Put implements [Storage].
func (s *S3Storage) Put(ctx context.Context, e StorageEntry) error {
	ctx, span := s.tracer.Start(ctx, "S3Storage Put", trace.WithAttributes(attribute.String("realm.s3.entry.key", e.Key)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("logicalPath", e.Key).Msg("put operation")

	if err := ValidatePath(e.Key); err != nil {
		recordError(span, err)
		return err
	}

	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(s.objectKey(e.Key)),
		Body:        bytes.NewReader(e.Value),
		ContentType: aws.String("application/json"),
	})
	if err != nil {
		recordError(span, err)
		return fmt.Errorf("failed to put: %w", err)
	}

	return nil
}

// Delete implements [Storage]. It asks whether the key exists in a request
// of its own, before the delete: of two concurrent deletes of a key, both
// may succeed.
func (s *S3Storage) Delete(ctx context.Context, logicalPath string) error {
	ctx, span := s.tracer.Start(ctx, "S3Storage Delete", trace.WithAttributes(attribute.String("realm.s3.logicalPath", logicalPath)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("delete operation")

	if err := ValidatePath(logicalPath); err != nil {
		recordError(span, err)
		return err
	}

	key := s.objectKey(logicalPath)
	// S3 deletes are idempotent, so check existence to report NotFoundError
	// consistently with the other backends.
	if _, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)}); err != nil {
		recordError(span, err)
		var nf *types.NotFound
		if errors.As(err, &nf) {
			return &NotFoundError{logicalPath}
		}
		return err
	}

	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)}); err != nil {
		recordError(span, err)
		return fmt.Errorf("failed to delete: %w", err)
	}

	return nil
}

// List implements [Storage].
func (s *S3Storage) List(ctx context.Context, prefix string) ([]string, error) {
	ctx, span := s.tracer.Start(ctx, "S3Storage List", trace.WithAttributes(attribute.String("realm.s3.prefix", prefix)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("prefix", prefix).Msg("list operation")

	if err := ValidatePath(prefix); err != nil {
		recordError(span, err)
		return nil, err
	}

	listing := s.listing(prefix)
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket:    aws.String(s.bucket),
		Prefix:    aws.String(listing.Prefix),
		Delimiter: aws.String("/"),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			recordError(span, err)
			return nil, fmt.Errorf("failed to list objects: %w", err)
		}
		for _, cp := range page.CommonPrefixes {
			listing.addPrefix(aws.ToString(cp.Prefix))
		}
		for _, obj := range page.Contents {
			listing.addObject(aws.ToString(obj.Key))
		}
	}

	return listing.result(), nil
}

// Scan yields the entry at prefix and every entry below it, in key order (see
// Scanner): one listing of the objects under it, then a Get of each entry,
// scanFetchWindow at a time.
func (s *S3Storage) Scan(ctx context.Context, prefix string) iter.Seq2[*StorageEntry, error] {
	return s.scan(ctx, s.tracer, "S3Storage Scan", prefix, s.listRange, s.Get)
}

// ScanKeys yields the keys Scan would yield, from the listing alone.
func (s *S3Storage) ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return scanKeysOf(s.scan(ctx, s.tracer, "S3Storage ScanKeys", prefix, s.listRange, nil))
}

// listRange lists the object keys under prefix after start (see
// bucketLister). ListObjectsV2 lists in key order from StartAfter, and has
// no end bound, so it stops paging once add returns false.
func (s *S3Storage) listRange(ctx context.Context, prefix, start string, add func(string) bool) error {
	ctx, span := s.tracer.Start(ctx, "S3Storage listRange", trace.WithAttributes(attribute.String("realm.s3.prefix", prefix), attribute.String("realm.s3.start", start)))
	defer span.End()

	in := &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket)}
	if prefix != "" {
		in.Prefix = aws.String(prefix)
	}
	if start != "" {
		in.StartAfter = aws.String(start)
	}
	paginator := s3.NewListObjectsV2Paginator(s.client, in)
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			recordError(span, err)
			return fmt.Errorf("failed to list objects: %w", err)
		}
		for _, obj := range page.Contents {
			if !add(aws.ToString(obj.Key)) {
				return nil
			}
		}
	}
	return nil
}

// Close implements [Storage]. The S3 client has nothing to close.
func (s *S3Storage) Close(ctx context.Context) error {
	return nil
}
