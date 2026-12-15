package blockwriter

// ImportResult is what an import produced.
type ImportResult struct {
	// Size is the block's virtual disk size in bytes.
	Size int64 `json:"size"`
	// ArchiveBytes is the imported tar archive size in bytes.
	ArchiveBytes int64 `json:"archive_bytes"`
}
