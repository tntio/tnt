package platform

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockmanifest"
	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/store"
)

const (
	presignTTL  = 5 * time.Minute
	maxStaged   = 10000
	blockPrefix = "blocks/"
)

// Variables so tests can exercise multipart and GC timing without huge
// objects or long waits.
var (
	blockMultipartThreshold int64 = 64 << 20
	blockMultipartPartSize  int64 = 16 << 20
	blockGCListInterval           = 5 * time.Minute
	blockGCDeleteLimit            = 1000
)

// SetBlockRepository configures the object store the platform signs URLs
// for and verifies staged objects against.
func (s *Server) SetBlockRepository(raw string) error {
	cfg, err := blockstore.ParseRepository(raw)
	if err != nil {
		return err
	}
	s.setBlockObjects(blockstore.NewS3(cfg))
	s.repository = raw
	return nil
}

func (s *Server) setBlockObjects(objects blockstore.ObjectStore) {
	s.objects = objects
	if s.blocks != nil {
		s.blocks.SetManifestReader(objects)
	}
}

func (s *Server) blockView(caller store.Project, b blockstore.Block) api.Block {
	access := api.BlockAccessOwner
	if b.ProjectID != caller.ID {
		access = api.BlockAccessPublic
	} else if b.Public {
		access = api.BlockAccessPublic
	}
	return api.Block{
		ID:        b.ID,
		Name:      b.Name,
		Size:      api.FormatBlockSize(b.SizeBytes),
		FS:        b.FS,
		State:     b.State,
		Access:    access,
		Parent:    b.ParentID,
		Box:       b.BoxName,
		CreatedAt: b.CreatedAt,
	}
}

func (s *Server) routeBlock(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
		return
	}
	id, err := url.PathUnescape(parts[0])
	if err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the block id is not valid")
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		s.getBlock(w, r, id)
	case len(parts) == 1 && r.Method == http.MethodPatch:
		s.patchBlock(w, r, id)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		s.deleteBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "resize" && r.Method == http.MethodPost:
		s.resizeBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "fork" && r.Method == http.MethodPost:
		s.forkBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "claim" && r.Method == http.MethodPost:
		s.claimBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "heartbeat" && r.Method == http.MethodPost:
		s.heartbeatBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "open" && r.Method == http.MethodPost:
		s.openBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "stage" && r.Method == http.MethodPost:
		s.stageBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "parts" && r.Method == http.MethodPost:
		s.partURLsBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "complete" && r.Method == http.MethodPost:
		s.completeBlockUpload(w, r, id)
	case len(parts) == 2 && parts[1] == "abort-upload" && r.Method == http.MethodPost:
		s.abortBlockUpload(w, r, id)
	case len(parts) == 2 && parts[1] == "commit" && r.Method == http.MethodPost:
		s.commitBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "release" && r.Method == http.MethodPost:
		s.releaseBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "fail" && r.Method == http.MethodPost:
		s.failBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "inspect" && r.Method == http.MethodGet:
		s.inspectBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "snapshot" && r.Method == http.MethodGet:
		s.snapshotBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "recover" && r.Method == http.MethodPost:
		s.recoverBlock(w, r, id)
	case len(parts) == 2 && parts[1] == "readers" && r.Method == http.MethodPost:
		s.createBlockReader(w, r, id)
	case len(parts) == 3 && parts[1] == "readers" && r.Method == http.MethodPost:
		readerID, uerr := url.PathUnescape(parts[2])
		if uerr != nil {
			writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the reader id is not valid")
			return
		}
		s.refreshBlockReader(w, r, id, readerID)
	case len(parts) == 3 && parts[1] == "readers" && r.Method == http.MethodDelete:
		readerID, uerr := url.PathUnescape(parts[2])
		if uerr != nil {
			writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the reader id is not valid")
			return
		}
		s.releaseBlockReader(w, r, id, readerID)
	default:
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
	}
}

func (s *Server) listBlocks(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	blocks, err := s.blocks.ListVisible(r.Context(), project.ID)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	out := make([]api.Block, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, s.blockView(project, b))
	}
	api.SortBlocks(out)
	writeJSON(w, http.StatusOK, map[string]any{"blocks": out})
}

func (s *Server) createBlock(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	var req api.BlockCreateRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the block name is required")
		return
	}
	size := api.DefaultBlockSize
	if strings.TrimSpace(req.Size) != "" {
		parsed, err := api.ParseBlockSize(req.Size)
		if err != nil {
			writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
			return
		}
		size = parsed
	}
	fs := strings.TrimSpace(req.FS)
	if fs == "" {
		fs = api.BlockFSExt4
	}
	if !api.ValidBlockFS(fs) {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, fmt.Sprintf("unsupported filesystem %q", fs))
		return
	}
	b, err := s.blocks.Create(r.Context(), project.ID, req.Name, size, fs)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.blockView(project, b))
}

