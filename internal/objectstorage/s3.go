package objectstorage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/middleware"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/logging"
	"github.com/aws/smithy-go/metrics/smithyotelmetrics"
	smithymiddleware "github.com/aws/smithy-go/middleware"
	"github.com/aws/smithy-go/tracing/smithyoteltracing"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/samber/lo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

type s3Client struct {
	opts Options

	client   *s3.Client
	tmClient *transfermanager.Client

	serverTime atomic.Pointer[string]

	isFirstHeader atomic.Bool
	serverInfo    atomic.Pointer[ServerInfo]
}

// noopLogger is a logger that discards all log output.
// Used to suppress the default S3 client's verbose logging.
type noopLogger struct{}

func (noopLogger) Logf(_ logging.Classification, _ string, _ ...any) {}

func newS3(ctx context.Context, meterProvider metric.MeterProvider, opts Options) (*s3Client, error) {
	cfg, err := config.LoadDefaultConfig(
		ctx,
		config.WithRegion(opts.Region),
		config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(opts.AccessKeyId, opts.SecretAccessKey, ""),
		),
		config.WithLogger(noopLogger{}), // avoid checksum logs
		config.WithRetryMaxAttempts(defaultRetries),
		config.WithRetryMode(aws.RetryModeAdaptive),
	)
	if err != nil {
		return nil, err
	}

	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = new(opts.Endpoint)
		o.UsePathStyle = opts.UsePathStyle

		o.MeterProvider = smithyotelmetrics.Adapt(meterProvider)
		o.TracerProvider = smithyoteltracing.Adapt(otel.GetTracerProvider())
	})

	tm := transfermanager.New(client, func(o *transfermanager.Options) {
		o.PartSizeBytes = 16 * 1024 * 1024
		o.Concurrency = 1 // 1 as big PUT objects are always parallelized on caller level
	})

	return &s3Client{
		opts:     opts,
		tmClient: tm,
		client:   client,
	}, nil
}

func (s3c *s3Client) Server() ServerInfo {
	return *s3c.serverInfo.Load()
}

func (s3c *s3Client) ServerTime() time.Time {
	val := s3c.serverTime.Load()
	if val == nil {
		log.Panic("BUG: serverTime is not set")
	}

	t, err := time.Parse(http.TimeFormat, *val)
	if err != nil {
		log.Panic("BUG: serverTime is not the proper format")
	}
	return t.UTC()
}

func (s3c *s3Client) CreateBucket(ctx context.Context) error {
	out, err := s3c.client.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket: new(s3c.opts.BucketName),
	})

	if err != nil {
		s3c.storeServerTimeFromErr(err)
		if respErr, ok := errors.AsType[*awshttp.ResponseError](err); ok {
			// BucketAlreadyOwnedByYou or BucketAlreadyExists
			if respErr.HTTPStatusCode() == http.StatusConflict {
				return nil
			}
		}
		return err
	}

	s3c.storeServerTimeFromMetadata(out.ResultMetadata)
	return nil
}

func (s3c *s3Client) ListObjects(ctx context.Context, opts ListObjectsOptions) iter.Seq2[*ObjectInfo, error] {
	paginator := s3.NewListObjectsV2Paginator(s3c.client, &s3.ListObjectsV2Input{
		Bucket:     new(s3c.opts.BucketName),
		Prefix:     opts.Prefix,
		StartAfter: opts.StartAfter,
	})

	return func(yield func(*ObjectInfo, error) bool) {

		for paginator.HasMorePages() {
			page, err := paginator.NextPage(ctx)
			if err != nil {
				s3c.storeServerTimeFromErr(err)
				yield(nil, err)
				return
			}

			s3c.storeServerTimeFromMetadata(page.ResultMetadata)
			for _, obj := range page.Contents {
				respObj := ObjectInfo{
					ETag:         *obj.ETag,
					Key:          *obj.Key,
					LastModified: *obj.LastModified,
				}

				if !yield(&respObj, nil) {
					return
				}
			}
		}
	}
}

func (s3c *s3Client) StatObject(ctx context.Context, objectName string) (*DetailedObjectInfo, error) {
	out, err := s3c.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: new(s3c.opts.BucketName),
		Key:    new(objectName),
	})
	if err != nil {
		s3c.storeServerTimeFromErr(err)
		return nil, toAbstractError(err)
	}

	s3c.storeServerTimeFromMetadata(out.ResultMetadata)
	return &DetailedObjectInfo{
		ETag:         *out.ETag,
		Key:          objectName,
		LastModified: *out.LastModified,
		Size:         *out.ContentLength,
		Metadata:     out.Metadata,
	}, nil
}

