package endpoints

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/bytedance/sonic"
	"github.com/labstack/echo/v5"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

const (
	snapshotTypeRead   = "read"
	snapshotTypeFreeze = "freeze"
)

var snapshotTypes = []string{
	snapshotTypeRead,
	snapshotTypeFreeze,
}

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

	const snapshotQueryParam = "snapshot"
	snapshotType, err := choiceQueryParam(c, snapshotQueryParam, snapshotTypes)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	ct, err := continuationTokenFromQuery(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	filter, err := filterFromQuery(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	if ct != nil {
		if err = validateContinuationToken(*ct, snapshotType); err != nil {
			return c.JSON(http.StatusBadRequest, errorBody(err))
		}
	}

	snapshot, err := e.resolveListSnapshot(ctx, snapshotType, ct)
	if err != nil {
		return respondError(c, err)
	}

	opts := make([]morodb.ListKVOption, 0, 3)
	if ct != nil {
		opts = append(opts, morodb.WithListKVStartKey(ct.StartKey))
	}
	if filter != nil {
		opts = append(opts, morodb.WithListKVValueFilter(*filter))
	}
	if snapshot != nil {
		opts = append(opts, morodb.WithListKVSnapshot(snapshot.read))
	}

	kvs := make([]ListedKV, 0, min(limit, 1_000))
	full := false
	for kv, err := range e.db.ListKVs(ctx, c.Param(keyspacePathParam), opts...) {
		if err != nil {
			return respondError(c, err)
		}

		value, err := kv.ValueFunc(ctx)
		if err != nil {
			return c.JSON(http.StatusInternalServerError, errorBody(err))
		}

		kvs = append(kvs, ListedKV{
			Key:       kv.Key,
			Value:     sonic.NoCopyRawMessage(value),
			Version:   kv.Version,
			ExpiresAt: kv.ExpiresAt,
		})

		// a limit of 0 is never reached, so it means no limit
		if uint64(len(kvs)) == limit {
			full = true
			break
		}
	}

	var continuationToken *string
	if full {
		next := ContinuationToken{
			StartKey: kvs[len(kvs)-1].Key,
		}
		if snapshot != nil {
			next.SnapshotId = &snapshot.id
		}

		continuationToken, err = serializeCT(next)
		if err != nil {
			return c.JSON(http.StatusInternalServerError, errorBody(err))
		}
	}

	if snapshot != nil && snapshot.frozen {
		if err = e.keepOrReleaseFreeze(c, snapshot.id, full); err != nil {
			return c.JSON(http.StatusInternalServerError, errorBody(err))
		}
	}

	return c.JSON(http.StatusOK, ListResponse{
		Values:            kvs,
		ContinuationToken: continuationToken,
	})
}

type listSnapshot struct {
	read   morodb.SnapshotRead
	id     string
	frozen bool
}

// resolveListSnapshot returns nil when the listing is not from a snapshot.
// A continuation token keeps the snapshot of the first page, without one a new snapshot is taken.
// The token must have been validated against snapshotType.
func (e *Endpoints) resolveListSnapshot(ctx context.Context, snapshotType *string, ct *ContinuationToken) (*listSnapshot, error) {
	if snapshotType == nil {
		return nil, nil
	}
	frozen := *snapshotType == snapshotTypeFreeze

	if ct != nil {
		getSnapshot := e.db.GetSnapshotRead
		if frozen {
			getSnapshot = e.db.GetSnapshotFreeze
		}

		sr, err := getSnapshot(ctx, *ct.SnapshotId)
		if err != nil {
			return nil, err
		}
		return &listSnapshot{read: *sr, id: *ct.SnapshotId, frozen: frozen}, nil
	}

	newSnapshot := e.db.NewSnapshotRead
	if frozen {
		newSnapshot = e.db.NewSnapshotFreeze
	}

	sr, id, err := newSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return &listSnapshot{read: *sr, id: *id, frozen: frozen}, nil
}

// keepOrReleaseFreeze holds a frozen snapshot while more pages remain, and releases it with the last page
func (e *Endpoints) keepOrReleaseFreeze(c *echo.Context, id string, morePages bool) error {
	const snapshotFrozenHeader = "X-Snapshot-Frozen"
	if morePages {
		c.Response().Header().Set(snapshotFrozenHeader, "true")

		const snapshotFrozenIdHeader = "X-Snapshot-Frozen-Id"
		c.Response().Header().Set(snapshotFrozenIdHeader, id)
		return nil
	}

	if err := e.db.RemoveSnapshotFreeze(c.Request().Context(), id); err != nil {
		return err
	}
	c.Response().Header().Set(snapshotFrozenHeader, "false")
	return nil
}

func limitFromQuery(c *echo.Context) (uint64, error) {
	const limitQueryParam = "limit"
	return uint64QueryParamWithDefault(c, limitQueryParam, 1_000)
}

func continuationTokenFromQuery(c *echo.Context) (*ContinuationToken, error) {
	const continuationTokenQueryParam = "continuation-token"
	raw := c.QueryParam(continuationTokenQueryParam)
	if len(raw) == 0 {
		return nil, nil
	}

	ct, err := parseCT(raw)
	if err != nil {
		return nil, fmt.Errorf("parsing continuation token: %w", err)
	}
	return ct, nil
}

func validateContinuationToken(token ContinuationToken, snapshotType *string) error {
	if token.SnapshotId != nil && snapshotType == nil {
		return fmt.Errorf("continuation token is for a snapshot listing, but your request is not")
	}

	if token.SnapshotId == nil && snapshotType != nil {
		return fmt.Errorf("continuation token is not for a snapshot listing, but your request is")
	}
	return nil
}
