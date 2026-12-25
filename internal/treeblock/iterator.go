package treeblock

import (
	"context"
	"fmt"

	"github.com/0xB1a60/morodb/internal/block"
)

// Iterator walks the leaves from left to right. It does not use the cache, as it would replace the pages
// which are read by key with ones that are read once. It is not safe for concurrent use, and has nothing to close
type Iterator struct {
	reader *Reader

	// startKey is exclusive, nil starts from the beginning
	startKey *string

	started   bool
	exhausted bool
	// failed is the first error of reading the block. It is returned from then on, as going on after it would skip keys
	failed error

	// inner are the current pages of the inner levels, from the root down
	inner []innerPage

	leaf     page
	position int

	key string
	rec record

	// the leaves and the values are at different places of the file, each is read in order
	leaves window
	values window
}

type innerPage struct {
	page     page
	position int
	raw      []byte
}

// Scan iterates the block from the start key, which is exclusive, or from the beginning when it is nil
func (r *Reader) Scan(startKey *string) *Iterator {
	it := &Iterator{
		reader:   r,
		startKey: startKey,
		inner:    make([]innerPage, r.levels),
		leaves:   newWindow(r.file, r.size),
		values:   newWindow(r.file, r.size),
	}
	if r.levels == 0 {
		it.leaf = r.root
	} else {
		it.inner[0].page = r.root
	}
	return it
}

// Next moves to the next key, it returns false when there is none left or on an error. After a canceled context it can
// be called again, any other error is final
func (i *Iterator) Next(ctx context.Context) (bool, error) {
	if i.exhausted || i.failed != nil {
		return false, i.failed
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	moved, err := i.move()
	i.failed = err
	i.exhausted = !moved
	return moved, err
}

func (i *Iterator) move() (bool, error) {
	if i.started {
		i.position++
	} else {
		i.started = true
		if err := i.seekStart(); err != nil {
			return false, fmt.Errorf("finding start: %w", err)
		}
	}

	if i.position >= i.leaf.count {
		moved, err := i.nextLeaf()
		if err != nil {
			return false, fmt.Errorf("moving to next leaf: %w", err)
		}
		if !moved {
			return false, nil
		}
	}
	if err := i.load(); err != nil {
		return false, err
	}
	return true, nil
}

func (i *Iterator) load() error {
	suffix, body, err := i.leaf.entry(i.position)
	if err != nil {
		return err
	}
	i.key = i.leaf.key(suffix)
	if i.rec, err = parseRecord(body, i.leaf.base); err != nil {
		return fmt.Errorf("parsing record of key %s: %w", i.key, err)
	}
	return nil
}

func (i *Iterator) seekStart() error {
	if err := i.descend(0, i.startKey); err != nil || i.startKey == nil {
		return err
	}
	position, same, err := i.leaf.search(*i.startKey)
	if err != nil {
		return err
	}
	if same {
		position++
	}
	i.position = position
	return nil
}

// nextLeaf returns false after the last leaf
func (i *Iterator) nextLeaf() (bool, error) {
	for level := len(i.inner) - 1; level >= 0; level-- {
		inner := &i.inner[level]
		if inner.position+1 >= inner.page.count {
			continue
		}
		inner.position++
		return true, i.descendFrom(level)
	}
	return false, nil
}

// descend moves the pages below the level to the ones which hold the key, or the first ones when it is nil
func (i *Iterator) descend(level int, key *string) error {
	for ; level < len(i.inner); level++ {
		inner := &i.inner[level]
		inner.position = 0
		if key != nil {
			position, err := inner.page.childOf(*key)
			if err != nil {
				return err
			}
			inner.position = position
		}
		if err := i.loadChild(level); err != nil {
			return err
		}
	}
	return nil
}

// descendFrom loads the current child of the level, and the first pages below it
func (i *Iterator) descendFrom(level int) error {
	if err := i.loadChild(level); err != nil {
		return err
	}
	return i.descend(level+1, nil)
}

func (i *Iterator) loadChild(level int) error {
	offset, size, err := i.inner[level].page.child(i.inner[level].position)
	if err != nil {
		return err
	}

	if level+1 < len(i.inner) {
		below := &i.inner[level+1]
		if below.raw, err = i.reader.readAt(offset, size, below.raw); err != nil {
			return err
		}
		below.page, err = parsePage(below.raw)
		return err
	}

	raw, err := i.leaves.read(offset, size)
	if err != nil {
		return err
	}
	i.position = 0
	i.leaf, err = parsePage(raw)
	return err
}

// Key returns the current key without reading its value, if it is apart, or decompressing it
func (i *Iterator) Key() block.KeyVersioned {
	return i.rec.keyVersioned(i.key)
}

// KV returns the current key with a decompressed copy of its value
func (i *Iterator) KV() (block.KV, error) {
	key, rec, err := i.record()
	if err != nil {
		return block.KV{}, err
	}
	d, err := i.reader.dictionaryOf(rec)
	if err != nil {
		return block.KV{}, err
	}
	return rec.kv(key, d)
}

// record returns the current key with its value as stored, which is valid only until the next call
func (i *Iterator) record() (string, record, error) {
	rec := i.rec
	if !rec.apart {
		return i.key, rec, nil
	}

	value, err := i.values.read(rec.ref.offset, rec.ref.size)
	if err == nil {
		err = rec.ref.verify(value)
	}
	if err != nil {
		return "", record{}, fmt.Errorf("loading value of key %s: %w", i.key, err)
	}
	rec.value = value
	// it is not where it was stored anymore
	rec.apart = false
	rec.ref = valueRef{}
	return i.key, rec, nil
}
