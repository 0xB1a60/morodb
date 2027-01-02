package endpoints

import (
	"net/http"
	"time"

	"github.com/bytedance/sonic"
	"github.com/labstack/echo/v5"

	"github.com/0xB1a60/morodb/cmd/client/listing"
	"github.com/0xB1a60/morodb/pkg/morodb"
)

type ListedKV struct {
	Key string `json:"key" validate:"required"`

	Value sonic.NoCopyRawMessage `json:"value" swaggertype:"object" validate:"required"`

	Version uint64 `json:"version" validate:"required"`

	ExpiresAt *time.Time `json:"expires_at,omitempty" format:"date-time"`
}

type ListResponse struct {
	Values []ListedKV `json:"values" validate:"required"`

	ContinuationToken *string `json:"continuation_token,omitempty"`
}

// listKVs godoc
//
//	@Summary      List keys in a keyspace
//	@Description  Returns the keys of a keyspace with their values and versions, ordered by key, with optional filtering and pagination.
//	@Description  If the page is full, the response contains a continuation_token. Pass it back as the
//	@Description  continuation-token query parameter to fetch the next page, which is empty if the full page was the last one.
//	@Description  The listing is complete once a response has no continuation_token.
//	@Description  The snapshot parameter makes pagination consistent across pages:
//	@Description  `read` pins the listing to a snapshot version, and `freeze` additionally holds the snapshot open on the server
//	@Description  until the last page is read. When using a continuation token from a snapshot listing, a snapshot type must be passed again.
//	@Description  Passing `freeze` with a token from a `read` listing freezes the same snapshot. Passing `read` with a token from a `freeze` listing
//	@Description  keeps the snapshot frozen until it expires or is released with DELETE /snapshot/{id}.
//	@Description  A `read` snapshot becomes invalid once a compaction runs after it was taken, the listing then fails.
//	@Description  For a `freeze` snapshot, the X-SNAPSHOT-FROZEN header is true while more pages remain and false once the snapshot has been released.
//	@Description  A filter that is too long for the URL can be sent with the method QUERY instead of GET, in a JSON body: `{"filter": "..."}`.
//	@Description  The other parameters stay in the URL.
//	@Tags         kvs
//	@Produce      json
//	@Param        keyspace            path   string  true   "Keyspace to list"
//	@Param        limit               query  uint64  false  "Maximum number of keys to return per page; 0 means no limit"  default(1000)
//	@Param        snapshot            query  string  false  "Snapshot mode for consistent pagination"  Enums(read, freeze)
//	@Param        continuation-token  query  string  false  "Token from a previous response, used to fetch the next page"
//	@Param        filter              query  string  false  "jqf filter expression (URL-encoded) applied to each value"
//	@Success      200  {object}  ListResponse          "Page of keys and, if the page is full, a continuation token"
//	@Header       200  {string}  X-SNAPSHOT-FROZEN     "Only set for freeze snapshots: true if the snapshot is still held open, false if it was released"
//	@Header       200  {string}  X-SNAPSHOT-FROZEN-ID  "Only set while a freeze snapshot is held open: its ID"
//	@Failure      400  {object}  ErrorResponse         "Invalid limit, snapshot, continuation token or filter, a continuation token from a snapshot listing without a snapshot or the other way around, or user error"
//	@Failure      500  {object}  ErrorResponse         "Internal server error"
//	@Router       /kvs/list/{keyspace} [get]
func (e *Endpoints) listKVs(c *echo.Context) error {
	ctx := c.Request().Context()

	limit, err := limitFromQuery(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	const (
		snapshotQueryParam   = "snapshot"
		snapshotFrozenHeader = "X-Snapshot-Frozen"
	)
	snapshotMode, err := choiceQueryParam(c, snapshotQueryParam, listing.SnapshotModes)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	req, err := listing.Parse(snapshotMode, continuationTokenFromQuery(c))
	if err != nil {
		return respondError(c, err)
	}

	filter, ok, err := filterFromRequest(c)
	if !ok {
		return err
	}

	page, err := req.Begin(ctx, e.db)
	if err != nil {
		return respondError(c, err)
	}

	opts := page.Options()
	if filter != nil {
		opts = append(opts, morodb.WithListKVValueFilter(*filter))
	}

	kvs := make([]ListedKV, 0, min(limit, 1_000))
	full := false
	for kv, err := range e.db.ListKVs(ctx, c.Param(keyspacePathParam), opts...) {
		if err != nil {
			page.Abort(ctx)
			return respondError(c, err)
		}

		kvs = append(kvs, ListedKV{
			Key:       kv.Key,
			Value:     sonic.NoCopyRawMessage(kv.Value),
			Version:   kv.Version,
			ExpiresAt: kv.ExpiresAt,
		})

		// a limit of 0 is never reached, so it means no limit
		if uint64(len(kvs)) == limit {
			full = true
			break
		}
	}

	res := ListResponse{Values: kvs}
	if !full {
		if err = page.EndLast(ctx); err != nil {
			return respondError(c, err)
		}
		if page.Frozen() {
			c.Response().Header().Set(snapshotFrozenHeader, "false")
		}
		return c.JSON(http.StatusOK, res)
	}

	next, err := page.EndFull(kvs[len(kvs)-1].Key)
	if err != nil {
		page.Abort(ctx)
		return respondError(c, err)
	}
	res.ContinuationToken = &next.ContinuationToken

	if next.FrozenSnapshot != nil {
		c.Response().Header().Set(snapshotFrozenHeader, "true")

		const snapshotFrozenIdHeader = "X-Snapshot-Frozen-Id"
		c.Response().Header().Set(snapshotFrozenIdHeader, *next.FrozenSnapshot)
	}
	return c.JSON(http.StatusOK, res)
}

func limitFromQuery(c *echo.Context) (uint64, error) {
	const limitQueryParam = "limit"
	return uint64QueryParamWithDefault(c, limitQueryParam, 1_000)
}

func continuationTokenFromQuery(c *echo.Context) *string {
	const continuationTokenQueryParam = "continuation-token"
	raw := c.QueryParam(continuationTokenQueryParam)
	if len(raw) == 0 {
		return nil
	}
	return &raw
}
