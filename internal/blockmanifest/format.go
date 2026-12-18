// Package blockmanifest encodes and decodes the protobuf columnar manifest
// stored in a block's S3 manifest object.
package blockmanifest

import (
	"bytes"
	"fmt"
	"math"
	"sort"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protowire"

	"gitea.com/tnthub/tnt/internal/api"
)

// Version is the manifest format version written by Encode.
const Version = 1

// maxManifestProtoBytes bounds the decompressed protobuf so a hostile writer
// cannot make the platform allocate an unbounded manifest.
const maxManifestProtoBytes = 64 << 20

var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

var (
	manifestEncoder = mustManifestEncoder()
	manifestDecoder = mustManifestDecoder()
)

func mustManifestEncoder() *zstd.Encoder {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1))
	if err != nil {
		panic(fmt.Sprintf("create manifest zstd encoder: %v", err))
	}
	return enc
}

func mustManifestDecoder() *zstd.Decoder {
	dec, err := zstd.NewReader(nil,
		zstd.WithDecoderMaxMemory(maxManifestProtoBytes),
		zstd.WithDecoderMaxWindow(maxManifestProtoBytes))
	if err != nil {
		panic(fmt.Sprintf("create manifest zstd decoder: %v", err))
	}
	return dec
}

const (
	fieldVersion      protowire.Number = 1
	fieldSize         protowire.Number = 2
	fieldFS           protowire.Number = 3
	fieldPacks        protowire.Number = 4
	fieldExtentCount  protowire.Number = 5
	fieldStartDeltas  protowire.Number = 6
	fieldLengths      protowire.Number = 7
	fieldPackIndices  protowire.Number = 8
	fieldOffsetDeltas protowire.Number = 9
)

func appendBytesField(dst []byte, num protowire.Number, b []byte) []byte {
	if len(b) == 0 {
		return dst
	}
	dst = protowire.AppendTag(dst, num, protowire.BytesType)
	return protowire.AppendBytes(dst, b)
}

func zigzag(v int64) uint64 {
	return uint64((v << 1) ^ (v >> 63))
}

func unzigzag(v uint64) int64 {
	return int64(v>>1) ^ -int64(v&1)
}

// Encode serializes a manifest as the protobuf columnar+delta format
// compressed with zstd. Decode also accepts legacy uncompressed protobuf
// manifests.
func Encode(m *api.BlockManifest) ([]byte, error) {
	proto, err := encodeProto(m)
	if err != nil {
		return nil, err
	}
	return manifestEncoder.EncodeAll(proto, nil), nil
}

func encodeProto(m *api.BlockManifest) ([]byte, error) {
	if m == nil {
		return nil, fmt.Errorf("the manifest is nil")
	}
	extents := append([]api.BlockExtent(nil), m.Extents...)
	sort.SliceStable(extents, func(i, j int) bool { return extents[i].Start < extents[j].Start })

	packSet := map[string]bool{}
	for _, e := range extents {
		if e.Zero {
			if e.Pack != "" || e.Offset != 0 {
				return nil, fmt.Errorf("a zero extent must not name a pack")
			}
			continue
		}
		if e.Pack != "" {
			packSet[e.Pack] = true
		}
	}
	packs := make([]string, 0, len(packSet))
	for p := range packSet {
		packs = append(packs, p)
	}
	sort.Strings(packs)
	packIndex := make(map[string]uint64, len(packs))
	for i, p := range packs {
		packIndex[p] = uint64(i + 1)
	}

	var out []byte
	out = protowire.AppendTag(out, fieldVersion, protowire.VarintType)
	out = protowire.AppendVarint(out, Version)
	out = protowire.AppendTag(out, fieldSize, protowire.VarintType)
	out = protowire.AppendVarint(out, uint64(m.Size))
	out = protowire.AppendTag(out, fieldFS, protowire.BytesType)
	out = protowire.AppendBytes(out, []byte(m.FS))
	for _, p := range packs {
		out = protowire.AppendTag(out, fieldPacks, protowire.BytesType)
		out = protowire.AppendBytes(out, []byte(p))
	}
	out = protowire.AppendTag(out, fieldExtentCount, protowire.VarintType)
	out = protowire.AppendVarint(out, uint64(len(extents)))

	var starts, lengths, indices, offsets []byte
	prevStart := int64(0)
	prevOffset := int64(0)
	for i, e := range extents {
		if e.Start < 0 || e.Start%api.BlockExtentSize != 0 || e.Length < 0 || e.Length%api.BlockExtentSize != 0 {
			return nil, fmt.Errorf("extent %d is not 4 KiB aligned", i)
		}
		startBlock := e.Start / api.BlockExtentSize
		if i == 0 {
			starts = protowire.AppendVarint(starts, uint64(startBlock))
		} else {
			starts = protowire.AppendVarint(starts, uint64(startBlock-prevStart))
		}
		prevStart = startBlock
		lengths = protowire.AppendVarint(lengths, uint64(e.Length/api.BlockExtentSize))

		if e.Zero {
			indices = protowire.AppendVarint(indices, 0)
			if i == 0 {
				offsets = protowire.AppendVarint(offsets, zigzag(0))
			} else {
				offsets = protowire.AppendVarint(offsets, zigzag(0-prevOffset))
			}
			prevOffset = 0
			continue
		}
		if e.Pack == "" {
			return nil, fmt.Errorf("extent %d names no pack", i)
		}
		if e.Offset < 0 || e.Offset%api.BlockExtentSize != 0 {
			return nil, fmt.Errorf("extent %d pack offset is not 4 KiB aligned", i)
		}
		offsetBlock := e.Offset / api.BlockExtentSize
		indices = protowire.AppendVarint(indices, packIndex[e.Pack])
		if i == 0 {
			offsets = protowire.AppendVarint(offsets, zigzag(offsetBlock))
		} else {
			offsets = protowire.AppendVarint(offsets, zigzag(offsetBlock-prevOffset))
		}
		prevOffset = offsetBlock
	}
	out = appendBytesField(out, fieldStartDeltas, starts)
	out = appendBytesField(out, fieldLengths, lengths)
	out = appendBytesField(out, fieldPackIndices, indices)
	out = appendBytesField(out, fieldOffsetDeltas, offsets)
	return out, nil
}

