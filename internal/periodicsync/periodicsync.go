package periodicsync

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/pkg/stopchctx"
)

type Client struct {
	changelogClient *changelog.Client
	blockClient     *block.Client

	interval time.Duration

	skipCycle atomic.Bool

	stopCh chan struct{}
	done   chan struct{}
}

func New(interval time.Duration, changelogClient *changelog.Client, blockClient *block.Client) *Client {
	c := &Client{
		changelogClient: changelogClient,
		blockClient:     blockClient,
		interval:        interval,
		stopCh:          make(chan struct{}),
		done:            make(chan struct{}),
	}
	c.schedule()
	return c
}

func (s *Client) schedule() {
	ticker := time.NewTicker(s.interval)

	go func() {
		defer close(s.done)
		defer ticker.Stop()

		ctx, cancelFunc := stopchctx.For(s.stopCh)
		defer cancelFunc()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if s.skipCycle.Swap(false) {
					continue
				}

				rm, err := s.changelogClient.Sync()
				if err != nil {
					slog.ErrorContext(ctx, "err fetching latest manifest",
						"interval", s.interval,
						"err", err)
					continue
				}

				if err := s.blockClient.Sync(ctx, rm); err != nil {
					slog.ErrorContext(ctx, "err loading latest blocks",
						"err", err)
				}
			}
		}
	}()
}

func (s *Client) SkipNextSync() {
	s.skipCycle.Store(true)
}

func (s *Client) Close() {
	close(s.stopCh)
	<-s.done
}
