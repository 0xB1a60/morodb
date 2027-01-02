package endpoints

import (
	"fmt"
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb"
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
	// is replaced by the time of the write, as an RFC3339 string in UTC, and {"morodb_internal": true, "type": "write_version"}
	// by the version of the write, as a number. The field names that lead to it must not be repeated in their objects.
	// {"morodb_internal": true, "type": "vector", "value": [0.12, -0.5]} is replaced by the array, which vector searches then find.
	// It must not be inside an array. A value that is read has only the array, so writing it back needs the object again.
	Value     NilNoCopyRawMessage `json:"value,omitempty" swaggertype:"object"`
	IsDeleted bool                `json:"is_deleted"`

	// Must be omitted when is_deleted is true
	ExpiresAt *ExpireMarker `json:"expires_at,omitempty"`
}

type Transaction struct {
	// Between 1 and 10240, a key may appear only once
	Checks []KVCheck `json:"checks" validate:"required"`
	// A key may appear only once. Can include keys that are also in checks. At least one write or patch is required
	Writes []KVWrite `json:"writes,omitempty"`
	// A key may appear only once, and not also in writes. Can include keys that are also in checks
	Patches []KVPatchWrite `json:"patches,omitempty"`
}

// transact godoc
//
//	@Summary      Write keys only if every check holds
//	@Description  Creates, updates, patches or deletes one or more keys across one or more keyspaces, only if every check holds.
//	@Description  A check can be about any key, also one that is not written, and has exactly one condition:
//	@Description  the version of the key (0 means that it must not exist), a jqf filter that its value must match, or that it exists.
//	@Description  The checks, the writes and the patches are atomic: nothing can be written in between, by any instance.
//	@Description  If any check does not hold, nothing is written and every check that failed is returned.
//	@Description  The patches have the same operations as those of /kvs/patch, and are applied after the checks. If one does not fit the current value, nothing is written. They cannot change the expiry: an existing key keeps the one it has, and a new key never expires.
//	@Description  At least one check, and one write or patch, are required. At most 10240 different keys can be checked or patched, and the total size of the new values must not exceed 512 MiB.
//	@Description  A key that is only checked keeps its version and expiry.
//	@Description  Returns a single version for all the writes and patches.
//	@Description  Both PUT and POST are accepted.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Param        body  body  Transaction  true  "Checks, writes and patches"
//	@Param        X-RETURN-VALUES  header  bool  false  "Also return the new documents: those of the writes that are not deletes, then those of the patches"  default(false)
//	@Success      200  {object}  VersionWithValues  "Version assigned to the writes and patches"
//	@Failure      400  {object}  ErrorResponse  "Invalid request body or header, or user error"
//	@Failure      412  {object}  PreconditionFailedResponse  "A check does not hold, or a patch does not fit, nothing was written"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Failure      503  {object}  ErrorResponse  "Retries exhausted; the request may be retried"
//	@Router       /kvs/transact [put]
//	@Router       /kvs/transact [post]
func (e *Endpoints) transact(c *echo.Context) error {
	var body Transaction
	if err := c.Bind(&body); err != nil {
		return respondBodyError(c, err)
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

	patches := lo.Map(body.Patches, func(item KVPatchWrite, _ int) types.KVPatchWrite {
		return types.KVPatchWrite{
			Keyspace: item.Keyspace,
			Key:      item.Key,
			Ops:      toPatchOps(item.Ops),
		}
	})

	returnValues, err := returnValuesHeader(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	var opts []morodb.TransactOption
	if returnValues {
		opts = append(opts, morodb.WithTransactReturnValues())
	}

	res, err := e.db.TransactKVs(c.Request().Context(), checks, writes, patches, opts...)
	if err != nil {
		return respondSetError(c, err)
	}

	return c.JSON(http.StatusOK, VersionWithValues{
		Version: res.Version,
		Values:  fromKVtoKVVersioned(res.Values),
	})
}

func returnValuesHeader(c *echo.Context) (bool, error) {
	const returnValuesHeaderName = "X-RETURN-VALUES"
	return boolHeader(c, returnValuesHeaderName)
}