func (s *Server) getBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	b, err := s.blocks.Get(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if b.ProjectID != project.ID && !b.Public {
		writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("block %q does not exist", id))
		return
	}
	writeJSON(w, http.StatusOK, s.blockView(project, b))
}

func (s *Server) inspectBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	ins, err := s.blocks.Inspect(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	b := ins.Block
	if b.ProjectID != project.ID && !b.Public {
		writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("block %q does not exist", id))
		return
	}
	out := api.BlockInspect{
		Block:          s.blockView(project, b),
		Head:           b.HeadManifestKey,
		HeadSize:       ins.Size,
		Manifest:       ins.Manifest,
		Packs:          ins.Packs,
		ZeroExtents:    ins.ZeroExtents,
		Integrity:      s.checkBlockIntegrity(r.Context(), b),
		Writer:         b.WriterID,
		Ticket:         b.Ticket,
		LeaseExpiresAt: b.LeaseExpiresAt,
		Staged:         ins.Staged,
		LeaseEpoch:     b.LeaseEpoch,
		FailedWriter:   b.FailedWriterID,
		FailedAt:       b.FailedAt,
		FailedReason:   b.FailedReason,
		Readers:        ins.Readers,
	}
	if out.Packs == nil {
		out.Packs = []api.BlockPackInfo{}
	}
	if out.Staged == nil {
		out.Staged = []api.BlockStagedInfo{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) snapshotBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	snap, err := s.blocks.Snapshot(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	b := snap.Block
	if b.ProjectID != project.ID && !b.Public {
		writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("block %q does not exist", id))
		return
	}
	out := api.BlockSnapshot{Block: s.blockView(project, b), Head: snap.Head}
	if snap.Manifest != nil {
		if s.objects == nil {
			writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
				"the block repository is not configured")
			return
		}
		mURL, err := s.objects.PresignGet(snap.Head, presignTTL)
		if err != nil {
			writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		out.Manifest = snap.Manifest
		out.ManifestURL = mURL
		for _, o := range snap.Objects {
			u, err := s.objects.PresignGet(o.Key, presignTTL)
			if err != nil {
				writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			o.URL = u
			out.Objects = append(out.Objects, o)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

const blockReaderTTL = 2 * time.Minute

func (s *Server) readerSnapshot(project store.Project, b blockstore.Block, reader blockstore.Reader) (api.BlockSnapshot, *api.Fault) {
	out := api.BlockSnapshot{
		Block:    s.blockView(project, b),
		Head:     reader.HeadManifestKey,
		Manifest: reader.Manifest,
		ReaderID: reader.ID,
	}
	if reader.Manifest == nil {
		return out, nil
	}
	if s.objects == nil {
		return api.BlockSnapshot{}, api.NewFault(503, api.CodeBlockRepository, "the block repository is not configured")
	}
	mURL, err := s.objects.PresignGet(reader.HeadManifestKey, presignTTL)
	if err != nil {
		return api.BlockSnapshot{}, api.NewFault(500, "internal_error", "%v", err)
	}
	out.ManifestURL = mURL
	for _, o := range reader.Objects {
		u, err := s.objects.PresignGet(o.Key, presignTTL)
		if err != nil {
			return api.BlockSnapshot{}, api.NewFault(500, "internal_error", "%v", err)
		}
		o.URL = u
		out.Objects = append(out.Objects, o)
	}
	return out, nil
}

func (s *Server) createBlockReader(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	b, err := s.blocks.Get(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if b.ProjectID != project.ID && !b.Public {
		writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("block %q does not exist", id))
		return
	}
	reader, err := s.blocks.OpenReader(r.Context(), id, project.ID, blockReaderTTL)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	out, fault := s.readerSnapshot(project, b, reader)
	if fault != nil {
		_ = s.blocks.ReleaseReader(r.Context(), id, reader.ID)
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// authorizeBlockReader checks that the caller may refresh or release a
// reader pin. A pin outlives the block it was created from, so after the
// block is deleted the caller's project recorded on the pin is enough.
func (s *Server) authorizeBlockReader(w http.ResponseWriter, r *http.Request, project store.Project, id, readerID string) (blockstore.Block, bool) {
	reader, err := s.blocks.Reader(r.Context(), id, readerID)
	if err != nil {
		writeFault(r, w, err)
		return blockstore.Block{}, false
	}
	b, err := s.blocks.Get(r.Context(), id)
	if err == nil {
		if b.ProjectID != project.ID && !b.Public {
			writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("block %q does not exist", id))
			return blockstore.Block{}, false
		}
		return b, true
	}
	if fault, ok := api.AsFault(err); !ok || fault.Code != api.CodeBlockNotFound {
		writeFault(r, w, err)
		return blockstore.Block{}, false
	}
	if reader.ProjectID != project.ID {
		writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("block %q does not exist", id))
		return blockstore.Block{}, false
	}
	return blockstore.Block{ID: id, ProjectID: project.ID}, true
}

func (s *Server) refreshBlockReader(w http.ResponseWriter, r *http.Request, id, readerID string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	b, ok := s.authorizeBlockReader(w, r, project, id, readerID)
	if !ok {
		return
	}
	reader, err := s.blocks.RefreshReader(r.Context(), id, readerID, blockReaderTTL)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	out, fault := s.readerSnapshot(project, b, reader)
	if fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) releaseBlockReader(w http.ResponseWriter, r *http.Request, id, readerID string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	if _, ok := s.authorizeBlockReader(w, r, project, id, readerID); !ok {
		return
	}
	if err := s.blocks.ReleaseReader(r.Context(), id, readerID); err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"released": readerID})
}

// checkBlockIntegrity checks that a block's published head is complete:
// the head manifest and every pack the manifest refers to are in the object
// store, and their sizes are what the manifest says. A block with no
// published head has nothing to read and is complete.
//
// Both inspect and recover report this result: inspect shows it, and recover
// refuses to release a lease when the head it would keep cannot be read.
func (s *Server) checkBlockIntegrity(ctx context.Context, b blockstore.Block) api.BlockIntegrity {
	if b.HeadManifestKey == "" {
		return api.BlockIntegrity{OK: true}
	}
	if s.objects == nil {
		return api.BlockIntegrity{Problem: "the block repository is not configured"}
	}
	snap, err := s.blocks.Snapshot(ctx, b.ID)
	if err != nil {
		return api.BlockIntegrity{Problem: err.Error()}
	}
	if snap.Head == "" || snap.Manifest == nil {
		return api.BlockIntegrity{Problem: "the head manifest is missing"}
	}
	present := map[string]bool{}
	for _, o := range snap.Objects {
		present[o.Key] = true
	}
	for _, e := range snap.Manifest.Extents {
		if e.Zero {
			continue
		}
		if e.Pack == "" || !present[e.Pack] {
			return api.BlockIntegrity{
				Problem: fmt.Sprintf("the manifest refers to pack %q with no object record", e.Pack),
			}
		}
	}
	headSize, err := s.objects.Head(ctx, snap.Head)
	if err != nil {
		return api.BlockIntegrity{
			Problem: fmt.Sprintf("object %q is missing or unreadable: %v", snap.Head, err),
		}
	}
	if headSize != snap.Size {
		return api.BlockIntegrity{
			Problem: fmt.Sprintf("object %q has size %d, expected %d", snap.Head, headSize, snap.Size),
		}
	}
	for _, o := range snap.Objects {
		got, err := s.objects.Head(ctx, o.Key)
		if err != nil {
			return api.BlockIntegrity{
				Problem: fmt.Sprintf("object %q is missing or unreadable: %v", o.Key, err),
			}
		}
		if o.Size > 0 && got < o.Size {
			return api.BlockIntegrity{
				Problem: fmt.Sprintf("object %q has size %d, expected at least %d", o.Key, got, o.Size),
			}
		}
	}
	return api.BlockIntegrity{OK: true}
}

func (s *Server) recoverBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	b, err := s.blocks.Get(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if b.ProjectID != project.ID {
		if b.Public {
			writeError(r, w, http.StatusForbidden, api.CodeBlockPublic,
				fmt.Sprintf("public block %q can only be forked", b.Name))
		} else {
			writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("block %q does not exist", id))
		}
		return
	}
	var req api.BlockRecoverRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if b.HeadManifestKey != "" && s.objects == nil {
		writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
			"the block repository is not configured")
		return
	}
	if integrity := s.checkBlockIntegrity(r.Context(), b); !integrity.OK {
		writeError(r, w, http.StatusConflict, "block_integrity",
			fmt.Sprintf("block %q is incomplete: %s", b.Name, integrity.Problem))
		return
	}
	res, err := s.blocks.Recover(r.Context(), id, req.Force)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.BlockRecover{
		Block:          s.blockView(project, res.Block),
		Recovered:      res.Recovered,
		ReleasedWriter: res.ReleasedWriter,
		DroppedStaged:  res.DroppedStaged,
	})
}

