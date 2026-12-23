package slicegroup

import (
	"context"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/internal/ioconcurrency"
	"github.com/0xB1a60/morodb/internal/primitive"
)

type Option func(*Config)

type Config struct {
	Limit int
}

func WithLimit(value int) Option {
	return func(o *Config) {
		o.Limit = value
	}
}

// SliceGroup runs goroutines and collects their results into a single []T safely.
// Each task receives a shared context and can return one or many results.
// Wait returns all results or the first error encountered.
type SliceGroup[T any] struct {
	ctx context.Context
	eg  *errgroup.Group

	result []T
	mu     sync.Mutex
}

func New[T any](ctx context.Context, opts ...Option) *SliceGroup[T] {
	g, gCtx := errgroup.WithContext(ctx)

	cfg := primitive.OptsToCfg[Config](opts...)

	if cfg.Limit == 0 {
		g.SetLimit(ioconcurrency.Max)
	} else {
		g.SetLimit(cfg.Limit)
	}

	return &SliceGroup[T]{
		result: make([]T, 0),
		ctx:    gCtx,
		eg:     g,
	}
}

func (sg *SliceGroup[T]) Go(f func(ctx context.Context) (*T, error)) *SliceGroup[T] {
	sg.eg.Go(func() error {
		release := ioconcurrency.Limit()
		defer release()

		t, err := f(sg.ctx)
		if err != nil {
			return err
		}
		sg.mu.Lock()
		sg.result = append(sg.result, *t)
		sg.mu.Unlock()
		return nil
	})
	return sg
}

func (sg *SliceGroup[T]) GoMany(f func(ctx context.Context) ([]T, error)) *SliceGroup[T] {
	sg.eg.Go(func() error {
		release := ioconcurrency.Limit()
		defer release()

		t, err := f(sg.ctx)
		if err != nil {
			return err
		}
		sg.mu.Lock()
		sg.result = append(sg.result, t...)
		sg.mu.Unlock()
		return nil
	})
	return sg
}

func (sg *SliceGroup[T]) Wait() ([]T, error) {
	if err := sg.eg.Wait(); err != nil {
		return nil, err
	}
	return sg.result, nil
}
