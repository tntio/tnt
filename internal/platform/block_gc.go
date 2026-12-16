package platform

import (
	"context"
	"crypto/rand"

	"github.com/bits-and-blooms/bloom/v3"
)

const (
	// liveKeyBloomDefaultCapacity is the cold-start capacity estimate for the
	// live-key set. Later GC scans reuse the live key count observed by the
	// previous scan, so a server that does not restart converges after one
	// pass. An underestimate only raises false positives (delaying garbage
	// collection), never false negatives.
	liveKeyBloomDefaultCapacity = 1 << 20
	liveKeyBloomFalsePositive   = 1e-4
)

// liveKeyFilter is a Bloom filter for one GC scan's live keys.
//
// A bloom.BloomFilter only supports concurrent reads; Add mutates the
// underlying bitset with non-atomic read-modify-write operations. This
// wrapper also reuses a scratch buffer, so it must only be used by one
// goroutine unless the caller adds its own synchronization.
type liveKeyFilter struct {
	salt   []byte
	filter *bloom.BloomFilter
	used   uint
	buf    []byte
}

func newLiveKeyFilter(capacity uint) (*liveKeyFilter, error) {
	if capacity == 0 {
		capacity = liveKeyBloomDefaultCapacity
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return &liveKeyFilter{
		salt:   salt,
		filter: bloom.NewWithEstimates(capacity, liveKeyBloomFalsePositive),
		buf:    make([]byte, 0, 128),
	}, nil
}

func (f *liveKeyFilter) keyBytes(key string) []byte {
	f.buf = append(f.buf[:0], f.salt...)
	f.buf = append(f.buf, key...)
	return f.buf
}

func (f *liveKeyFilter) Add(key string) {
	f.filter.Add(f.keyBytes(key))
	f.used++
}

func (f *liveKeyFilter) Test(key string) bool {
	return f.filter.Test(f.keyBytes(key))
}

func (s *Server) buildLiveKeyFilter(ctx context.Context) (*liveKeyFilter, error) {
	filter, err := newLiveKeyFilter(s.blockGCLiveKeys)
	if err != nil {
		return nil, err
	}
	if err := s.blocks.WalkLiveObjectKeys(ctx, func(key string) error {
		filter.Add(key)
		return nil
	}); err != nil {
		return nil, err
	}
	s.blockGCLiveKeys = filter.used
	return filter, nil
}
