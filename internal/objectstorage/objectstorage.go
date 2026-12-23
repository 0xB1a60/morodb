package objectstorage

import (
	"context"
	"fmt"
	"log"

	"go.opentelemetry.io/otel/metric"
)

type Type string

const (
	Generic Type = "generic"
	S3      Type = "s3"
)

type Options struct {
	Type Type

	Endpoint string
	Region   string

	AccessKeyId     string
	SecretAccessKey string

	BucketName string

	UsePathStyle bool
}

func New(ctx context.Context, metricProvider metric.MeterProvider, opts Options) (Client, error) {
	if err := validateConfig(opts); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	opts.BucketName = formatBucketName(opts.BucketName)

	var client Client
	var err error

	switch opts.Type {
	case Generic:
		client, err = newGeneric(ctx, opts)
		if err != nil {
			return nil, err
		}

		client, err = addMetrics(client, metricProvider)
		if err != nil {
			log.Panicf("BUG: registering metrics: %v", err)
		}
		client = addTracer(client, opts)
	case S3:
		client, err = newS3(ctx, metricProvider, opts)
		if err != nil {
			return nil, err
		}
	default:
		log.Panicf("BUG: unknown type: %s", opts.Type)
	}

	return client, nil
}
