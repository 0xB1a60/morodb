package endpoints

import (
	"fmt"
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// KVCheck must have exactly one of expected_version, expected_precondition and must_exist.
type KVCheck struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`

	// The key must currently have this version. 0 means that the key must not exist.
	// Cannot be 0 when the same transaction deletes the key.
	ExpectedVersion *uint64 `json:"expected_version,omitempty"`

	// jqf filter expression that the current value of the key must match.
	// A key that does not exist never matches.
	ExpectedPrecondition *string `json:"expected_precondition,omitempty"`

	// The key must exist, with any version and value
	MustExist bool `json:"must_exist,omitempty"`
}

type KVWrite struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`

	// JSON object of at most 16 MiB. Required unless is_deleted is true, in which case it must be omitted.
	// An object {"morodb_internal": true, "type": "write_timestamp"} inside it (not the whole value)
	// is replaced by the time of the write, as an RFC3339 string in UTC.
	Value     NilNoCopyRawMessage `json:"value,omitempty" swaggertype:"object"`
	IsDeleted bool                `json:"is_deleted"`

	// Must be omitted when is_deleted is true
	ExpiresAt *ExpireMarker `json:"expires_at,omitempty"`
}

type Transaction struct {
	// Between 1 and 10240, a key may appear only once
	Checks []KVCheck `json:"checks" validate:"required"`
	// At least one, a key may appear only once. Can include keys that are also in checks
	Writes []KVWrite `json:"writes" validate:"required"`
}

// transact godoc
//
//	@Summary      Write keys only if every check holds
//	@Description  Creates, updates or deletes one or more keys across one or more keyspaces, only if every check holds.
//	@Description  A check can be about any key, also one that is not written, and has exactly one condition:
//	@Description  the version of the key (0 means that it must not exist), a jqf filter that its value must match, or that it exists.
//	@Description  The checks and the writes are atomic: nothing can be written in between, by any instance.
//	@Description  If any check does not hold, nothing is written and every check that failed is returned.
//	@Description  At least one check and one write are required. There can be at most 10240 checks, and the total size of the writes must not exceed 512 MiB.
//	@Description  A key that is only checked keeps its version and expiry.
//	@Description  Returns a single version for all the writes.
//	@Description  Both PUT and POST are accepted.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Param        body  body  Transaction  true  "Checks and writes"
//	@Success      200  {object}  SetVersion     "Version assigned to the writes"
//	@Failure      400  {object}  ErrorResponse  "Invalid request body, or user error"
//	@Failure      412  {object}  PreconditionFailedResponse  "A check does not hold, nothing was written"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Failure      503  {object}  ErrorResponse  "Retries exhausted; the request may be retried"
//	@Router       /kvs/transact [put]
//	@Router       /kvs/transact [post]
func (e *Endpoints) transact(c *echo.Context) error {
	var body Transaction
	if err := c.Bind(&body); err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	checks := make([]types.KVCheck, 0, len(body.Checks))
	for _, item := range body.Checks {
		var expectedPrecondition *jqf.Filter
		if item.ExpectedPrecondition != nil {
			filter, err := jqf.Parse(*item.ExpectedPrecondition)
			if err != nil {
				return c.JSON(http.StatusBadRequest,
					errorBody(fmt.Errorf("parsing expected precondition of key %s: %w", item.Key, err)))
			}
			expectedPrecondition = filter
		}

		checks = append(checks, types.KVCheck{
			Keyspace:             item.Keyspace,
			Key:                  item.Key,
			ExpectedVersion:      item.ExpectedVersion,
			ExpectedPrecondition: expectedPrecondition,
			MustExist:            item.MustExist,
		})
	}

	writes := lo.Map(body.Writes, func(item KVWrite, _ int) types.KVWrite {
		return types.KVWrite{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Value:     types.JSON(item.Value),
			IsDeleted: item.IsDeleted,
			ExpiresAt: toExpireMarker(item.ExpiresAt),
		}
	})

	res, err := e.db.TransactKVs(c.Request().Context(), checks, writes)
	if err != nil {
		return respondSetError(c, err)
	}

	return c.JSON(http.StatusOK, SetVersion{
		Version: res.Version,
	})
}
