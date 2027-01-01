package objectstorage

import (
	"context"
	"fmt"
	"io"
	"iter"
	"time"
)

var (
	ErrPreconditionFailed = fmt.Errorf("precondition failed")
	ErrNoSuchKey          = fmt.Errorf("no such key")
)

type ObjectInfo struct {
	ETag string

	Key          string
	LastModified time.Time
}

type DetailedObjectInfo struct {
	ETag string

	Key          string
	Size         int64
	LastModified time.Time

	Metadata map[string]string
}

type BucketInfo struct {
	Name string
}

type ListObjectsOptions struct {
	Prefix     *string
	StartAfter *string
}

type PutObjectOptions struct {
	UserMetadata map[string]string

	UseMultipart bool

	// DisableResend sends the object once, an upload that fails is not sent again. Cannot be used with UseMultipart.
	// With IfNoneMatch, an object that was stored but whose reply was lost is refused when it is sent again, which
	// looks as if someone else has written it
	DisableResend bool

	IfMatch     *string
	IfNoneMatch *string

	ContentType string
}

type ObjectWithBody struct {
	Body io.ReadCloser

	Info DetailedObjectInfo
}

type ServerInfo struct {
	// related to issue https://github.com/pgsty/silo/issues/463
	IsMinioFamily bool
}

type Client interface {
	Server() ServerInfo
	ServerTime() time.Time
	CreateBucket(ctx context.Context) error
	ListObjects(ctx context.Context, opts ListObjectsOptions) iter.Seq2[*ObjectInfo, error]
	StatObject(ctx context.Context, objectName string) (*DetailedObjectInfo, error)
	GetObject(ctx context.Context, objectName string) (*ObjectWithBody, error)
	PutObject(ctx context.Context, objectName string, reader io.ReadSeeker, size uint64, opts PutObjectOptions) error
	RemoveObjects(ctx context.Context, objectNames []string) error
}
