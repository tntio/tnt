package blockmanifest

import (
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
