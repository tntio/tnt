package blockwriter

import (
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

func TestSubtractExtentsCutsHolesAndKeepsOffsets(t *testing.T) {
	base := []api.BlockExtent{
		{Start: 0, Length: 16384, Pack: "p1", Offset: 100, SHA256: "sum"},
		{Start: 32768, Length: 4096, Pack: "p2", Offset: 0, SHA256: "sum2"},
	}
	holes := []api.BlockExtent{
		{Start: 4096, Length: 4096, Pack: "p3"},
	}
	got := subtractExtents(base, holes)
	if len(got) != 3 {
		t.Fatalf("subtractExtents returned %d extents, want 3: %+v", len(got), got)
	}
	want := []api.BlockExtent{
		{Start: 0, Length: 4096, Pack: "p1", Offset: 100, SHA256: ""},
		{Start: 8192, Length: 8192, Pack: "p1", Offset: 100 + 8192, SHA256: ""},
		{Start: 32768, Length: 4096, Pack: "p2", Offset: 0, SHA256: "sum2"},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("extent %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// A hole covering an entire extent removes it.
	got = subtractExtents(base, []api.BlockExtent{{Start: 32768, Length: 4096}})
	if len(got) != 1 || got[0].Start != 0 || got[0].Length != 16384 {
		t.Fatalf("whole-extent hole left %+v", got)
	}

	// Zero extents keep their Zero flag and pack offset untouched.
	zeros := []api.BlockExtent{{Start: 0, Length: 12288, Zero: true}}
	got = subtractExtents(zeros, []api.BlockExtent{{Start: 4096, Length: 4096}})
	if len(got) != 2 || !got[0].Zero || !got[1].Zero || got[0].Length != 4096 || got[1].Start != 8192 {
		t.Fatalf("zero extent split = %+v", got)
	}
}