func (s *Server) deleteBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	if err := s.blocks.Delete(r.Context(), project.ID, project.System, id); err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) patchBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	var body struct {
		Public *bool `json:"public"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if body.Public == nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the request names no block property to change")
		return
	}
	b, err := s.blocks.SetPublic(r.Context(), project.ID, project.System, id, *body.Public)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.blockView(project, b))
}

func resizeManifestKey() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "blocks/resize/" + hex.EncodeToString(buf) + ".manifest", nil
}

// resizeBlock grows a detached block. When the block has a published head,
// a new manifest with the larger size is written first and the block's head
// is switched atomically; the packs are untouched because growth only adds
// implicit zero ranges. Shrinking is refused.
func (s *Server) resizeBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	var req api.BlockResizeRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	rawSize := strings.TrimSpace(req.Size)
	if rawSize == "" {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the block size is required")
		return
	}
	size, err := api.ParseBlockSize(rawSize)
	if err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	b, err := s.blocks.Get(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if b.ProjectID != project.ID {
		if b.Public {
			writeError(r, w, http.StatusForbidden, api.CodeBlockPublic,
				fmt.Sprintf("public block %q can only be forked", b.Name))
		} else {
			writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("block %q does not exist", id))
		}
		return
	}
	if b.State == api.BlockStateAttached || b.WriterID != "" {
		writeError(r, w, http.StatusConflict, api.CodeBlockConflict, fmt.Sprintf("block %q is attached", b.Name))
		return
	}
	if size < b.SizeBytes {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest,
			fmt.Sprintf("block %q cannot shrink from %s to %s; blocks can only grow",
				b.Name, api.FormatBlockSize(b.SizeBytes), api.FormatBlockSize(size)))
		return
	}
	if size == b.SizeBytes {
		writeJSON(w, http.StatusOK, s.blockView(project, b))
		return
	}
	newHead := b.HeadManifestKey
	if b.HeadManifestKey != "" {
		if s.objects == nil {
			writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
				"the block repository is not configured")
			return
		}
		raw, err := s.objects.Get(r.Context(), b.HeadManifestKey)
		if err != nil {
			writeError(r, w, http.StatusBadGateway, "object_store_error",
				fmt.Sprintf("could not read the manifest of block %q: %v", b.Name, err))
			return
		}
		m, err := blockmanifest.Decode(raw)
		if err != nil {
			writeError(r, w, http.StatusConflict, "block_integrity",
				fmt.Sprintf("block %q is not resizable: %v", b.Name, err))
			return
		}
		if m.FS != b.FS {
			writeError(r, w, http.StatusConflict, "block_integrity",
				fmt.Sprintf("block %q is not resizable: the manifest filesystem %q does not match %q", b.Name, m.FS, b.FS))
			return
		}
		m.Size = size
		encoded, err := blockmanifest.Encode(m)
		if err != nil {
			writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		key, err := resizeManifestKey()
		if err != nil {
			writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if err := s.objects.Put(r.Context(), key, encoded); err != nil {
			writeError(r, w, http.StatusBadGateway, "object_store_error",
				fmt.Sprintf("could not write the resized manifest of block %q: %v", b.Name, err))
			return
		}
		newHead = key
	}
	updated, err := s.blocks.Resize(r.Context(), project.ID, id, size, b.HeadManifestKey, newHead)
	if err != nil {
		if newHead != b.HeadManifestKey && s.objects != nil {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = s.objects.Delete(cleanupCtx, newHead)
			cancel()
		}
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.blockView(project, updated))
}

func (s *Server) forkBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(body.Name) == "" {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the block name is required")
		return
	}
	b, err := s.blocks.Fork(r.Context(), project.ID, id, body.Name)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.blockView(project, b))
}

func (s *Server) claimBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	var body struct {
		Writer string `json:"writer"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	lease, err := s.blocks.Claim(r.Context(), project.ID, id, body.Writer)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, lease)
}

