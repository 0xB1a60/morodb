package endpoints

import (
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/cespare/xxhash/v2"
	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type KVVersioned struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`

	Value sonic.NoCopyRawMessage `json:"value" swaggertype:"object" validate:"required"`

	Version uint64 `json:"version" validate:"required"`

	ExpiresAt *time.Time `json:"expires_at,omitempty" format:"date-time"`
}

// getKey godoc
//
//	@Summary      Get a single key
//	@Description  Returns the stored value for one key in one keyspace, as raw JSON.
//	@Description  The response includes an X-VERSION header and an ETag header. If the request's If-None-Match header
//	@Description  matches the current ETag, the server responds with 304 Not Modified and no body.
//	@Tags         kvs
//	@Produce      json
//	@Param        keyspace            path    string  true   "Keyspace containing the key"
//	@Param        key                 path    string  true   "Key to retrieve"
//	@Param        If-None-Match       header  string  false  "ETag from a previous response; if it matches the current ETag, a 304 is returned"
//	@Param        X-RE-VERIFY-LATEST  header  bool    false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {object}  object         "Stored value (a JSON object, returned as stored)"
//	@Header       200  {string}  X-VERSION      "Version of the returned key"
//	@Header       200  {string}  ETag           "Entity tag for the returned value, usable in If-None-Match"
//	@Success      304                           "Not modified; the If-None-Match ETag matches the current value"
//	@Failure      400  {object}  ErrorResponse  "Invalid options or user error"
//	@Failure      404  {object}  ErrorResponse  "Key not found"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/get/{keyspace}/{key} [get]
func (e *Endpoints) getKey(c *echo.Context) error {
	opts, err := reVerifyLatestOption(c, morodb.WithGetReVerifyLatest())
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	kvs, err := e.db.GetKVs(c.Request().Context(), []types.KVGet{
		{
			Key:      c.Param(keyPathParam),
			Keyspace: c.Param(keyspacePathParam),
		},
	}, opts...)
	if err != nil {
		return respondError(c, err)
	}

	if len(kvs) == 0 {
		return c.JSON(http.StatusNotFound, keyNotFoundBody)
	}

	c.Response().Header().Set(VersionHeader, strconv.FormatUint(kvs[0].Version, 10))

	if writeETag(c, kvs) {
		return c.NoContent(http.StatusNotModified)
	}

	return c.Blob(http.StatusOK, echo.MIMEApplicationJSON, kvs[0].Value)
}

// getFromQueryParams godoc
//
//	@Summary      Get multiple keys
//	@Description  Returns the stored values for one or more keys across one or more keyspaces.
//	@Description  Each query parameter name is treated as a keyspace, and each value as a key in that keyspace.
//	@Description  A parameter can be repeated to select several keys in the same keyspace,
//	@Description  e.g. `?users=alice&users=bob&sessions=abc123`.
//	@Description  At least 1 and at most 10240 distinct keys can be requested.
//	@Description  The response includes an ETag header. If the request's If-None-Match header
//	@Description  matches the current ETag, the server responds with 304 Not Modified and no body.
//	@Tags         kvs
//	@Produce      json
//	@Param        keyspace            query   []string  false  "Dynamic: the parameter NAME is the keyspace and each VALUE is a key (repeatable). Swagger UI cannot render arbitrary parameter names; use the Try it out URL directly."  collectionFormat(multi)
//	@Param        If-None-Match       header  string    false  "ETag from a previous response; if it matches the current ETag, a 304 is returned"
//	@Param        X-RE-VERIFY-LATEST  header  bool      false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {array}   KVVersioned    "Stored value and version for each key found"
//	@Header       200  {string}  ETag           "Entity tag for the returned values, usable in If-None-Match"
//	@Success      304                           "Not modified; the If-None-Match ETag matches the current values"
//	@Failure      400  {object}  ErrorResponse  "Invalid options or user error"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/get [get]
func (e *Endpoints) getFromQueryParams(c *echo.Context) error {
	opts, err := reVerifyLatestOption(c, morodb.WithGetReVerifyLatest())
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	kvs, err := e.db.GetKVs(c.Request().Context(), kvsFromQuery(c), opts...)
	if err != nil {
		return respondError(c, err)
	}

	if writeETag(c, kvs) {
		return c.NoContent(http.StatusNotModified)
	}

	return c.JSON(http.StatusOK, fromKVtoKVVersioned(kvs))
}

// getMultiKeyspace godoc
//
//	@Summary      Get multiple keys (request body)
//	@Description  Returns the stored values for one or more keys across one or more keyspaces.
//	@Description  The keys to fetch are provided as a JSON array in the request body, each item naming a keyspace and a key.
//	@Description  At least 1 and at most 10240 distinct keys can be requested.
//	@Description  The response includes an ETag header. If the request's If-None-Match header
//	@Description  matches the current ETag, the server responds with 304 Not Modified and no body.
//	@Tags         kvs
//	@Accept       json
//	@Produce      json
//	@Param        body                body    []KVGet  true   "Keys to retrieve"
//	@Param        If-None-Match       header  string   false  "ETag from a previous response; if it matches the current ETag, a 304 is returned"
//	@Param        X-RE-VERIFY-LATEST  header  bool     false  "Re-check after reading that the result is the latest state, can be slow while there are many writes"  default(false)
//	@Success      200  {array}   KVVersioned    "Stored value and version for each key found"
//	@Header       200  {string}  ETag           "Entity tag for the returned values, usable in If-None-Match"
//	@Success      304                           "Not modified; the If-None-Match ETag matches the current values"
//	@Failure      400  {object}  ErrorResponse  "Invalid request body, invalid options, or user error"
//	@Failure      413  {object}  map[string]string  "Request body over 1GB; the body is an object with a message field"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/get [post]
func (e *Endpoints) getMultiKeyspace(c *echo.Context) error {
	var body []KVGet
	if err := c.Bind(&body); err != nil {
		return respondBodyError(c, err)
	}

	kvGets := toKVGets(body)

	opts, err := reVerifyLatestOption(c, morodb.WithGetReVerifyLatest())
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	kvs, err := e.db.GetKVs(c.Request().Context(), kvGets, opts...)
	if err != nil {
		return respondError(c, err)
	}

	if writeETag(c, kvs) {
		return c.NoContent(http.StatusNotModified)
	}

	return c.JSON(http.StatusOK, fromKVtoKVVersioned(kvs))
}

func fromKVtoKVVersioned(values []types.KV) []KVVersioned {
	return lo.Map(values, func(item types.KV, index int) KVVersioned {
		return KVVersioned{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Value:     sonic.NoCopyRawMessage(item.Value),
			Version:   item.Version,
			ExpiresAt: item.ExpiresAt,
		}
	})
}

func writeETag(c *echo.Context, kvs []types.KV) bool {
	etag := encodeEtag(kvs)

	const eTagHeader = "ETag"
	c.Response().Header().Set(eTagHeader, etag)

	const ifNoneMatchHeader = "If-None-Match"
	return matchesETag(c.Request().Header.Values(ifNoneMatchHeader), etag)
}

// matchesETag reports whether If-None-Match has the ETag. It can be a list, * matches everything, and a proxy that
// compresses the response makes the ETag a weak one, which still matches
func matchesETag(ifNoneMatch []string, etag string) bool {
	for _, header := range ifNoneMatch {
		for item := range strings.SplitSeq(header, ",") {
			item = strings.TrimSpace(item)
			if item == "*" || strings.TrimPrefix(item, "W/") == etag {
				return true
			}
		}
	}
	return false
}

// encodeEtag returns a strong ETag of the keys and versions of kvs: 16 hex chars, quoted as RFC 9110 requires.
// Values are not hashed, as every write gets a new version. The result depends on the order of kvs.
func encodeEtag(kvs []types.KV) string {
	d := xxhash.New()

	var buf [binary.MaxVarintLen64]byte
	writeUvarint := func(v uint64) {
		n := binary.PutUvarint(buf[:], v)
		_, _ = d.Write(buf[:n])
	}

	// Count prefix, so ETags for different-length slices can't run together.
	writeUvarint(uint64(len(kvs)))

	var vBuf [8]byte
	for _, r := range kvs {
		// Length-prefix each string so ("ab","c") != ("a","bc").
		writeUvarint(uint64(len(r.Keyspace)))
		_, _ = d.WriteString(r.Keyspace)

		writeUvarint(uint64(len(r.Key)))
		_, _ = d.WriteString(r.Key)

		binary.BigEndian.PutUint64(vBuf[:], r.Version)
		_, _ = d.Write(vBuf[:])
	}

	var sum [8]byte
	binary.BigEndian.PutUint64(sum[:], d.Sum64())

	var out [18]byte
	out[0] = '"'
	hex.Encode(out[1:17], sum[:])
	out[17] = '"'
	return string(out[:])
}
