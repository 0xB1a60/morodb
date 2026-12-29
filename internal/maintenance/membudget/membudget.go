package membudget

import (
	"context"

	"golang.org/x/sync/semaphore"
)

// Budget is an amount of memory shared by tasks running at the same time: a task takes its estimated cost before it
// allocates, and waits while there is not enough left. The waiting tasks are served in the order they came.
//
// A task must not run another one of the same budget inside it: both would wait for each other when the rest is taken
type Budget struct {
	size int64
	sem  *semaphore.Weighted
}

func New(size int64) *Budget {
	return &Budget{
		size: size,
		sem:  semaphore.NewWeighted(size),
	}
}

// Do runs the task once its cost fits in the budget, and gives it back when the task ends. A task which costs more than
// the whole budget runs alone. It returns the error of ctx, without running the task, when ctx is done while waiting
func (b *Budget) Do(ctx context.Context, cost int64, task func() error) error {
	cost = min(cost, b.size)

	if err := b.sem.Acquire(ctx, cost); err != nil {
		return err
	}
	defer b.sem.Release(cost)

	return task()
}

// UploadCost estimates the memory for uploading a file with objectstorage.Client.
//
// The S3 client reads up to the first 16MB with io.ReadAll, which takes up to 3 times what it reads, and only then
// allocates 2 buffers of 16MB for the other parts. The generic client streams from the file, so for it this is too much
func UploadCost(fileSize int64) int64 {
	const maxCost = 3 * 16 * 1024 * 1024
	return min(3*fileSize, maxCost)
}