// writerBlock loads the block and checks that the caller may speak for
// this writer.
func (s *Server) writerBlock(r *http.Request, project store.Project, id, writer, ticket string, epoch int64) (blockstore.Block, *api.Fault) {
	b, err := s.blocks.Get(r.Context(), id)
	if err != nil {
		f, ok := api.AsFault(err)
		if !ok {
			return blockstore.Block{}, api.NewFault(500, "internal_error", "%v", err)
		}
		return blockstore.Block{}, f
	}
	if strings.HasPrefix(writer, "box:") {
		boxID := strings.TrimPrefix(writer, "box:")
		if b.BoxID != boxID {
			return blockstore.Block{}, api.NewFault(403, api.CodeBlockWriter,
				"the writer does not hold the block %q", b.Name)
		}
		if !project.System {
			box, found := s.store.BoxByID(boxID)
			if !found || box.Project != project.ID {
				return blockstore.Block{}, api.NewFault(403, api.CodeBlockWriter,
					"the writer does not hold the block %q", b.Name)
			}
		}
		if epoch != 0 && b.LeaseEpoch != 0 && epoch != b.LeaseEpoch {
			return blockstore.Block{}, api.NewFault(409, api.CodeBlockWriter,
				"the writer lease epoch of block %q is stale", b.Name)
		}
		return b, nil
	}
	if b.ProjectID != project.ID {
		if b.Public {
			return blockstore.Block{}, api.NewFault(403, api.CodeBlockPublic,
				"public block %q can only be forked", b.Name)
		}
		return blockstore.Block{}, api.NewFault(404, api.CodeBlockNotFound, "block %q does not exist", id)
	}
	if epoch != 0 && b.LeaseEpoch != 0 && epoch != b.LeaseEpoch {
		return blockstore.Block{}, api.NewFault(409, api.CodeBlockWriter,
			"the writer lease epoch of block %q is stale", b.Name)
	}
	return b, nil
}

