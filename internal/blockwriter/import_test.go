package blockwriter

import (
	"context"
	"encoding/binary"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

func ext4Image(size int64, pages map[int][]byte) []byte {
	raw := make([]byte, size)
	for index, page := range pages {
		copy(raw[int64(index)*pageSize:], page)
	}
	binary.LittleEndian.PutUint16(raw[1024+0x38:1024+0x3a], 0xef53)
	return raw
}

func TestImportImageValidation(t *testing.T) {
	dir := t.TempDir()
	size := int64(1 << 20)
	ext4Block := api.Block{ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4}
	xfsBlock := api.Block{ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSXFS}

	valid := filepath.Join(dir, "valid.raw")
	if err := os.WriteFile(valid, ext4Image(size, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := validateImportImage(valid, ext4Block); err != nil || got != size {
		t.Fatalf("validate ext4 image = %d, %v; want %d, nil", got, err, size)
	}
	if _, err := validateImportImage(valid, xfsBlock); err == nil || !strings.Contains(err.Error(), "not an xfs") {
		t.Fatalf("ext4 image as xfs error = %v", err)
	}

	wrongSize := filepath.Join(dir, "wrong-size.raw")
	if err := os.WriteFile(wrongSize, make([]byte, size/2), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validateImportImage(wrongSize, ext4Block); err == nil || !strings.Contains(err.Error(), "same size") {
		t.Fatalf("wrong-size image error = %v", err)
	}

	// A tar archive that happens to have the exact block size is still not a
	// raw filesystem image exported by tnt block export.
	tarLike := filepath.Join(dir, "archive.tar")
	raw := make([]byte, size)
	copy(raw, "archive.tar\000")
	if err := os.WriteFile(tarLike, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validateImportImage(tarLike, ext4Block); err == nil || !strings.Contains(err.Error(), "not an ext4") {
		t.Fatalf("tar-like image error = %v", err)
	}

	xfs := filepath.Join(dir, "xfs.raw")
	xfsRaw := make([]byte, size)
	copy(xfsRaw, "XFSB")
	if err := os.WriteFile(xfs, xfsRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := validateImportImage(xfs, xfsBlock); err != nil || got != size {
		t.Fatalf("validate xfs image = %d, %v; want %d, nil", got, err, size)
	}
}

func serveFakeBlockObjects(f *fakeBlockPlatform) {
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
}

func TestImportReplacesBlockFromExportedRawImage(t *testing.T) {
	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	serveFakeBlockObjects(f)
	ctx := context.Background()
	block := api.Block{ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4}

	// Publish an old filesystem image first.
	wo, err := ForBox(ctx, f.client(), block, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	oldPage := make([]byte, pageSize)
	for i := range oldPage {
		oldPage[i] = byte(0xC0 + i%7)
	}
	if _, err := wo.WriteAt(oldPage, 0); err != nil {
		t.Fatalf("write old page 0: %v", err)
	}
	if _, err := wo.WriteAt(oldPage, 3*pageSize); err != nil {
		t.Fatalf("write old page 3: %v", err)
	}
	if err := wo.Publish(ctx); err != nil {
		t.Fatalf("publish old image: %v", err)
	}
	if err := wo.Final(ctx); err != nil {
		t.Fatalf("release old writer: %v", err)
	}

	pageA := make([]byte, pageSize)
	for i := range pageA {
		pageA[i] = byte(0xA0 + i%11)
	}
	pageB := make([]byte, pageSize)
	for i := range pageB {
		pageB[i] = byte(0xB0 + i%13)
	}
	image := filepath.Join(t.TempDir(), "export.raw")
	raw := ext4Image(size, map[int][]byte{0: pageA, 2: pageB})
	if err := os.WriteFile(image, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Import(ctx, f.client(), block, image, false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("import into existing block without --force error = %v", err)
	}

	res, err := Import(ctx, f.client(), block, image, true)
	if err != nil {
		t.Fatalf("forced import: %v", err)
	}
	if res.Size != size || res.Written != 2*pageSize {
		t.Fatalf("import result = %+v, want size=%d written=%d", res, size, 2*pageSize)
	}

	w, err := ForRead(ctx, f.client(), block)
	if err != nil {
		t.Fatalf("ForRead: %v", err)
	}
	defer func() { _ = w.Final(ctx) }()
	got := make([]byte, pageSize)
	for _, tc := range []struct {
		index int64
		want  []byte
	}{
		{0, raw[:pageSize]},
		{1, make([]byte, pageSize)},
		{2, pageB},
		{3, make([]byte, pageSize)},
	} {
		if _, err := w.ReadAt(got, tc.index*pageSize); err != nil {
			t.Fatalf("read page %d: %v", tc.index, err)
		}
		if string(got) != string(tc.want) {
			t.Errorf("page %d after import does not match image", tc.index)
		}
	}
}

func TestImportIntoEmptyBlock(t *testing.T) {
	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	ctx := context.Background()
	block := api.Block{ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4}
	image := filepath.Join(t.TempDir(), "export.raw")
	page := make([]byte, pageSize)
	for i := range page {
		page[i] = byte(0x40 + i%5)
	}
	if err := os.WriteFile(image, ext4Image(size, map[int][]byte{1: page}), 0o644); err != nil {
		t.Fatal(err)
	}
	// The fake platform serves read/write objects through the same handler as
	// the other writer tests.
	serveFakeBlockObjects(f)
	if _, err := Import(ctx, f.client(), block, image, false); err != nil {
		t.Fatalf("import into empty block: %v", err)
	}
	w, err := ForRead(ctx, f.client(), block)
	if err != nil {
		t.Fatalf("ForRead: %v", err)
	}
	defer func() { _ = w.Final(ctx) }()
	got := make([]byte, pageSize)
	if _, err := w.ReadAt(got, pageSize); err != nil {
		t.Fatalf("read imported page: %v", err)
	}
	if string(got) != string(page) {
		t.Fatal("imported page does not match image")
	}
	if _, err := w.ReadAt(got, 2*pageSize); err != nil {
		t.Fatalf("read hole: %v", err)
	}
	for i, b := range got {
		if b != 0 {
			t.Fatalf("hole byte %d = %x, want 0", i, b)
		}
	}
}
