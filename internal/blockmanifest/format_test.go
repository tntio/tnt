package blockmanifest

import (
	"bytes"
	"reflect"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

func TestEncodeDecodeRoundTripColumnarDelta(t *testing.T) {
	const bs = api.BlockExtentSize
	want := &api.BlockManifest{
		Size: 64 << 20,
		FS:   api.BlockFSXFS,
		Extents: []api.BlockExtent{
			{Zero: true, Start: 0, Length: bs},
			{Start: 2 * bs, Length: bs, Pack: "blocks/tkt_1/z.pack", Offset: 2 * bs},
			{Zero: true, Start: 4 * bs, Length: 2 * bs},
			{Start: 8 * bs, Length: 3 * bs, Pack: "blocks/tkt_1/a.pack", Offset: 0},
			{Start: 12 * bs, Length: bs, Pack: "blocks/tkt_1/z.pack", Offset: 0},
		},
	}
	raw, err := Encode(want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	got, err := Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, want)
	}
}

func TestDecodeRejectsMalformedManifest(t *testing.T) {
	if _, err := Decode(nil); err == nil {
		t.Fatal("empty manifest was accepted")
	}
	if _, err := Decode([]byte{0x08, 0x02}); err == nil {
		t.Fatal("unsupported version was accepted")
	}
	raw, err := Encode(&api.BlockManifest{Size: 1 << 20, FS: api.BlockFSExt4})
	if err != nil {
		t.Fatalf("encode empty manifest: %v", err)
	}
	if _, err := Decode(append(raw, 0xff)); err == nil {
		t.Fatal("truncated unknown field was accepted")
	}
}

func TestEncodeUsesZstdAndDecodeAcceptsLegacy(t *testing.T) {
	const bs = api.BlockExtentSize
	want := &api.BlockManifest{Size: 1 << 30, FS: api.BlockFSXFS}
	for i := int64(0); i < 4096; i++ {
		pack := "blocks/tkt_1/a.pack"
		if i%2 == 1 {
			pack = "blocks/tkt_1/b.pack"
		}
		want.Extents = append(want.Extents, api.BlockExtent{
			Start: i * 2 * bs, Length: bs, Pack: pack, Offset: i * bs,
		})
	}
	legacy, err := encodeProto(want)
	if err != nil {
		t.Fatalf("encode legacy: %v", err)
	}
	raw, err := Encode(want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !bytes.HasPrefix(raw, zstdMagic) {
		t.Fatalf("encoded manifest does not start with zstd magic: %x", raw[:min(len(raw), 8)])
	}
	if len(raw) >= len(legacy) {
		t.Fatalf("compressed manifest is not smaller: %d >= %d", len(raw), len(legacy))
	}
	for name, encoded := range map[string][]byte{"zstd": raw, "legacy": legacy} {
		got, err := Decode(encoded)
		if err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("decode %s round trip mismatch", name)
		}
	}
	if _, err := Decode(append(append([]byte(nil), zstdMagic...), []byte("broken")...)); err == nil {
		t.Fatal("malformed zstd manifest was accepted")
	}
}
