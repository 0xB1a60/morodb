package listing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/snapshotfreezer"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// snapshotDb only has the snapshot methods, the others panic
type snapshotDb struct {
	morodb.Database

	created   int
	freezes   []types.SnapshotRead
	removed   []types.SnapshotRead
	removeErr error
}

func (d *snapshotDb) NewSnapshot(context.Context) (*types.SnapshotRead, error) {
	d.created++
	return new(types.NewSnapshotRead(1, time.Date(2026, 12, 17, 10, 30, 15, 0, time.UTC))), nil
}

func (d *snapshotDb) FreezeSnapshot(_ context.Context, s types.SnapshotRead) error {
	d.freezes = append(d.freezes, s)
	return nil
}

func (d *snapshotDb) RemoveSnapshotFreeze(_ context.Context, s types.SnapshotRead) error {
	d.removed = append(d.removed, s)
	return d.removeErr
}

func begin(t *testing.T, db morodb.Database, mode *string, token *string) *Page {
	t.Helper()

	req, err := Parse(mode, token)
	require.NoError(t, err)
	page, err := req.Begin(t.Context(), db)
	require.NoError(t, err)
	return page
}

func TestPage_NoSnapshot(t *testing.T) {
	t.Parallel()

	db := &snapshotDb{}
	next, err := begin(t, db, nil, nil).EndFull("a")
	require.NoError(t, err)
	require.Nil(t, next.FrozenSnapshot)

	page := begin(t, db, nil, &next.ContinuationToken)
	require.Len(t, page.Options(), 1)
	page.Abort(t.Context())
	require.NoError(t, page.EndLast(t.Context()))
	require.Zero(t, *db)
}

func TestPage_Read(t *testing.T) {
	t.Parallel()

	db := &snapshotDb{}
	next, err := begin(t, db, new(SnapshotRead), nil).EndFull("a")
	require.NoError(t, err)
	require.Nil(t, next.FrozenSnapshot)

	page := begin(t, db, new(SnapshotRead), &next.ContinuationToken)
	require.Len(t, page.Options(), 2)
	require.NoError(t, page.EndLast(t.Context()))
	require.Equal(t, 1, db.created)
	require.Empty(t, db.freezes)
	require.Empty(t, db.removed)
}

func TestPage_Freeze(t *testing.T) {
	t.Parallel()

	db := &snapshotDb{}
	next, err := begin(t, db, new(SnapshotFreeze), nil).EndFull("a")
	require.NoError(t, err)
	require.NotNil(t, next.FrozenSnapshot)

	page := begin(t, db, new(SnapshotFreeze), &next.ContinuationToken)
	require.Equal(t, 1, db.created)
	require.Len(t, db.freezes, 2, "the second page did not extend the freeze")
	require.Equal(t, db.freezes[0], db.freezes[1])
	require.Empty(t, db.removed)

	frozen, err := ParseSnapshot(*next.FrozenSnapshot)
	require.NoError(t, err)
	require.Equal(t, db.freezes[0], *frozen)

	require.NoError(t, page.EndLast(t.Context()))
	require.Equal(t, db.freezes[:1], db.removed)
}

func TestPage_AbortReleasesOnlyTheFirstPage(t *testing.T) {
	t.Parallel()

	db := &snapshotDb{}
	begin(t, db, new(SnapshotFreeze), nil).Abort(t.Context())
	require.Len(t, db.removed, 1, "nobody knows the frozen snapshot, so it has to be released")

	next, err := begin(t, db, new(SnapshotFreeze), nil).EndFull("a")
	require.NoError(t, err)
	begin(t, db, new(SnapshotFreeze), &next.ContinuationToken).Abort(t.Context())
	require.Len(t, db.removed, 1, "the client can try the page again, so the snapshot has to stay frozen")
}

func TestPage_EndLastReleaseError(t *testing.T) {
	t.Parallel()

	// expired while the page was read
	db := &snapshotDb{removeErr: snapshotfreezer.ErrNotFound}
	require.NoError(t, begin(t, db, new(SnapshotFreeze), nil).EndLast(t.Context()))

	db = &snapshotDb{removeErr: morodb.ErrClosed}
	require.ErrorIs(t, begin(t, db, new(SnapshotFreeze), nil).EndLast(t.Context()), morodb.ErrClosed)
}

func TestParse_Invalid(t *testing.T) {
	t.Parallel()

	db := &snapshotDb{}
	latest, err := begin(t, db, nil, nil).EndFull("a")
	require.NoError(t, err)
	snapshot, err := begin(t, db, new(SnapshotRead), nil).EndFull("a")
	require.NoError(t, err)

	for _, tc := range []struct {
		name     string
		mode     *string
		token    *string
		expected string
	}{
		{"mode", new("abc"), nil, "snapshot must be one of read, freeze"},
		{"token", nil, new("abc"), "parsing continuation token"},
		{"empty token", nil, new(""), "parsing continuation token"},
		{"token without snapshot", new(SnapshotFreeze), &latest.ContinuationToken, "is not for a snapshot listing"},
		{"token with snapshot", nil, &snapshot.ContinuationToken, "is for a snapshot listing"},
	} {
		_, err := Parse(tc.mode, tc.token)
		require.ErrorContains(t, err, tc.expected, tc.name)

		dbErr, ok := errors.AsType[*morodb.Error](err)
		require.True(t, ok, tc.name)
		require.True(t, dbErr.IsUser(), tc.name)
	}
}