type decodedColumns struct {
	version uint32
	size    uint64
	fs      string
	packs   []string
	count   uint64
	starts  []byte
	lengths []byte
	indices []byte
	offsets []byte
}

func appendPackedVarints(col []byte) ([]uint64, error) {
	out := []uint64{}
	for len(col) > 0 {
		v, n := protowire.ConsumeVarint(col)
		if n < 0 {
			return nil, fmt.Errorf("invalid packed varint: %v", protowire.ParseError(n))
		}
		out = append(out, v)
		col = col[n:]
	}
	return out, nil
}

// Decode parses and validates a manifest object. It accepts both zstd
// compressed manifests written by Encode and legacy uncompressed protobuf
// manifests.
func Decode(raw []byte) (*api.BlockManifest, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("the manifest is empty")
	}
	if bytes.HasPrefix(raw, zstdMagic) {
		proto, err := manifestDecoder.DecodeAll(raw, nil)
		if err != nil {
			return nil, fmt.Errorf("decompress zstd manifest: %w", err)
		}
		return decodeProto(proto)
	}
	return decodeProto(raw)
}

func decodeProto(raw []byte) (*api.BlockManifest, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("the manifest is empty")
	}
	var c decodedColumns
	rest := raw
	for len(rest) > 0 {
		num, typ, n := protowire.ConsumeTag(rest)
		if n < 0 {
			return nil, fmt.Errorf("invalid manifest protobuf tag: %v", protowire.ParseError(n))
		}
		rest = rest[n:]
		switch num {
		case fieldVersion:
			if typ != protowire.VarintType {
				return nil, fmt.Errorf("manifest version has the wrong wire type")
			}
			v, n := protowire.ConsumeVarint(rest)
			if n < 0 {
				return nil, fmt.Errorf("invalid manifest version: %v", protowire.ParseError(n))
			}
			c.version = uint32(v)
			rest = rest[n:]
		case fieldSize:
			if typ != protowire.VarintType {
				return nil, fmt.Errorf("manifest size has the wrong wire type")
			}
			v, n := protowire.ConsumeVarint(rest)
			if n < 0 {
				return nil, fmt.Errorf("invalid manifest size: %v", protowire.ParseError(n))
			}
			c.size = v
			rest = rest[n:]
		case fieldFS, fieldPacks:
			if typ != protowire.BytesType {
				return nil, fmt.Errorf("manifest field %d has the wrong wire type", num)
			}
			b, n := protowire.ConsumeBytes(rest)
			if n < 0 {
				return nil, fmt.Errorf("invalid manifest field %d: %v", num, protowire.ParseError(n))
			}
			if num == fieldFS {
				c.fs = string(b)
			} else {
				c.packs = append(c.packs, string(b))
			}
			rest = rest[n:]
		case fieldExtentCount:
			if typ != protowire.VarintType {
				return nil, fmt.Errorf("manifest extent count has the wrong wire type")
			}
			v, n := protowire.ConsumeVarint(rest)
			if n < 0 {
				return nil, fmt.Errorf("invalid manifest extent count: %v", protowire.ParseError(n))
			}
			c.count = v
			rest = rest[n:]
		case fieldStartDeltas, fieldLengths, fieldPackIndices, fieldOffsetDeltas:
			if typ != protowire.BytesType {
				return nil, fmt.Errorf("manifest column %d has the wrong wire type", num)
			}
			b, n := protowire.ConsumeBytes(rest)
			if n < 0 {
				return nil, fmt.Errorf("invalid manifest column %d: %v", num, protowire.ParseError(n))
			}
			col := append([]byte(nil), b...)
			switch num {
			case fieldStartDeltas:
				c.starts = col
			case fieldLengths:
				c.lengths = col
			case fieldPackIndices:
				c.indices = col
			case fieldOffsetDeltas:
				c.offsets = col
			}
			rest = rest[n:]
		default:
			n := protowire.ConsumeFieldValue(num, typ, rest)
			if n < 0 {
				return nil, fmt.Errorf("invalid unknown manifest field %d: %v", num, protowire.ParseError(n))
			}
			rest = rest[n:]
		}
	}
	if c.version != Version {
		return nil, fmt.Errorf("unsupported manifest version %d", c.version)
	}
	if c.size > math.MaxInt64 {
		return nil, fmt.Errorf("manifest size is too large")
	}
	if c.count > uint64(len(raw)) {
		return nil, fmt.Errorf("manifest extent count %d is too large", c.count)
	}
	starts, err := appendPackedVarints(c.starts)
	if err != nil {
		return nil, err
	}
	lengths, err := appendPackedVarints(c.lengths)
	if err != nil {
		return nil, err
	}
	indices, err := appendPackedVarints(c.indices)
	if err != nil {
		return nil, err
	}
	offsets, err := appendPackedVarints(c.offsets)
	if err != nil {
		return nil, err
	}
	n := int(c.count)
	if len(starts) != n || len(lengths) != n || len(indices) != n || len(offsets) != n {
		return nil, fmt.Errorf("manifest columns have inconsistent lengths")
	}
	m := &api.BlockManifest{Size: int64(c.size), FS: c.fs, Extents: make([]api.BlockExtent, 0, n)}
	var startBlock, offsetBlock int64
	for i := 0; i < n; i++ {
		if i == 0 {
			if starts[i] > uint64(math.MaxInt64) {
				return nil, fmt.Errorf("manifest start block overflows")
			}
			startBlock = int64(starts[i])
			offsetBlock = unzigzag(offsets[i])
		} else {
			if starts[i] > uint64(math.MaxInt64-startBlock) {
				return nil, fmt.Errorf("manifest start block overflows")
			}
			startBlock += int64(starts[i])
			delta := unzigzag(offsets[i])
			if (delta > 0 && offsetBlock > math.MaxInt64-delta) ||
				(delta < 0 && offsetBlock < math.MinInt64-delta) {
				return nil, fmt.Errorf("manifest pack offset overflows")
			}
			offsetBlock += delta
		}
		if offsetBlock < 0 {
			return nil, fmt.Errorf("manifest has a negative pack offset")
		}
		if startBlock < 0 || startBlock > math.MaxInt64/api.BlockExtentSize ||
			lengths[i] > uint64(math.MaxInt64/api.BlockExtentSize) {
			return nil, fmt.Errorf("manifest extent is out of range")
		}
		e := api.BlockExtent{
			Start:  startBlock * api.BlockExtentSize,
			Length: int64(lengths[i]) * api.BlockExtentSize,
		}
		idx := indices[i]
		if idx == 0 {
			if offsetBlock != 0 {
				return nil, fmt.Errorf("a zero extent must not have a pack offset")
			}
			e.Zero = true
			offsetBlock = 0
		} else {
			if idx > uint64(len(c.packs)) {
				return nil, fmt.Errorf("manifest pack index %d is out of range", idx)
			}
			e.Pack = c.packs[idx-1]
			e.Offset = offsetBlock * api.BlockExtentSize
		}
		m.Extents = append(m.Extents, e)
	}
	return m, nil
}