func (s *Server) heartbeatBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	var req api.BlockWriterRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if _, fault := s.writerBlock(r, project, id, req.Writer, req.Ticket, req.Epoch); fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	hb, err := s.blocks.Heartbeat(r.Context(), id, req.Writer, req.Ticket)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, hb)
}

func (s *Server) openBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	var req api.BlockWriterRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if _, fault := s.writerBlock(r, project, id, req.Writer, req.Ticket, req.Epoch); fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	open, err := s.blocks.Open(r.Context(), id, req.Writer, req.Ticket)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	out := api.BlockOpen{BlockLease: open.Lease}
	if open.Manifest != nil {
		if s.objects == nil {
			writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
				"the block repository is not configured")
			return
		}
		mURL, err := s.objects.PresignGet(open.Lease.Head, presignTTL)
		if err != nil {
			writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		out.Manifest = open.Manifest
		out.ManifestURL = mURL
		for _, o := range open.Objects {
			u, err := s.objects.PresignGet(o.Key, presignTTL)
			if err != nil {
				writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			o.URL = u
			out.Objects = append(out.Objects, o)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) stageBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	if s.objects == nil {
		writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
			"the block repository is not configured")
		return
	}
	var req api.BlockStageRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if len(req.Objects) > maxStaged {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "too many objects staged at once")
		return
	}
	if _, fault := s.writerBlock(r, project, id, req.Writer, req.Ticket, req.Epoch); fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	staged, err := s.blocks.Stage(r.Context(), id, req.Writer, req.Ticket, req.Objects)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	out := api.BlockStage{Uploads: make([]api.BlockUpload, 0, len(staged))}
	for _, o := range staged {
		if o.Kind == "pack" && o.Size > blockMultipartThreshold {
			partSize := blockMultipartPartSize
			if partSize <= 0 {
				partSize = 16 << 20
			}
			if count := (o.Size + partSize - 1) / partSize; count > 10000 {
				alignment := int64(1 << 20)
				needed := (o.Size + 10000 - 1) / 10000
				partSize = ((needed + alignment - 1) / alignment) * alignment
			}
			partCount := (o.Size + partSize - 1) / partSize
			uploadID, err := s.objects.CreateMultipartUpload(r.Context(), o.Key)
			if err != nil {
				writeError(r, w, http.StatusBadGateway, "object_store_error",
					fmt.Sprintf("could not start multipart upload for %q: %v", o.Key, err))
				return
			}
			if err := s.blocks.SetStagedMultipart(r.Context(), id, req.Ticket, o.Key, uploadID, partSize); err != nil {
				_ = s.objects.AbortMultipartUpload(r.Context(), o.Key, uploadID)
				writeFault(r, w, err)
				return
			}
			out.Uploads = append(out.Uploads, api.BlockUpload{
				Key: o.Key, Mode: "multipart", UploadID: uploadID, PartSize: partSize, PartCount: partCount,
			})
			continue
		}
		u, err := s.objects.PresignPut(o.Key, presignTTL)
		if err != nil {
			writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		out.Uploads = append(out.Uploads, api.BlockUpload{Key: o.Key, URL: u})
	}
	writeJSON(w, http.StatusOK, out)
}

