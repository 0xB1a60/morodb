package objectstorage

import (
	"context"
	"errors"
	"io"
	"iter"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const (
	defaultRetries = 5
)

type genericClient struct {
	opts Options

	client     *minio.Client
	coreClient *minio.Core

	serverTime *atomic.Pointer[string]

	serverInfo *atomic.Pointer[ServerInfo]
}

func newGeneric(_ context.Context, opts Options) (*genericClient, error) {
	bl := minio.BucketLookupAuto
	if opts.UsePathStyle {
		bl = minio.BucketLookupPath
	}

	secure := strings.HasPrefix(opts.Endpoint, "https")

	endpoint := strings.ReplaceAll(opts.Endpoint, "https://", "")
	endpoint = strings.ReplaceAll(endpoint, "http://", "")

	baseTransport, err := minio.DefaultTransport(secure)
	if err != nil {
		return nil, err
	}

	transport := &headerCaptureRoundTripper{
		base: baseTransport,
	}

	var serverTime atomic.Pointer[string]
	var serverInfo atomic.Pointer[ServerInfo]
	var initial atomic.Bool
	transport.onResponse = func(resp *http.Response) {
		serverTime.Store(new(resp.Header.Get("Date")))

		if initial.CompareAndSwap(false, true) {
			serverInfo.Store(new(loadServerInfo(resp.Header)))
		}
	}

	client, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(opts.AccessKeyId, opts.SecretAccessKey, ""),
		Secure:       secure,
		Region:       opts.Region,
		MaxRetries:   defaultRetries,
		BucketLookup: bl,
		Transport:    transport,
	})
	if err != nil {
		return nil, err
	}

	core := &minio.Core{Client: client}

	return &genericClient{
		opts:       opts,
		coreClient: core,
		client:     client,
		serverTime: &serverTime,
		serverInfo: &serverInfo,
	}, nil
}

// headerCaptureRoundTripper wraps an http.RoundTripper so callers can inspect
// response headers (such as "Date") that the minio-go SDK doesn't expose
// directly through its high-level API.
type headerCaptureRoundTripper struct {
	base       http.RoundTripper
	onResponse func(*http.Response)
}

func (r *headerCaptureRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err == nil {
		r.onResponse(resp)
	}
	return resp, err
}

func (gc *genericClient) Server() ServerInfo {
	return *gc.serverInfo.Load()
}

func (gc *genericClient) ServerTime() time.Time {
	val := gc.serverTime.Load()
	if val == nil {
		log.Panic("BUG: serverTime is not set")
	}

	t, err := time.Parse(http.TimeFormat, *val)
	if err != nil {
		log.Panic("BUG: serverTime is not the proper format")
	}
	return t.UTC()
}

func (gc *genericClient) CreateBucket(ctx context.Context) error {
	if err := gc.client.MakeBucket(ctx, gc.opts.BucketName, minio.MakeBucketOptions{}); err != nil {
		errResp := minio.ToErrorResponse(err)
		switch errResp.Code {
		case minio.BucketAlreadyOwnedByYou, minio.BucketAlreadyExists:
			return nil
		default:
			return toMinioAbstractError(err)
		}
	}
	return nil
}

func (gc *genericClient) ListObjects(ctx context.Context, opts ListObjectsOptions) iter.Seq2[*ObjectInfo, error] {
	listOpts := minio.ListObjectsOptions{
		Recursive: true,
	}
	if opts.Prefix != nil {
		listOpts.Prefix = *opts.Prefix
	}
	if opts.StartAfter != nil {
		listOpts.StartAfter = *opts.StartAfter
	}

	objects := gc.client.ListObjects(ctx, gc.opts.BucketName, listOpts)

	return func(yield func(*ObjectInfo, error) bool) {
		for objectInfo := range objects {
			if objectInfo.Err != nil {
				yield(nil, toMinioAbstractError(objectInfo.Err))
				return
			}

			oi := ObjectInfo{
				ETag:         objectInfo.ETag,
				Key:          objectInfo.Key,
				LastModified: objectInfo.LastModified,
			}
			if !yield(&oi, nil) {
				return
			}
		}
	}
}

