package platform

import (
	"context"
	"crypto/rand"

	"github.com/bits-and-blooms/bloom/v3"
)

const (
	liveKeyBloomInitialCapacity = 1 << 16
	liveKeyBloomFalsePositive   = 1e-4
)

// liveKeyFilter is a growable Bloom filter for one GC scan's live keys.
//
// A bloom.BloomFilter only supports concurrent reads; Add mutates the
// underlying bitset with non-atomic read-modify-write operations. This
// wrapper also reuses a scratch buffer, so it must only be used by one
// goroutine unless the caller adds its own synchronization.
type liveKeyFilter struct {
	salt   []byte
	layers []*bloom.BloomFilter
	caps   []uint
	used   []uint
	buf    []byte
}

func newLiveKeyFilter() (*liveKeyFilter, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	f := &liveKeyFilter{salt: salt, buf: make([]byte, 0, 128)}
	f.addLayer(liveKeyBloomInitialCapacity)
	return f, nil
}

func (f *liveKeyFilter) addLayer(capacity uint) {
	f.layers = append(f.layers, bloom.NewWithEstimates(capacity, liveKeyBloomFalsePositive))
	f.caps = append(f.caps, capacity)
	f.used = append(f.used, 0)
}

func (f *liveKeyFilter) keyBytes(key string) []byte {
	f.buf = append(f.buf[:0], f.salt...)
	f.buf = append(f.buf, key...)
	return f.buf
}

func (f *liveKeyFilter) Add(key string) {
	i := len(f.layers) - 1
	if f.used[i] >= f.caps[i] {
		f.addLayer(f.caps[i] * 2)
		i++
	}
	f.layers[i].Add(f.keyBytes(key))
	f.used[i]++
}

func (f *liveKeyFilter) Test(key string) bool {
	data := f.keyBytes(key)
	for _, layer := range f.layers {
		if layer.Test(data) {
			return true
		}
	}
	return false
}

func (s *Server) buildLiveKeyFilter(ctx context.Context) (*liveKeyFilter, error) {
	filter, err := newLiveKeyFilter()
	if err != nil {
		return nil, err
	}
	if err := s.blocks.WalkLiveObjectKeys(ctx, func(key string) error {
		filter.Add(key)
		return nil
	}); err != nil {
		return nil, err
	}
	return filter, nil
}