func stagedObjectByKey(staged []blockstore.StagedObject, key string) (blockstore.StagedObject, bool) {
	for _, o := range staged {
		if o.Key == key {
			return o, true
		}
	}
	return blockstore.StagedObject{}, false
}

func (s *Server) partURLsBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	if s.objects == nil {
		writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
			"the block repository is not configured")
		return
	}
	var req api.BlockPartRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if _, fault := s.writerBlock(r, project, id, req.Writer, req.Ticket, req.Epoch); fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	staged, err := s.blocks.Staged(r.Context(), id, req.Ticket)
	if err != nil {
		writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	o, ok := stagedObjectByKey(staged, req.Key)
	if !ok {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest,
			fmt.Sprintf("object %q was not staged", req.Key))
		return
	}
	if o.Mode != "multipart" || o.UploadID == "" || o.PartSize <= 0 ||
		req.UploadID != o.UploadID || len(req.PartNumbers) == 0 || len(req.PartNumbers) > 10000 {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "invalid multipart part request")
		return
	}
	partCount := (o.Size + o.PartSize - 1) / o.PartSize
	out := api.BlockParts{Parts: make([]api.BlockPart, 0, len(req.PartNumbers))}
	seen := map[int32]bool{}
	for _, number := range req.PartNumbers {
		if number < 1 || int64(number) > partCount || seen[number] {
			writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "invalid or duplicate part number")
			return
		}
		seen[number] = true
		u, err := s.objects.PresignUploadPart(o.Key, o.UploadID, number, presignTTL)
		if err != nil {
			writeError(r, w, http.StatusBadGateway, "object_store_error", err.Error())
			return
		}
		out.Parts = append(out.Parts, api.BlockPart{PartNumber: number, URL: u})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) completeBlockUpload(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	if s.objects == nil {
		writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
			"the block repository is not configured")
		return
	}
	var req api.BlockCompleteRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if _, fault := s.writerBlock(r, project, id, req.Writer, req.Ticket, req.Epoch); fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	staged, err := s.blocks.Staged(r.Context(), id, req.Ticket)
	if err != nil {
		writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	o, ok := stagedObjectByKey(staged, req.Key)
	if !ok || o.Mode != "multipart" || o.UploadID == "" || req.UploadID != o.UploadID {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "invalid multipart upload")
		return
	}
	partCount := (o.Size + o.PartSize - 1) / o.PartSize
	if len(req.Parts) == 0 || int64(len(req.Parts)) != partCount || len(req.Parts) > 10000 {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "multipart upload is missing parts")
		return
	}
	parts := make([]blockstore.UploadedPart, 0, len(req.Parts))
	seen := map[int32]bool{}
	for _, p := range req.Parts {
		if p.PartNumber < 1 || int64(p.PartNumber) > partCount || seen[p.PartNumber] || strings.TrimSpace(p.ETag) == "" {
			writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "invalid multipart part")
			return
		}
		seen[p.PartNumber] = true
		parts = append(parts, blockstore.UploadedPart{PartNumber: p.PartNumber, ETag: p.ETag, ChecksumCRC32: p.ChecksumCRC32})
	}
	if err := s.objects.CompleteMultipartUpload(r.Context(), o.Key, o.UploadID, parts); err != nil {
		writeError(r, w, http.StatusBadGateway, "object_store_error",
			fmt.Sprintf("could not complete multipart upload: %v", err))
		return
	}
	size, err := s.objects.Head(r.Context(), o.Key)
	if err != nil {
		writeError(r, w, http.StatusBadGateway, "object_store_error",
			fmt.Sprintf("could not verify uploaded object %q: %v", o.Key, err))
		return
	}
	if size != o.Size {
		_ = s.objects.Delete(r.Context(), o.Key)
		writeError(r, w, http.StatusBadGateway, "object_store_error",
			fmt.Sprintf("uploaded object %q has size %d, expected %d", o.Key, size, o.Size))
		return
	}
	writeJSON(w, http.StatusOK, api.BlockComplete{Key: o.Key, Size: size})
}

func (s *Server) abortBlockUpload(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	if s.objects == nil {
		writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
			"the block repository is not configured")
		return
	}
	var req api.BlockAbortUploadRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if _, fault := s.writerBlock(r, project, id, req.Writer, req.Ticket, req.Epoch); fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	staged, err := s.blocks.Staged(r.Context(), id, req.Ticket)
	if err != nil {
		writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if o, ok := stagedObjectByKey(staged, req.Key); ok && o.UploadID == req.UploadID && req.UploadID != "" {
		_ = s.objects.AbortMultipartUpload(r.Context(), req.Key, req.UploadID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"aborted": true})
}