func (gc *genericClient) StatObject(ctx context.Context, objectName string) (*DetailedObjectInfo, error) {
	object, err := gc.client.StatObject(ctx, gc.opts.BucketName, objectName, minio.StatObjectOptions{})
	if err != nil {
		return nil, toMinioAbstractError(err)
	}

	return &DetailedObjectInfo{
		ETag:         object.ETag,
		Key:          objectName,
		LastModified: object.LastModified,
		Size:         object.Size,
		Metadata:     headerToMap(object.Metadata),
	}, nil
}

func headerToMap(h http.Header) map[string]string {
	m := make(map[string]string, len(h))
	for key := range h {
		m[strings.TrimPrefix(strings.ToLower(key), "x-amz-meta-")] = h.Get(key)
	}
	return m
}

func (gc *genericClient) GetObject(ctx context.Context, objectName string) (*ObjectWithBody, error) {
	object, stat, _, err := gc.coreClient.GetObject(ctx, gc.opts.BucketName, objectName, minio.GetObjectOptions{})
	if err != nil {
		return nil, toMinioAbstractError(err)
	}

	return &ObjectWithBody{
		Body: object,
		Info: DetailedObjectInfo{
			ETag:         stat.ETag,
			Key:          objectName,
			LastModified: stat.LastModified,
			Size:         stat.Size,
			Metadata:     headerToMap(stat.Metadata),
		},
	}, nil
}

func (gc *genericClient) PutObject(ctx context.Context, objectName string, reader io.ReadSeeker, size uint64, opts PutObjectOptions) error {
	if opts.IfMatch != nil && opts.IfNoneMatch != nil {
		log.Panic("BUG: cannot use both IfMatch and IfNoneMatch")
	}
	if opts.DisableResend && opts.UseMultipart {
		log.Panic("BUG: cannot use both DisableResend and UseMultipart")
	}

	putOpts := minio.PutObjectOptions{
		ContentType:      opts.ContentType,
		UserMetadata:     opts.UserMetadata,
		DisableMultipart: !opts.UseMultipart,
	}
	if opts.IfMatch != nil {
		putOpts.SetMatchETag(*opts.IfMatch)
	}
	if opts.IfNoneMatch != nil {
		putOpts.SetMatchETagExcept(*opts.IfNoneMatch)
	}

	var body io.Reader = reader
	if opts.DisableResend {
		// there is no option for it, but a body that cannot seek is sent only once
		body = struct{ io.Reader }{reader}
	}

	_, err := gc.client.PutObject(ctx, gc.opts.BucketName, objectName, body, int64(size), putOpts)
	if err != nil {
		return toMinioAbstractError(err)
	}
	return nil
}

func (gc *genericClient) RemoveObjects(ctx context.Context, objectNames []string) error {
	objectsIter := func(yield func(minio.ObjectInfo) bool) {
		for _, objectName := range objectNames {
			object := minio.ObjectInfo{
				Key: objectName,
			}
			if !yield(object) {
				return
			}
		}
	}

	res, err := gc.client.RemoveObjectsWithIter(ctx, gc.opts.BucketName, objectsIter, minio.RemoveObjectsOptions{})
	if err != nil {
		return toMinioAbstractError(err)
	}

	errs := make([]error, 0)
	for object := range res {
		if object.Err != nil {
			errs = append(errs, object.Err)
		}
	}
	return errors.Join(errs...)
}

func toMinioAbstractError(err error) error {
	errCode := minio.ToErrorResponse(err).Code
	switch errCode {
	case minio.PreconditionFailed:
		return ErrPreconditionFailed
	case minio.NoSuchKey:
		return ErrNoSuchKey
	default:
		return err
	}
}
