// Package listing pages through a listing the same way over HTTP, gRPC and MCP: the server takes the snapshot,
// passes it on in the continuation token, and freezes and releases it.
package listing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/0xB1a60/morodb/internal/snapshotfreezer"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const (
	// SnapshotRead reads all pages from one snapshot
	SnapshotRead = "read"

	// SnapshotFreeze also holds compaction back until the last page is read
	SnapshotFreeze = "freeze"
)

var SnapshotModes = []string{
	SnapshotRead,
	SnapshotFreeze,
}

// Request is a validated request for one page
type Request struct {
	snapshotMode *string
	token        *continuationToken
}

// Parse validates the parameters of a page, nil means not given. All its errors are user errors.
func Parse(snapshotMode *string, token *string) (*Request, error) {
	if snapshotMode != nil && !slices.Contains(SnapshotModes, *snapshotMode) {
		return nil, userErr(fmt.Errorf("snapshot must be one of %s", strings.Join(SnapshotModes, ", ")))
	}
	if token == nil {
		return &Request{snapshotMode: snapshotMode}, nil
	}

	parsed, err := parseToken(*token)
	if err != nil {
		return nil, userErr(fmt.Errorf("parsing continuation token: %w", err))
	}
	if parsed.Snapshot != nil && snapshotMode == nil {
		return nil, userErr(fmt.Errorf("continuation token is for a snapshot listing, but your request is not"))
	}
	if parsed.Snapshot == nil && snapshotMode != nil {
		return nil, userErr(fmt.Errorf("continuation token is not for a snapshot listing, but your request is"))
	}
	return &Request{snapshotMode: snapshotMode, token: parsed}, nil
}

// Page is a page being read. It ends with either End or Abort.
type Page struct {
	db    morodb.Database
	token *continuationToken

	// nil when the listing is not from a snapshot
	snapshot *types.SnapshotRead
	frozen   bool
}

// Begin takes a snapshot for the first page, the others use the one of the token.
// A frozen snapshot is frozen with every page, which extends its freeze.
func (r *Request) Begin(ctx context.Context, db morodb.Database) (*Page, error) {
	page := &Page{db: db, token: r.token}
	if r.snapshotMode == nil {
		return page, nil
	}

	if r.token != nil {
		snapshot, err := ParseSnapshot(*r.token.Snapshot)
		if err != nil {
			return nil, err
		}
		page.snapshot = snapshot
	} else {
		snapshot, err := db.NewSnapshot(ctx)
		if err != nil {
			return nil, err
		}
		page.snapshot = snapshot
	}

	page.frozen = *r.snapshotMode == SnapshotFreeze
	if page.frozen {
		if err := db.FreezeSnapshot(ctx, *page.snapshot); err != nil {
			return nil, err
		}
	}
	return page, nil
}

// Options are the ones to list the page with
func (p *Page) Options() []morodb.ListKVOption {
	var opts []morodb.ListKVOption
	if p.token != nil {
		opts = append(opts, morodb.WithListKVStartKey(p.token.StartKey))
	}
	if p.snapshot != nil {
		opts = append(opts, morodb.WithListKVSnapshot(*p.snapshot))
	}
	return opts
}

func (p *Page) Frozen() bool {
	return p.frozen
}

// Next is what a client needs for the page after a full one
type Next struct {
	ContinuationToken string

	// FrozenSnapshot is only set for a frozen one, to release it when stopping before the last page
	FrozenSnapshot *string
}

// EndFull ends a page that reached its limit with lastKey, so more can follow. A frozen snapshot stays frozen.
func (p *Page) EndFull(lastKey string) (*Next, error) {
	token := continuationToken{StartKey: lastKey}
	next := &Next{}
	if p.snapshot != nil {
		text, err := types.EncodeSnapshotRead(*p.snapshot)
		if err != nil {
			return nil, err
		}

		token.Snapshot = &text
		if p.frozen {
			next.FrozenSnapshot = &text
		}
	}

	var err error
	next.ContinuationToken, err = token.serialize()
	if err != nil {
		return nil, err
	}
	return next, nil
}

// EndLast ends the last page, which releases a frozen snapshot
func (p *Page) EndLast(ctx context.Context) error {
	if !p.frozen {
		return nil
	}

	// the freeze can have expired while the page was read, or be released by another request
	if err := p.db.RemoveSnapshotFreeze(ctx, *p.snapshot); err != nil && !errors.Is(err, snapshotfreezer.ErrNotFound) {
		return err
	}
	return nil
}

// Abort ends a page that failed. A snapshot frozen for it is released, as the client never got to know it.
// One of an earlier page stays frozen, so that the client can try again.
func (p *Page) Abort(ctx context.Context) {
	if p.token == nil {
		// it expires by itself when it cannot be released
		_ = p.EndLast(ctx)
	}
}

// ParseSnapshot decodes a snapshot given by a client
func ParseSnapshot(text string) (*types.SnapshotRead, error) {
	snapshot, err := types.DecodeSnapshotRead(text)
	if err != nil {
		return nil, userErr(err)
	}
	return snapshot, nil
}

func userErr(err error) error {
	return &morodb.Error{Kind: morodb.KindUser, Err: err}
}