func (s *Server) commitBlock(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	if s.objects == nil {
		writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
			"the block repository is not configured")
		return
	}
	var req api.BlockCommitRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if _, fault := s.writerBlock(r, project, id, req.Writer, req.Ticket, req.Epoch); fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	staged, err := s.blocks.Staged(r.Context(), id, req.Ticket)
	if err != nil {
		writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	byKey := map[string]blockstore.StagedObject{}
	for _, o := range staged {
		byKey[o.Key] = o
	}
	manifestStaged, ok := byKey[req.ManifestKey]
	if !ok || manifestStaged.Kind != "manifest" {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest,
			fmt.Sprintf("the manifest %q was not staged", req.ManifestKey))
		return
	}
	if manifestStaged.Size != req.ManifestSize {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest,
			"the manifest size does not match what was staged")
		return
	}
	for _, o := range staged {
		size, err := s.objects.Head(r.Context(), o.Key)
		if err != nil {
			writeError(r, w, http.StatusBadGateway, "object_store_error",
				fmt.Sprintf("could not verify staged object %q: %v", o.Key, err))
			return
		}
		if size != o.Size {
			writeError(r, w, http.StatusBadGateway, "object_store_error",
				fmt.Sprintf("staged object %q has size %d, expected %d", o.Key, size, o.Size))
			return
		}
	}
	manifestRaw, err := s.objects.Get(r.Context(), req.ManifestKey)
	if err != nil {
		writeError(r, w, http.StatusBadGateway, "object_store_error",
			fmt.Sprintf("could not read the manifest: %v", err))
		return
	}
	if int64(len(manifestRaw)) != req.ManifestSize {
		writeError(r, w, http.StatusBadGateway, "object_store_error",
			fmt.Sprintf("the manifest has size %d, expected %d", len(manifestRaw), req.ManifestSize))
		return
	}
	lease, err := s.blocks.Commit(r.Context(), id, req.Writer, req.Ticket,
		req.ExpectedHead, req.ManifestKey, req.ManifestSize, manifestRaw, staged)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, lease)
}

func (s *Server) releaseBlock(w http.ResponseWriter, r *http.Request, id string) {
	s.clearBlockLease(w, r, id, false)
}

func (s *Server) failBlock(w http.ResponseWriter, r *http.Request, id string) {
	s.clearBlockLease(w, r, id, true)
}

func (s *Server) abortStagedMultiparts(ctx context.Context, id, ticket string) {
	if s.objects == nil || ticket == "" {
		return
	}
	staged, err := s.blocks.Staged(ctx, id, ticket)
	if err != nil {
		return
	}
	for _, o := range staged {
		if o.Mode == "multipart" && o.UploadID != "" {
			_ = s.objects.AbortMultipartUpload(ctx, o.Key, o.UploadID)
		}
	}
}

func (s *Server) clearBlockLease(w http.ResponseWriter, r *http.Request, id string, fail bool) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	var req api.BlockWriterRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if _, fault := s.writerBlock(r, project, id, req.Writer, req.Ticket, req.Epoch); fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	s.abortStagedMultiparts(r.Context(), id, req.Ticket)
	var err error
	if fail {
		err = s.blocks.Fail(r.Context(), id, req.Writer, req.Ticket, req.Reason)
	} else {
		err = s.blocks.Release(r.Context(), id, req.Writer, req.Ticket)
	}
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if fail {
		writeJSON(w, http.StatusOK, map[string]any{"failed": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"released": true})
}

// claimBlockForBox claims the root block bound to a box, if any.
func (s *Server) claimBlockForBox(boxID string) (blockstore.Block, string, error) {
	return s.blocks.ClaimForBox(context.Background(), boxID, boxWriter(boxID))
}

func boxWriter(boxID string) string { return "box:" + boxID }

func blockStartMessage(b blockstore.Block, ticket string) *node.BlockStart {
	if b.ID == "" {
		return nil
	}
	return &node.BlockStart{
		ID:     b.ID,
		Name:   b.Name,
		FS:     b.FS,
		Size:   b.SizeBytes,
		Empty:  b.HeadManifestKey == "",
		Writer: boxWriter(b.BoxID),
		Ticket: ticket,
	}
}

// releaseBoxBlock releases a lease held by a box writer.
func (s *Server) releaseBoxBlock(boxID string) {
	if s.blocks != nil {
		_ = s.blocks.ReleaseBox(context.Background(), boxID)
	}
}

