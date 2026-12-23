package endpoints

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// ExpireMarker needs either time or ttl. Giving both is not valid.
type ExpireMarker struct {
	// Absolute expiry time, must be in UTC. The precision is in seconds
	Time *time.Time `json:"time,omitempty" format:"date-time"`
	// Expiry in seconds from the time of the write, must be greater than 0
	TTL *uint64 `json:"ttl,omitempty" minimum:"1"`
}

type KVSet struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`

	// Only write if the current version equals this value. 0 means that the key must not exist.
	// Cannot be 0 when deleting, and cannot be combined with X-BATCH.
	// At most 10240 items in a single request can have it.
	ExpectedVersion *uint64 `json:"expected_version"`

	// JSON object of at most 16 MiB. Required unless is_deleted is true, in which case it must be omitted.
	// An object {"morodb_internal": true, "type": "write_timestamp"} inside it (not the whole value)
	// is replaced by the time of the write, as an RFC3339 string in UTC.
	Value     NilNoCopyRawMessage `json:"value,omitempty" swaggertype:"object"`
	IsDeleted bool                `json:"is_deleted"`

	// Must be omitted when is_deleted is true
	ExpiresAt *ExpireMarker `json:"expires_at,omitempty"`
}

type SetVersion struct {
	Version uint64 `json:"version" validate:"required"`
}

// setKey godoc
//
//	@Summary      Set a single key
//	@Description  Creates, updates or deletes one key in one keyspace. The request body is the raw value to store:
//	@Description  a JSON object of at most 16 MiB, with no whitespace before the opening brace.
//	@Description  An object `{"morodb_internal": true, "type": "write_timestamp"}` inside the value (not the whole value)
//	@Description  is replaced by the time of the write, as an RFC3339 string in UTC.
//	@Description  Use the delete query parameter to delete the key instead of setting it. The body must then be empty and expires-at must not be set.
//	@Description  Use expect-version for optimistic concurrency: the write only succeeds if the key's current version matches.
//	@Description  An expect-version of 0 means that the key must not exist; it cannot be used with delete. expect-version cannot be combined with X-BATCH.
//	@Description  With X-BATCH, if concurrent requests write the same key, only the last value is stored. The earlier ones are dropped, but their requests still succeed.
//	@Description  Use expires-at to make the key expire, either at an absolute UTC time (RFC3339, e.g. `2026-12-31T23:59:59Z`, any fraction of a second is dropped)
//	@Description  or after a TTL in seconds, written as `+` followed by an integer greater than 0.
//	@Description  The `+` must be URL-encoded, e.g. `expires-at=%2B60` for 60 seconds.
//	@Description  Returns the new version of the key.
//	@Description  Both PUT and POST are accepted.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Param        keyspace        path    string  true   "Keyspace containing the key"
//	@Param        key             path    string  true   "Key to set"
//	@Param        delete          query   bool    false  "Delete the key instead of setting it"  default(false)
//	@Param        expect-version  query   uint64  false  "Only apply the write if the key's current version equals this value; 0 means the key must not exist"
//	@Param        expires-at      query   string  false  "Expiry: an RFC3339 timestamp in UTC with a precision of seconds, or + (URL-encoded as %2B) followed by a number of seconds"
//	@Param        body            body    object  false  "JSON object to store (max 16 MiB). Required unless delete is true, in which case it must be empty"
//	@Param        X-BATCH         header  bool    false  "Apply the write using batch mode; cannot be combined with expected versions"  default(false)
//	@Success      200  {object}  SetVersion     "Version assigned to the key"
//	@Failure      400  {object}  ErrorResponse  "Invalid query parameter, header or body, or user error (e.g. version mismatch)"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Failure      503  {object}  ErrorResponse  "Retries exhausted; the request may be retried"
//	@Router       /kvs/set/{keyspace}/{key} [put]
//	@Router       /kvs/set/{keyspace}/{key} [post]
func (e *Endpoints) setKey(c *echo.Context) error {
	const deleteQueryParam = "delete"
	isDeleted, err := boolQueryParam(c, deleteQueryParam)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	const expectVersionQueryParam = "expect-version"
	expectVersion, err := uint64QueryParam(c, expectVersionQueryParam)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	expMarker, err := expireMarkerFromQuery(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	// Maximum body size is 1GB as it is limited by the middleware
	body, err := io.ReadAll(c.Request().Body)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	setOpts, err := setOptions(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	res, err := e.db.SetKVs(c.Request().Context(), []types.KVSet{
		{
			Keyspace:        c.Param(keyspacePathParam),
			Key:             c.Param(keyPathParam),
			ExpectedVersion: expectVersion,
			Value:           body,
			IsDeleted:       isDeleted,
			ExpiresAt:       expMarker,
		},
	}, setOpts...)
	if err != nil {
		return respondError(c, err)
	}

	return c.JSON(http.StatusOK, SetVersion{
		Version: res.Version,
	})
}

// setFromBody godoc
//
//	@Summary      Set multiple keys (request body)
//	@Description  Creates, updates or deletes one or more keys across one or more keyspaces in a single call.
//	@Description  The request body is a JSON array; each item names a keyspace and key and carries its own value,
//	@Description  deletion flag, expected version and expiry.
//	@Description  An object `{"morodb_internal": true, "type": "write_timestamp"}` inside a value (not the whole value)
//	@Description  is replaced by the time of the write, as an RFC3339 string in UTC.
//	@Description  At least one item is required, a key may appear only once, and the total size must not exceed 512 MiB.
//	@Description  At most 10240 items can have an expected version.
//	@Description  With X-BATCH, if concurrent requests write the same key, only the last value is stored. The earlier ones are dropped, but their requests still succeed.
//	@Description  Returns a single version for the whole write.
//	@Description  Both PUT and POST are accepted.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Param        body     body    []KVSet  true   "Keys to set or delete"
//	@Param        X-BATCH  header  bool     false  "Apply the write using batch mode; cannot be combined with expected versions"  default(false)
//	@Success      200  {object}  SetVersion     "Version assigned to the write"
//	@Failure      400  {object}  ErrorResponse  "Invalid request body or header, or user error (e.g. version mismatch)"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Failure      503  {object}  ErrorResponse  "Retries exhausted; the request may be retried"
//	@Router       /kvs/set [put]
//	@Router       /kvs/set [post]
func (e *Endpoints) setFromBody(c *echo.Context) error {
	var body []KVSet
	if err := c.Bind(&body); err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	setOpts, err := setOptions(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	res, err := e.db.SetKVs(c.Request().Context(), lo.Map(body, func(item KVSet, index int) types.KVSet {
		return types.KVSet{
			Keyspace:        item.Keyspace,
			Key:             item.Key,
			Value:           types.JSON(item.Value),
			IsDeleted:       item.IsDeleted,
			ExpectedVersion: item.ExpectedVersion,
			ExpiresAt:       toExpireMarker(item.ExpiresAt),
		}
	}), setOpts...)
	if err != nil {
		return respondError(c, err)
	}

	return c.JSON(http.StatusOK, SetVersion{
		Version: res.Version,
	})
}

func toExpireMarker(expiresAt *ExpireMarker) *expiremarker.ExpireMarker {
	if expiresAt == nil {
		return nil
	}
	return &expiremarker.ExpireMarker{
		Time: expiresAt.Time,
		TTL:  expiresAt.TTL,
	}
}

func setOptions(c *echo.Context) ([]morodb.SetOption, error) {
	const batchHeader = "X-BATCH"
	batch, err := boolHeader(c, batchHeader)
	if err != nil {
		return nil, err
	}

	if batch {
		return []morodb.SetOption{
			morodb.WithSetBatch(),
		}, nil
	}
	return nil, nil
}

func expireMarkerFromQuery(c *echo.Context) (*expiremarker.ExpireMarker, error) {
	const expiresAtQueryParam = "expires-at"
	param := c.QueryParam(expiresAtQueryParam)
	if param == "" {
		return nil, nil
	}

	secondsRaw, ok := strings.CutPrefix(param, expiremarker.TTLMarker)
	if ok {
		seconds, err := strconv.ParseUint(secondsRaw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("expires-at ttl time must be an integer: %w", err)
		}
		return &expiremarker.ExpireMarker{
			TTL: &seconds,
		}, nil
	}

	t, err := time.Parse(time.RFC3339, param)
	if err != nil {
		return nil, fmt.Errorf("expires-at time must be in format %s: %w", time.RFC3339, err)
	}
	return &expiremarker.ExpireMarker{
		Time: &t,
	}, nil
}
