package endpoints

import (
	"fmt"
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type PatchOp struct {
	// set: sets a field or an array element, with any missing parents. A parent of another type is replaced.
	// remove: removes a field or an array element, and does nothing when it is missing.
	// increment: adds to a number. A missing one is created with the amount, any other type fails.
	Op string `json:"op" validate:"required" enums:"set,remove,increment"`

	// jqf path without fan-out, such as orders[0].price. A name with special characters must be quoted.
	Path string `json:"path" validate:"required"`

	// Any JSON value, a number for increment. Required, except for remove, which ignores it.
	// An object {"morodb_internal": true, "type": "write_timestamp"} is replaced by the time of the write,
	// and {"morodb_internal": true, "type": "write_version"} by its version.
	// {"morodb_internal": true, "type": "vector", "value": [0.12, -0.5]} is replaced by the array, which vector
	// searches then find. It can only be set as a whole, a path to a part of it fails.
	Value NilNoCopyRawMessage `json:"value,omitempty" swaggertype:"object"`
}

type KVPatch struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`

	// Between 1 and 1024, applied in order. They start from {} when the key does not exist
	Ops []PatchOp `json:"ops" validate:"required"`

	// Only patch if the current version equals this value. 0 means that the key must not exist.
	ExpectedVersion *uint64 `json:"expected_version,omitempty"`

	// jqf filter expression, only patch if the value before the patch matches it.
	// A key that does not exist never matches. Cannot be combined with expected_version.
	ExpectedPrecondition *string `json:"expected_precondition,omitempty"`
}

// KVPatchWrite is a KVPatch without conditions, those are given as checks
type KVPatchWrite struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`

	// Between 1 and 1024, applied in order. They start from {} when the key does not exist
	Ops []PatchOp `json:"ops" validate:"required"`
}

type VersionWithValues struct {
	Version uint64 `json:"version" validate:"required"`
	// The new documents as they were stored, for a transaction only with X-RETURN-VALUES. Missing when the time of the
	// write is needed for them and could not be read. The write is stored in that case as well
	Values []KVVersioned `json:"values,omitempty"`
}

// patchKey godoc
//
//	@Summary      Patch a single key
//	@Description  Changes parts of the current value of one key, without sending it as a whole. The request body is a JSON array of
//	@Description  between 1 and 1024 operations, which are applied in order: `set`, `remove` and `increment`.
//	@Description  It is not JSON Patch (RFC 6902): the operations are different, and the paths are those of jqf filters, e.g. `orders[0].price`.
//	@Description  A key that does not exist starts from `{}`.
//	@Description  An operation that does not fit the current value, such as an increment of a string, fails with 412 and nothing is written.
//	@Description  The expiry cannot be changed: an existing key keeps the one it has, and a new key never expires.
//	@Description  Sending the request again after an internal error can apply the patch twice.
//	@Description  Returns the new version and the new document of the key.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Param        keyspace        path    string  true   "Keyspace containing the key"
//	@Param        key             path    string  true   "Key to patch"
//	@Param        expect-version  query   uint64  false  "Only patch if the key's current version equals this value; 0 means the key must not exist"
//	@Param        expect-precondition  query   string  false  "jqf filter expression (URL-encoded), only patch if the key's current value matches it. Cannot be combined with expect-version"
//	@Param        body            body    []PatchOp  true  "Operations to apply"
//	@Success      200  {object}  VersionWithValues  "Version assigned to the key, and its new document"
//	@Failure      400  {object}  ErrorResponse  "Invalid query parameter or body, or user error"
//	@Failure      412  {object}  PreconditionFailedResponse  "The key does not match expect-version or expect-precondition, or an operation does not fit, nothing was written"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Failure      503  {object}  ErrorResponse  "Retries exhausted; the request may be retried"
//	@Router       /kvs/patch/{keyspace}/{key} [patch]
func (e *Endpoints) patchKey(c *echo.Context) error {
	expectVersion, err := expectVersionFromQuery(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	expectPrecondition, err := expectPreconditionFromQuery(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	// only the body: Bind would also look at the path and query parameters
	var ops []PatchOp
	if err = echo.BindBody(c, &ops); err != nil {
		return respondBodyError(c, err)
	}

	return e.patch(c, []types.KVPatch{
		{
			Keyspace:             c.Param(keyspacePathParam),
			Key:                  c.Param(keyPathParam),
			Ops:                  toPatchOps(ops),
			ExpectedVersion:      expectVersion,
			ExpectedPrecondition: expectPrecondition,
		},
	})
}

// patchFromBody godoc
//
//	@Summary      Patch multiple keys
//	@Description  Changes parts of the current values of one or more keys across one or more keyspaces, without sending them as a whole.
//	@Description  The operations of a key are applied in order: `set`, `remove` and `increment`.
//	@Description  It is not JSON Patch (RFC 6902): the operations are different, and the paths are those of jqf filters, e.g. `orders[0].price`.
//	@Description  A key that does not exist starts from `{}`.
//	@Description  All the patches are atomic. When a key does not match its expected version or precondition, or an operation does not fit
//	@Description  the current value, such as an increment of a string, nothing is written.
//	@Description  The expiry cannot be changed: an existing key keeps the one it has, and a new key never expires.
//	@Description  Between 1 and 10240 items are required, a key may appear only once, and the total size of the new values must not exceed 512 MiB.
//	@Description  Sending the request again after an internal error can apply the patches twice.
//	@Description  Returns a single version for all the patches, and the new documents in the order of the request.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Param        body  body  []KVPatch  true  "Keys to patch"
//	@Success      200  {object}  VersionWithValues  "Version assigned to the patches, and the new documents"
//	@Failure      400  {object}  ErrorResponse  "Invalid request body, or user error"
//	@Failure      412  {object}  PreconditionFailedResponse  "A key does not match its expected version or precondition, or an operation does not fit, nothing was written"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Failure      503  {object}  ErrorResponse  "Retries exhausted; the request may be retried"
//	@Router       /kvs/patch [patch]
func (e *Endpoints) patchFromBody(c *echo.Context) error {
	var body []KVPatch
	if err := c.Bind(&body); err != nil {
		return respondBodyError(c, err)
	}

	patches := make([]types.KVPatch, 0, len(body))
	for _, item := range body {
		var expectedPrecondition *jqf.Filter
		if item.ExpectedPrecondition != nil {
			filter, err := jqf.Parse(*item.ExpectedPrecondition)
			if err != nil {
				return c.JSON(http.StatusBadRequest,
					errorBody(fmt.Errorf("parsing expected precondition of key %s: %w", item.Key, err)))
			}
			expectedPrecondition = filter
		}

		patches = append(patches, types.KVPatch{
			Keyspace:             item.Keyspace,
			Key:                  item.Key,
			Ops:                  toPatchOps(item.Ops),
			ExpectedVersion:      item.ExpectedVersion,
			ExpectedPrecondition: expectedPrecondition,
		})
	}
	return e.patch(c, patches)
}

func (e *Endpoints) patch(c *echo.Context, patches []types.KVPatch) error {
	res, err := e.db.PatchKVs(c.Request().Context(), patches)
	if err != nil {
		return respondSetError(c, err)
	}

	return c.JSON(http.StatusOK, VersionWithValues{
		Version: res.Version,
		Values:  fromKVtoKVVersioned(res.Values),
	})
}

func toPatchOps(ops []PatchOp) []types.PatchOp {
	return lo.Map(ops, func(item PatchOp, _ int) types.PatchOp {
		return types.PatchOp{
			Op:    types.PatchOpType(item.Op),
			Path:  item.Path,
			Value: types.JSON(item.Value),
		}
	})
}