// blockSweeperTick is how often expired leases are looked at.
const blockSweeperTick = 5 * time.Second

// blockObjectGrace is the minimum age of an object before the sweeper may
// mark it as garbage. It is a variable so tests can shorten it without adding
// a command-line knob.
var blockObjectGrace = time.Hour

// blockGCLockName is the database advisory lock that keeps only one GC sweep
// running across all API instances.
const blockGCLockName = "tnt:block-gc-scan"

func (s *Server) runBlockSweeper(ctx context.Context) {
	ticker := time.NewTicker(blockSweeperTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sweepBlocks(ctx)
			// A sweep can outlast the ticker interval. Drop a tick that
			// arrived while it was running instead of immediately starting
			// another GC pass.
			select {
			case <-ticker.C:
			default:
			}
		}
	}
}

func (s *Server) sweepBlocks(ctx context.Context) {
	if !s.blockGCMu.TryLock() {
		return
	}
	defer s.blockGCMu.Unlock()
	if s.blocks == nil {
		return
	}
	gcLock, locked, err := s.blocks.AcquireGCLock(ctx, blockGCLockName, 1)
	if err != nil {
		s.hub.logf("could not acquire the block GC lock: %v", err)
		return
	}
	if !locked {
		return
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := gcLock.Release(releaseCtx); err != nil {
			s.hub.logf("could not release the block GC lock: %v", err)
		}
	}()
	now := time.Now()
	cutoff := now.Add(-blockObjectGrace)
	pendingMultipart, _ := s.blocks.MultipartUploads(ctx)
	expired, err := s.blocks.SweepExpired(ctx, now)
	if err != nil {
		s.hub.logf("could not sweep expired block leases: %v", err)
		return
	}
	if expired > 0 {
		s.hub.logf("released %d expired block lease(s)", expired)
	}
	if readers, err := s.blocks.SweepExpiredReaders(ctx, now); err != nil {
		s.hub.logf("could not sweep expired block readers: %v", err)
	} else if readers > 0 {
		s.hub.logf("released %d expired block reader(s)", readers)
	}
	if s.objects != nil {
		for _, u := range pendingMultipart {
			staged, err := s.blocks.Staged(ctx, u.BlockID, u.Ticket)
			if err != nil {
				continue
			}
			if _, ok := stagedObjectByKey(staged, u.Key); !ok {
				_ = s.objects.AbortMultipartUpload(ctx, u.Key, u.UploadID)
			}
		}
	}
	if s.objects == nil {
		return
	}
	if s.blockGCListedAt.IsZero() || now.Sub(s.blockGCListedAt) >= blockGCListInterval {
		live, liveErr := s.buildLiveKeyFilter(ctx)
		if liveErr != nil {
			s.hub.logf("could not collect live block objects: %v", liveErr)
			return
		}
		err := s.objects.Walk(ctx, blockPrefix, func(objects []blockstore.ListedObject) error {
			liveKeys := make([]string, 0, len(objects))
			garbageKeys := make([]string, 0, len(objects))
			for _, object := range objects {
				if live.Test(object.Key) {
					liveKeys = append(liveKeys, object.Key)
					continue
				}
				if !object.LastModified.After(cutoff) {
					garbageKeys = append(garbageKeys, object.Key)
				}
			}
			return s.blocks.RecordGCBatch(ctx, liveKeys, garbageKeys, now)
		})
		if err != nil {
			s.hub.logf("could not scan block objects: %v", err)
		} else if err := s.blocks.FinishGCScan(ctx, now); err != nil {
			s.hub.logf("could not finish block GC scan: %v", err)
		} else {
			s.blockGCListedAt = now
		}
	}
	due, err := s.blocks.ClaimGCDue(ctx, now, blockGCDeleteLimit)
	if err != nil {
		s.hub.logf("could not claim block garbage: %v", err)
	} else {
		for _, o := range due {
			err := s.objects.Delete(ctx, o.Key)
			if err != nil && blockstore.IsObjectNotFound(err) {
				err = nil
			}
			if err != nil {
				s.hub.logf("could not delete unreferenced block object %s: %v", o.Key, err)
				_ = s.blocks.FinishGCDelete(ctx, o.Key, false, now)
				continue
			}
			if err := s.blocks.FinishGCDelete(ctx, o.Key, true, now); err != nil {
				s.hub.logf("could not settle block object %s: %v", o.Key, err)
			}
		}
	}
}

// decodeOptional is io.ReadAll with a sanity cap for handlers that need
// raw bytes.
func decodeOptional(r *http.Request) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r.Body, maxBody+1))
}