func (s3c *s3Client) GetObject(ctx context.Context, objectName string) (*ObjectWithBody, error) {
	out, err := s3c.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: new(s3c.opts.BucketName),
		Key:    new(objectName),
	})
	if err != nil {
		s3c.storeServerTimeFromErr(err)
		return nil, toAbstractError(err)
	}

	s3c.storeServerTimeFromMetadata(out.ResultMetadata)
	return &ObjectWithBody{
		Body: out.Body,
		Info: DetailedObjectInfo{
			ETag:         *out.ETag,
			Key:          objectName,
			LastModified: *out.LastModified,
			Size:         *out.ContentLength,
			Metadata:     out.Metadata,
		},
	}, nil
}

func (s3c *s3Client) PutObject(ctx context.Context, objectName string, reader io.ReadSeeker, size uint64, opts PutObjectOptions) error {
	if opts.IfMatch != nil && opts.IfNoneMatch != nil {
		log.Panic("BUG: cannot use both IfMatch and IfNoneMatch")
	}
	if opts.DisableResend && opts.UseMultipart {
		log.Panic("BUG: cannot use both DisableResend and UseMultipart")
	}

	if opts.UseMultipart {
		out, err := s3c.tmClient.UploadObject(ctx, &transfermanager.UploadObjectInput{
			Bucket:        new(s3c.opts.BucketName),
			Key:           new(objectName),
			Body:          reader,
			Metadata:      opts.UserMetadata,
			IfMatch:       opts.IfMatch,
			IfNoneMatch:   opts.IfNoneMatch,
			ContentType:   &opts.ContentType,
			ContentLength: new(int64(size)),
		})
		if err != nil {
			s3c.storeServerTimeFromErr(err)
			return toAbstractError(err)
		}

		s3c.storeServerTimeFromMetadata(out.ResultMetadata)
	} else {
		var callOpts []func(*s3.Options)
		if opts.DisableResend {
			callOpts = append(callOpts, func(o *s3.Options) {
				o.RetryMaxAttempts = 1
			})
		}

		out, err := s3c.client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:        new(s3c.opts.BucketName),
			Key:           new(objectName),
			Body:          reader,
			Metadata:      opts.UserMetadata,
			IfMatch:       opts.IfMatch,
			IfNoneMatch:   opts.IfNoneMatch,
			ContentType:   &opts.ContentType,
			ContentLength: new(int64(size)),
		}, callOpts...)
		if err != nil {
			s3c.storeServerTimeFromErr(err)
			return toAbstractError(err)
		}

		s3c.storeServerTimeFromMetadata(out.ResultMetadata)
	}

	return nil
}

func (s3c *s3Client) RemoveObjects(ctx context.Context, objectNames []string) error {
	errs := make([]error, 0, len(objectNames))

	const maxBatchSize = 1000
	for i := 0; i < len(objectNames); i += maxBatchSize {
		end := min(i+maxBatchSize, len(objectNames))
		batch := objectNames[i:end]

		out, err := s3c.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: new(s3c.opts.BucketName),
			Delete: &types.Delete{
				Objects: lo.Map(batch, func(item string, index int) types.ObjectIdentifier {
					return types.ObjectIdentifier{Key: new(item)}
				}),
			},
		})
		if err != nil {
			s3c.storeServerTimeFromErr(err)
			return toAbstractError(err)
		}
		s3c.storeServerTimeFromMetadata(out.ResultMetadata)

		for _, respErr := range out.Errors {
			errs = append(errs, fmt.Errorf("deleting object: %s due to %s (%s)",
				*respErr.Key, *respErr.Message, *respErr.Code))
		}
	}
	return errors.Join(errs...)
}

func (s3c *s3Client) storeServerTimeFromErr(err error) {
	if respErr, ok := errors.AsType[*awshttp.ResponseError](err); ok && respErr.HTTPStatusCode() != 0 {
		t := respErr.Response.Header.Get("Date")
		if len(t) == 0 {
			log.Panic("BUG: object storage response is missing the 'Date' header")
		}
		s3c.serverTime.Store(&t)

		if s3c.isFirstHeader.CompareAndSwap(false, true) {
			s3c.serverInfo.Store(new(loadServerInfo(respErr.Response.Header)))
		}
	}
}

func (s3c *s3Client) storeServerTimeFromMetadata(metadata smithymiddleware.Metadata) {
	t, ok := middleware.GetServerTime(metadata)
	if !ok {
		log.Panic("BUG: response is missing ServerTime metadata")
	}
	s3c.serverTime.Store(new(t.Format(http.TimeFormat)))

	if s3c.isFirstHeader.CompareAndSwap(false, true) {
		response := middleware.GetRawResponse(metadata)
		httpResponse, isHttp := response.(*smithyhttp.Response)
		if isHttp {
			s3c.serverInfo.Store(new(loadServerInfo(httpResponse.Header)))
			return
		}
		s3c.isFirstHeader.Store(false)
	}
}

func toAbstractError(err error) error {
	if respErr, ok := errors.AsType[*awshttp.ResponseError](err); ok {
		if respErr.HTTPStatusCode() == http.StatusPreconditionFailed {
			return ErrPreconditionFailed
		}
		if respErr.HTTPStatusCode() == http.StatusNotFound {
			return ErrNoSuchKey
		}
	}
	return err
}
