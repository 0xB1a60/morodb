package objectstorage

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFormatBucketName(t *testing.T) {
	t.Parallel()

	require.Equal(t, "morodb-data", formatBucketName("data"))
}

func TestValidateBucketName_Valid(t *testing.T) {
	t.Parallel()

	require.NoError(t, validateBucketName("abc"))
	require.NoError(t, validateBucketName("my-bucket.v2"))
	require.NoError(t, validateBucketName(strings.Repeat("a", 50)))
}

func TestValidateBucketName_TooShort(t *testing.T) {
	t.Parallel()

	err := validateBucketName("ab")
	require.Error(t, err)
	require.Contains(t, err.Error(), "at least 3 characters long (got 2)")
}

func TestValidateBucketName_TooLong(t *testing.T) {
	t.Parallel()

	err := validateBucketName(strings.Repeat("a", 51))
	require.Error(t, err)
	require.Contains(t, err.Error(), "must not exceed 50 characters (got 51)")
}

func TestValidateBucketName_LengthCountsBytes(t *testing.T) {
	t.Parallel()

	// 2 runes, 4 bytes: passes the length check, fails the strict charset check
	err := validateBucketName("éé")
	require.Error(t, err)
	require.Contains(t, err.Error(), "validating bucket name")
}

func TestValidateBucketName_InvalidCharacters(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"Upper", "under_score", "spa ce", "-leading", "trailing-", "dou..ble", "192.168.1.1"} {
		err := validateBucketName(name)
		require.Error(t, err, name)
		require.Contains(t, err.Error(), "validating bucket name", name)
	}
}

func TestValidateConfig(t *testing.T) {
	t.Parallel()

	valid := Options{
		Endpoint:        "http://localhost:9000",
		Region:          "us-east-1",
		AccessKeyId:     "key",
		SecretAccessKey: "secret",
		BucketName:      "data",
	}
	require.NoError(t, validateConfig(valid))

	cases := []struct {
		mutate func(o *Options)
		want   string
	}{
		{func(o *Options) { o.Endpoint = "" }, "endpoint must not be empty"},
		{func(o *Options) { o.BucketName = "" }, "bucket name must not be empty"},
		{func(o *Options) { o.BucketName = "x" }, "invalid bucket name"},
		{func(o *Options) { o.Region = "" }, "region must not be empty"},
		{func(o *Options) { o.AccessKeyId = "" }, "access key ID must not be empty"},
		{func(o *Options) { o.SecretAccessKey = "" }, "secret access key must not be empty"},
	}
	for _, c := range cases {
		o := valid
		c.mutate(&o)
		err := validateConfig(o)
		require.Error(t, err, c.want)
		require.Contains(t, err.Error(), c.want)
	}
}

func TestValidateConfig_ChecksInOrder(t *testing.T) {
	t.Parallel()

	// everything is missing, the endpoint is reported first
	err := validateConfig(Options{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "endpoint must not be empty")
}
