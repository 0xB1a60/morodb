package compression

import (
	"github.com/klauspost/compress/s2"
)

func s2Compress(in []byte) (*ReusableBytes, error) {
	concurrencyLimiterCh <- struct{}{}
	defer func() {
		<-concurrencyLimiterCh
	}()

	maxLen := s2.MaxEncodedLen(len(in))

	rb := pool.get(maxLen)
	if rb == nil {
		rb = &ReusableBytes{}
	}
	//nolint:staticcheck // persisted data is in the S2 format, minlz is not compatible
	compressed := s2.Encode(rb.B[:0], in)

	rb.B = compressed
	return rb, nil
}

func s2Decompress(in []byte) (*ReusableBytes, error) {
	concurrencyLimiterCh <- struct{}{}
	defer func() {
		<-concurrencyLimiterCh
	}()

	decodedLen, err := s2.DecodedLen(in)
	if err != nil {
		return nil, err
	}

	rb := pool.get(decodedLen)
	if rb == nil {
		rb = &ReusableBytes{}
	}
	decompressed, err := s2.Decode(rb.B[:0], in)
	if err != nil {
		pool.put(rb)
		return nil, err
	}

	rb.B = decompressed
	return rb, nil
}
