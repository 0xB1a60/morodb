package compression

import (
	"github.com/minio/minlz"
)

func minLZCompress(in []byte) (*ReusableBytes, error) {
	concurrencyLimiterCh <- struct{}{}
	defer func() {
		<-concurrencyLimiterCh
	}()

	maxLen := minlz.MaxEncodedLen(len(in))

	rb := pool.get(maxLen)
	if rb == nil {
		rb = &ReusableBytes{}
	}
	compressed, err := minlz.Encode(rb.B[:0], in, minlz.LevelFastestSIMD)
	if err != nil {
		pool.put(rb)
		return nil, err
	}
	rb.B = compressed
	return rb, nil
}

func minLZDecompress(in []byte) (*ReusableBytes, error) {
	concurrencyLimiterCh <- struct{}{}
	defer func() {
		<-concurrencyLimiterCh
	}()

	decodedLen, err := minlz.DecodedLen(in)
	if err != nil {
		return nil, err
	}

	rb := pool.get(decodedLen)
	if rb == nil {
		rb = &ReusableBytes{}
	}
	decompressed, err := minlz.Decode(rb.B[:0], in)
	if err != nil {
		pool.put(rb)
		return nil, err
	}

	rb.B = decompressed
	return rb, nil
}
