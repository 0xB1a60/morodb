package objectstorage

import (
	"fmt"

	"github.com/minio/minio-go/v7/pkg/s3utils"
)

func formatBucketName(name string) string {
	return fmt.Sprintf("morodb-%s", name)
}

func validateBucketName(name string) error {
	const (
		minLength = 3
		maxLength = 50
	)

	if len(name) < minLength {
		return fmt.Errorf("bucket name must be at least %d characters long (got %d)", minLength, len(name))
	}

	if len(name) > maxLength {
		return fmt.Errorf("bucket name must not exceed %d characters (got %d)", maxLength, len(name))
	}

	if err := s3utils.CheckValidBucketNameStrict(name); err != nil {
		return fmt.Errorf("validating bucket name: %w", err)
	}
	return nil
}

func validateConfig(cfg Options) error {
	if len(cfg.Endpoint) == 0 {
		return fmt.Errorf("endpoint must not be empty")
	}

	if len(cfg.BucketName) == 0 {
		return fmt.Errorf("bucket name must not be empty")
	}

	if err := validateBucketName(cfg.BucketName); err != nil {
		return fmt.Errorf("invalid bucket name: %w", err)
	}

	if len(cfg.Region) == 0 {
		return fmt.Errorf("region must not be empty")
	}

	if len(cfg.AccessKeyId) == 0 {
		return fmt.Errorf("access key ID must not be empty")
	}

	if len(cfg.SecretAccessKey) == 0 {
		return fmt.Errorf("secret access key must not be empty")
	}
	return nil
}
