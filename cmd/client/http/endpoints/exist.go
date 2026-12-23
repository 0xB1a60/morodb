package endpoints

import (
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type KeyWithVersion struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`
	Version  uint64 `json:"version" validate:"required"`

	ExpiresAt *time.Time `json:"expires_at,omitempty" format:"date-time"`
}

type KVGet struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`
}

func toKVGets(keys []KVGet) []types.KVGet {
	return lo.Map(keys, func(item KVGet, _ int) types.KVGet {
		return types.KVGet{
			Keyspace: item.Keyspace,
			Key:      item.Key,
		}
	})
}

// existKey godoc
//
//	@Summary      Check if a key exists
//	@Description  Checks whether a key exists in the given keyspace without returning its value.
//	@Description  On success, the current version of the key is returned in the X-VERSION response header.
//	@Description  Errors are reported via the X-ERROR response header; the body is always empty.
//	@Tags         kvs
//	@Param        keyspace            path    string  true   "Keyspace containing the key"
//	@Param        key                 path    string  true   "Key to check"
//	@Param        X-RE-VERIFY-LATEST  header  bool    false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200                       "Key exists"
//	@Header       200  {string}  X-VERSION  "Version of the key"
//	@Failure      400                       "Invalid options or user error"
//	@Header       400  {string}  X-ERROR    "Error message"
//	@Failure      404                       "Key does not exist"
//	@Failure      500                       "Internal server error"
//	@Header       500  {string}  X-ERROR    "Error message"
//	@Router       /kvs/exist/{keyspace}/{key} [head]
func (e *Endpoints) existKey(c *echo.Context) error {
	opts, err := reVerifyLatestOption(c, morodb.WithExistReVerifyLatest())
	if err != nil {
		c.Response().Header().Set(ErrorHeader, err.Error())
		return c.NoContent(http.StatusBadRequest)
	}

	existing, err := e.db.ExistKVs(c.Request().Context(), []types.KVGet{
		{
			Key:      c.Param(keyPathParam),
			Keyspace: c.Param(keyspacePathParam),
		},
	}, opts...)
	if err != nil {
		c.Response().Header().Set(ErrorHeader, err.Error())
		return c.NoContent(statusCode(err))
	}

	if len(existing) == 0 {
		return c.NoContent(http.StatusNotFound)
	}

	c.Response().Header().Set(VersionHeader, strconv.FormatUint(existing[0].Version, 10))
	return c.NoContent(http.StatusOK)
}

// existFromQueryParams godoc
//
//	@Summary      Check whether keys exist
//	@Description  Checks the existence of one or more keys across one or more keyspaces, without returning values.
//	@Description  Each query parameter name is treated as a keyspace, and each value as a key in that keyspace.
//	@Description  A parameter can be repeated to select several keys in the same keyspace,
//	@Description  e.g. `?users=alice&users=bob&sessions=abc123`.
//	@Description  At least 1 and at most 10240 distinct keys can be requested.
//	@Description  Keys that do not exist are omitted from the response, so an empty array means none of the keys exist.
//	@Tags         kvs
//	@Produce      json
//	@Param        keyspace            query   []string  false  "Dynamic: the parameter NAME is the keyspace and each VALUE is a key (repeatable). Swagger UI cannot render arbitrary parameter names; use the Try it out URL directly."  collectionFormat(multi)
//	@Param        X-RE-VERIFY-LATEST  header  bool      false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {array}   KeyWithVersion  "Existing keys with their current versions"
//	@Failure      400  {object}  ErrorResponse   "Invalid options or user error"
//	@Failure      500  {object}  ErrorResponse   "Internal server error"
//	@Router       /kvs/exist [get]
func (e *Endpoints) existFromQueryParams(c *echo.Context) error {
	opts, err := reVerifyLatestOption(c, morodb.WithExistReVerifyLatest())
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	kvGets := kvsFromQuery(c)

	existing, err := e.db.ExistKVs(c.Request().Context(), kvGets, opts...)
	if err != nil {
		return respondError(c, err)
	}
	return c.JSON(http.StatusOK, convertToKeyWithVersion(existing))
}

// existMultiKeyspace godoc
//
//	@Summary      Check whether keys exist (request body)
//	@Description  Checks whether each of the given keys exists in its respective keyspace, without returning values.
//	@Description  The keys to check are provided as a JSON array in the request body, each item naming a keyspace and a key.
//	@Description  At least 1 and at most 10240 distinct keys can be requested.
//	@Description  Keys that do not exist are omitted from the response, so an empty array means none of the keys exist.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Param        body                body    []KVGet  true   "Keys to check"
//	@Param        X-RE-VERIFY-LATEST  header  bool     false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {array}   KeyWithVersion  "Existing keys with their current versions"
//	@Failure      400  {object}  ErrorResponse   "Invalid request body, invalid options, or user error"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse   "Internal server error"
//	@Router       /kvs/exist [post]
func (e *Endpoints) existMultiKeyspace(c *echo.Context) error {
	var body []KVGet
	if err := c.Bind(&body); err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	opts, err := reVerifyLatestOption(c, morodb.WithExistReVerifyLatest())
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	kvGets := toKVGets(body)

	existing, err := e.db.ExistKVs(c.Request().Context(), kvGets, opts...)
	if err != nil {
		return respondError(c, err)
	}
	return c.JSON(http.StatusOK, convertToKeyWithVersion(existing))
}

func convertToKeyWithVersion(values []types.KeyVersioned) []KeyWithVersion {
	return lo.Map(values, func(item types.KeyVersioned, index int) KeyWithVersion {
		return KeyWithVersion{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Version:   item.Version,
			ExpiresAt: item.ExpiresAt,
		}
	})
}
