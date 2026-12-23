package blockstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockmanifest"

	"github.com/go-sql-driver/mysql"
)

// LeaseTTL is how long a writer lease lasts without a heartbeat.
const LeaseTTL = 60 * time.Second

// Package variables so tests can exercise the limits with small manifests.
var (
	maxManifestExtents = 4 << 20
	maxManifestBytes   = 64 << 20
)

// ManifestReader fetches a manifest object from the block repository.
type ManifestReader interface {
	Get(ctx context.Context, key string) ([]byte, error)
}

// MySQL is the MySQL/TiDB implementation of Metadata.
type MySQL struct {
	db                  *sql.DB
	manifests           ManifestReader
	maxBlocksPerProject int
	maxBlockSizeBytes   int64
}

// SetQuotas limits what one ordinary project may hold. Zero means no
// limit; the system project is exempt.
func (s *MySQL) SetQuotas(maxBlocksPerProject int, maxBlockSizeBytes int64) {
	s.maxBlocksPerProject = maxBlocksPerProject
	s.maxBlockSizeBytes = maxBlockSizeBytes
}

// projectIsSystemTx reports whether the project is the platform's own.
func projectIsSystemTx(tx *sql.Tx, projectID string) (bool, error) {
	var system int
	err := tx.QueryRow("SELECT `system` FROM projects WHERE id = ?", projectID).Scan(&system)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the project %s: %w", projectID, err)
	}
	return system != 0, nil
}

// checkBlockSize rejects a block larger than the configured limit.
func (s *MySQL) checkBlockSize(system bool, name string, sizeBytes int64) error {
	if system || s.maxBlockSizeBytes <= 0 || sizeBytes <= s.maxBlockSizeBytes {
		return nil
	}
	return api.NewFault(403, api.CodeBlockSizeExceeded,
		"block %q would be %s, above the server limit of %s",
		name, api.FormatBlockSize(sizeBytes), api.FormatBlockSize(s.maxBlockSizeBytes))
}

// checkBlockQuotaTx rejects a new block when the project is already at
// its block count limit.
func (s *MySQL) checkBlockQuotaTx(tx *sql.Tx, projectID string, system bool) error {
	if system || s.maxBlocksPerProject <= 0 {
		return nil
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM blocks WHERE project_id = ?`, projectID).Scan(&n); err != nil {
		return fmt.Errorf("count the blocks of project %s: %w", projectID, err)
	}
	if n >= s.maxBlocksPerProject {
		return api.NewFault(403, api.CodeBlockQuotaExceeded,
			"the project already holds the most blocks it allows (%d)", s.maxBlocksPerProject)
	}
	return nil
}

// SetManifestReader configures where manifest objects are read from.
func (s *MySQL) SetManifestReader(reader ManifestReader) {
	s.manifests = reader
}

// Open opens the block metadata tables in the database named by dsn.
func Open(dsn string) (*MySQL, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("open block metadata: %w", err)
	}
	cfg.MultiStatements = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, fmt.Errorf("open block metadata: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open block metadata: %w", err)
	}
	return &MySQL{db: db}, nil
}

// Close closes the database.
func (s *MySQL) Close() error { return s.db.Close() }

// DB exposes the database for tests.
func (s *MySQL) DB() *sql.DB { return s.db }

const blockColumns = `bl.id, bl.name, bl.project_id, bl.size_bytes, bl.fs, bl.public,
	COALESCE(bl.parent_id, ''), COALESCE(bl.box_id, ''), COALESCE(bx.name, ''),
	bl.state, bl.head_manifest_key, bl.writer_id, bl.ticket,
	COALESCE(bl.lease_expires_at, ''), bl.lease_epoch, bl.failed_writer_id,
	COALESCE(bl.failed_at, ''), bl.failed_reason, bl.created_at`

const blockFrom = ` FROM blocks bl LEFT JOIN boxes bx ON bx.id = bl.box_id`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanBlock(row rowScanner) (Block, error) {
	var b Block
	var public int
	err := row.Scan(&b.ID, &b.Name, &b.ProjectID, &b.SizeBytes, &b.FS, &public,
		&b.ParentID, &b.BoxID, &b.BoxName, &b.State,
		&b.HeadManifestKey, &b.WriterID, &b.Ticket, &b.LeaseExpiresAt,
		&b.LeaseEpoch, &b.FailedWriterID, &b.FailedAt,
		&b.FailedReason, &b.CreatedAt)
	if err != nil {
		return Block{}, err
	}
	b.Public = public != 0
	return b, nil
}

func getBlockTx(tx *sql.Tx, id string) (Block, error) {
	row := tx.QueryRow(`SELECT `+blockColumns+blockFrom+` WHERE bl.id = ?`, id)
	b, err := scanBlock(row)
	if err == sql.ErrNoRows {
		return Block{}, api.NewFault(404, api.CodeBlockNotFound, "block %q does not exist", id)
	}
	if err != nil {
		return Block{}, fmt.Errorf("read the block %s: %w", id, err)
	}
	return b, nil
}

func randomToken(prefix string, n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (s *MySQL) expireTx(tx *sql.Tx, now time.Time) error {
	rows, err := tx.Query(`SELECT id, ticket, COALESCE(lease_expires_at,'') FROM blocks
		WHERE writer_id != '' AND lease_expires_at IS NOT NULL AND lease_expires_at != ''`)
	if err != nil {
		return err
	}
	type leased struct{ id, ticket, expires string }
	list := []leased{}
	for rows.Next() {
		var l leased
		if err := rows.Scan(&l.id, &l.ticket, &l.expires); err != nil {
			rows.Close()
			return err
		}
		list = append(list, l)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(list) == 0 {
		return nil
	}
	cutoff := stamp(now)
	for _, l := range list {
		if l.expires == "" || l.expires > cutoff {
			continue
		}
		if _, err := tx.Exec(`UPDATE blocks SET state = ?, failed_writer_id = writer_id,
			writer_id = '', ticket = '', lease_expires_at = NULL,
			lease_epoch = lease_epoch + 1,
			failed_at = ?, failed_reason = 'lease expired'
			WHERE id = ? AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?`,
			api.BlockStateDetached, cutoff, l.id, cutoff); err != nil {
			return err
		}
		if l.ticket != "" {
			if _, err := tx.Exec(`DELETE FROM block_staged WHERE ticket = ?`, l.ticket); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *MySQL) ListVisible(ctx context.Context, projectID string) ([]Block, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+blockColumns+blockFrom+`
		WHERE bl.project_id = ? OR bl.public = 1 ORDER BY bl.name, bl.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list blocks: %w", err)
	}
	defer rows.Close()
	blocks := []Block{}
	for rows.Next() {
		b, err := scanBlock(rows)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, b)
	}
	return blocks, rows.Err()
}

func (s *MySQL) Get(ctx context.Context, id string) (Block, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+blockColumns+blockFrom+` WHERE bl.id = ?`, id)
	b, err := scanBlock(row)
	if err == sql.ErrNoRows {
		return Block{}, api.NewFault(404, api.CodeBlockNotFound, "block %q does not exist", id)
	}
	return b, err
}

func (s *MySQL) Create(ctx context.Context, projectID, name string, sizeBytes int64, fs string) (Block, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Block{}, api.NewFault(400, api.CodeBadRequest, "the block name is required")
	}
	if sizeBytes <= 0 {
		sizeBytes = api.DefaultBlockSize
	}
	if !api.ValidBlockFS(fs) {
		return Block{}, api.NewFault(400, api.CodeBadRequest, "unsupported filesystem %q", fs)
	}
	id, err := randomToken("blk_", 6)
	if err != nil {
		return Block{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Block{}, err
	}
	defer tx.Rollback()
	system, err := projectIsSystemTx(tx, projectID)
	if err != nil {
		return Block{}, err
	}
	if err := s.checkBlockSize(system, name, sizeBytes); err != nil {
		return Block{}, err
	}
	if err := s.checkBlockQuotaTx(tx, projectID, system); err != nil {
		return Block{}, err
	}
	now := stamp(time.Now())
	_, err = tx.ExecContext(ctx, `INSERT INTO blocks
		(id, name, project_id, size_bytes, fs, public, parent_id, box_id, state,
		 head_manifest_key, writer_id, ticket, lease_expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, 0, NULL, NULL, ?, '', '', '', NULL, ?)`,
		id, name, projectID, sizeBytes, fs, api.BlockStateDetached, now)
	if err != nil {
		return Block{}, fmt.Errorf("create block: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Block{}, err
	}
	return s.Get(ctx, id)
}

func (s *MySQL) Delete(ctx context.Context, projectID string, system bool, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.expireTx(tx, time.Now()); err != nil {
		return err
	}
	b, err := getBlockTx(tx, id)
	if err != nil {
		return err
	}
	if b.ProjectID != projectID {
		if b.Public {
			return api.NewFault(403, api.CodeSystemRequired,
				"only the system project can delete the block %q", b.Name)
		}
		return api.NewFault(404, api.CodeBlockNotFound, "block %q does not exist", id)
	}
	if b.Public && !system {
		return api.NewFault(403, api.CodeSystemRequired,
			"only the system project can delete the block %q", b.Name)
	}
	if b.BoxID != "" {
		boxName := b.BoxName
		if boxName == "" {
			boxName = b.BoxID
		}
		return api.NewFault(409, api.CodeBlockConflict,
			"block %q is bound to box %s", b.Name, boxName)
	}
	if b.State == api.BlockStateAttached || b.WriterID != "" {
		return api.NewFault(409, api.CodeBlockConflict, "block %q is attached", b.Name)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE block_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM blocks WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *MySQL) SetPublic(ctx context.Context, projectID string, system bool, id string, public bool) (Block, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Block{}, err
	}
	defer tx.Rollback()
	b, err := getBlockTx(tx, id)
	if err != nil {
		return Block{}, err
	}
	if !system {
		return Block{}, api.NewFault(403, api.CodeSystemRequired,
			"only the system project can make one of its blocks public")
	}
	if b.ProjectID != projectID {
		return Block{}, api.NewFault(403, api.CodeSystemRequired,
			"only the system project that owns the block can make it public")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET public = ? WHERE id = ?`, boolInt(public), id); err != nil {
		return Block{}, err
	}
	if err := tx.Commit(); err != nil {
		return Block{}, err
	}
	return s.Get(ctx, id)
}

// Resize grows a detached block to sizeBytes and points its head at newHead.
// The caller writes newHead before calling Resize; if Resize fails, the
// unreferenced manifest object is left for GC.
func (s *MySQL) Resize(ctx context.Context, projectID, id string, sizeBytes int64, expectedHead, newHead string) (Block, error) {
	if sizeBytes <= 0 || sizeBytes%api.BlockExtentSize != 0 || sizeBytes > api.MaxBlockSize {
		return Block{}, api.NewFault(400, api.CodeBadRequest, "invalid block size %d", sizeBytes)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Block{}, err
	}
	defer tx.Rollback()
	now := time.Now()
	if err := s.expireTx(tx, now); err != nil {
		return Block{}, err
	}
	b, err := getBlockTx(tx, id)
	if err != nil {
		return Block{}, err
	}
	if b.ProjectID != projectID {
		if b.Public {
			return Block{}, api.NewFault(403, api.CodeBlockPublic,
				"public block %q can only be forked", b.Name)
		}
		return Block{}, api.NewFault(404, api.CodeBlockNotFound, "block %q does not exist", id)
	}
	if b.State == api.BlockStateAttached || b.WriterID != "" {
		return Block{}, api.NewFault(409, api.CodeBlockConflict, "block %q is attached", b.Name)
	}
	if sizeBytes < b.SizeBytes {
		return Block{}, api.NewFault(400, api.CodeBadRequest,
			"block %q cannot shrink from %s to %s; blocks can only grow",
			b.Name, api.FormatBlockSize(b.SizeBytes), api.FormatBlockSize(sizeBytes))
	}
	system, err := projectIsSystemTx(tx, projectID)
	if err != nil {
		return Block{}, err
	}
	if err := s.checkBlockSize(system, b.Name, sizeBytes); err != nil {
		return Block{}, err
	}
	if b.HeadManifestKey != expectedHead {
		return Block{}, api.NewFault(409, api.CodeBlockConflict,
			"the head of block %q changed while it was being resized", b.Name)
	}
	if sizeBytes == b.SizeBytes && newHead == b.HeadManifestKey {
		if err := tx.Commit(); err != nil {
			return Block{}, err
		}
		return s.Get(ctx, id)
	}
	if b.HeadManifestKey != "" && newHead == "" {
		return Block{}, fmt.Errorf("resize block %s: the new head manifest is required", b.Name)
	}
	res, err := tx.ExecContext(ctx, `UPDATE blocks SET size_bytes = ?, head_manifest_key = ?
		WHERE id = ? AND state = ? AND writer_id = '' AND head_manifest_key = ?`,
		sizeBytes, newHead, id, api.BlockStateDetached, expectedHead)
	if err != nil {
		return Block{}, fmt.Errorf("resize block %s: %w", b.Name, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Block{}, api.NewFault(409, api.CodeBlockConflict,
			"the block %q changed while it was being resized", b.Name)
	}
	if err := tx.Commit(); err != nil {
		return Block{}, err
	}
	return s.Get(ctx, id)
}

func (s *MySQL) Fork(ctx context.Context, projectID, parentID, name string) (Block, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Block{}, api.NewFault(400, api.CodeBadRequest, "the block name is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Block{}, err
	}
	defer tx.Rollback()
	parent, err := getBlockTx(tx, parentID)
	if err != nil {
		return Block{}, err
	}
	if parent.ProjectID != projectID && !parent.Public {
		return Block{}, api.NewFault(404, api.CodeBlockNotFound, "block %q does not exist", parentID)
	}
	system, err := projectIsSystemTx(tx, projectID)
	if err != nil {
		return Block{}, err
	}
	if err := s.checkBlockSize(system, name, parent.SizeBytes); err != nil {
		return Block{}, err
	}
	if err := s.checkBlockQuotaTx(tx, projectID, system); err != nil {
		return Block{}, err
	}
	id, err := randomToken("blk_", 6)
	if err != nil {
		return Block{}, err
	}
	now := stamp(time.Now())
	_, err = tx.ExecContext(ctx, `INSERT INTO blocks
		(id, name, project_id, size_bytes, fs, public, parent_id, box_id, state,
		 head_manifest_key, writer_id, ticket, lease_expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, 0, ?, NULL, ?, ?, '', '', NULL, ?)`,
		id, name, projectID, parent.SizeBytes, parent.FS, parent.ID,
		api.BlockStateDetached, parent.HeadManifestKey, now)
	if err != nil {
		return Block{}, fmt.Errorf("fork block: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Block{}, err
	}
	return s.Get(ctx, id)
}

func (s *MySQL) PublicByName(ctx context.Context, name string) ([]Block, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+blockColumns+blockFrom+`
		WHERE bl.public = 1 AND bl.name = ? ORDER BY bl.created_at, bl.id`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	blocks := []Block{}
	for rows.Next() {
		b, err := scanBlock(rows)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, b)
	}
	return blocks, rows.Err()
}

func (s *MySQL) Bind(ctx context.Context, blockID, boxID string) (Block, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Block{}, err
	}
	defer tx.Rollback()
	b, err := getBlockTx(tx, blockID)
	if err != nil {
		return Block{}, err
	}
	if b.BoxID != "" && b.BoxID != boxID {
		boxName := b.BoxName
		if boxName == "" {
			boxName = b.BoxID
		}
		return Block{}, api.NewFault(409, api.CodeBlockConflict,
			"block %q is bound to box %s", b.Name, boxName)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET box_id = ? WHERE id = ? AND (box_id IS NULL OR box_id = '' OR box_id = ?)`, boxID, blockID, boxID); err != nil {
		return Block{}, err
	}
	if err := tx.Commit(); err != nil {
		return Block{}, err
	}
	return s.Get(ctx, blockID)
}

func (s *MySQL) UnbindBox(ctx context.Context, boxID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	writer := "box:" + boxID
	var ticket string
	err = tx.QueryRowContext(ctx, `SELECT ticket FROM blocks WHERE box_id = ? AND writer_id = ? LIMIT 1`, boxID, writer).Scan(&ticket)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if ticket != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE ticket = ?`, ticket); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET box_id = NULL,
		state = CASE WHEN writer_id = ? THEN ? ELSE state END,
		ticket = CASE WHEN writer_id = ? THEN '' ELSE ticket END,
		lease_expires_at = CASE WHEN writer_id = ? THEN NULL ELSE lease_expires_at END,
		lease_epoch = CASE WHEN writer_id = ? THEN lease_epoch + 1 ELSE lease_epoch END,
		writer_id = CASE WHEN writer_id = ? THEN '' ELSE writer_id END
		WHERE box_id = ? OR writer_id = ?`, writer, api.BlockStateDetached, writer, writer, writer, writer, boxID, writer); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *MySQL) BlockForBox(ctx context.Context, boxID string) (Block, bool, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+blockColumns+blockFrom+` WHERE bl.box_id = ? LIMIT 1`, boxID)
	b, err := scanBlock(row)
	if err == sql.ErrNoRows {
		return Block{}, false, nil
	}
	if err != nil {
		return Block{}, false, err
	}
	return b, true, nil
}

func checkLease(b Block, writer, ticket string, now time.Time) error {
	if b.WriterID == "" || b.Ticket == "" {
		return api.NewFault(409, api.CodeBlockWriter, "the block %q has no writer", b.Name)
	}
	if b.WriterID != writer || b.Ticket != ticket {
		return api.NewFault(409, api.CodeBlockWriter, "the writer does not hold the block %q", b.Name)
	}
	if b.LeaseExpiresAt != "" && b.LeaseExpiresAt <= stamp(now) {
		return api.NewFault(409, api.CodeBlockWriter, "the writer lease of the block %q has expired", b.Name)
	}
	return nil
}

func leaseOf(b Block) api.BlockLease {
	access := api.BlockAccessOwner
	if b.Public {
		access = api.BlockAccessPublic
	}
	return api.BlockLease{
		Block: api.Block{
			ID: b.ID, Name: b.Name, Size: api.FormatBlockSize(b.SizeBytes),
			FS: b.FS, State: b.State, Access: access, Parent: b.ParentID,
			Box: b.BoxName, CreatedAt: b.CreatedAt,
		},
		Writer: b.WriterID, Ticket: b.Ticket, LeaseExpiresAt: b.LeaseExpiresAt,
		Epoch: b.LeaseEpoch, Head: b.HeadManifestKey,
	}
}

func (s *MySQL) Claim(ctx context.Context, projectID string, id, writer string) (api.BlockLease, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return api.BlockLease{}, err
	}
	defer tx.Rollback()
	now := time.Now()
	if err := s.expireTx(tx, now); err != nil {
		return api.BlockLease{}, err
	}
	b, err := getBlockTx(tx, id)
	if err != nil {
		return api.BlockLease{}, err
	}
	if b.ProjectID != projectID {
		if b.Public {
			return api.BlockLease{}, api.NewFault(403, api.CodeBlockPublic,
				"public block %q can only be forked", b.Name)
		}
		return api.BlockLease{}, api.NewFault(404, api.CodeBlockNotFound, "block %q does not exist", id)
	}
	if b.State == api.BlockStateAttached || b.WriterID != "" {
		return api.BlockLease{}, api.NewFault(409, api.CodeBlockConflict,
			"block %q is attached", b.Name)
	}
	if strings.TrimSpace(writer) == "" {
		writer, err = randomToken("client_", 6)
		if err != nil {
			return api.BlockLease{}, err
		}
	}
	ticket, err := randomToken("tkt_", 8)
	if err != nil {
		return api.BlockLease{}, err
	}
	expires := stamp(now.Add(LeaseTTL))
	if _, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE block_id = ?`, id); err != nil {
		return api.BlockLease{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET state = ?, writer_id = ?, ticket = ?, lease_expires_at = ?,
		lease_epoch = lease_epoch + 1, failed_writer_id = '', failed_at = NULL, failed_reason = ''
		WHERE id = ?`,
		api.BlockStateAttached, writer, ticket, expires, id); err != nil {
		return api.BlockLease{}, err
	}
	if err := tx.Commit(); err != nil {
		return api.BlockLease{}, err
	}
	updated, err := s.Get(ctx, id)
	if err != nil {
		return api.BlockLease{}, err
	}
	return leaseOf(updated), nil
}

func (s *MySQL) ClaimForBox(ctx context.Context, boxID, writer string) (Block, string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Block{}, "", err
	}
	defer tx.Rollback()
	now := time.Now()
	if err := s.expireTx(tx, now); err != nil {
		return Block{}, "", err
	}
	row := tx.QueryRow(`SELECT `+blockColumns+blockFrom+` WHERE bl.box_id = ? LIMIT 1`, boxID)
	b, err := scanBlock(row)
	if err == sql.ErrNoRows {
		return Block{}, "", nil
	}
	if err != nil {
		return Block{}, "", err
	}
	if b.State == api.BlockStateAttached || b.WriterID != "" {
		return Block{}, "", api.NewFault(409, api.CodeBlockConflict,
			"block %q is attached", b.Name)
	}
	ticket, err := randomToken("tkt_", 8)
	if err != nil {
		return Block{}, "", err
	}
	expires := stamp(now.Add(LeaseTTL))
	if _, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE block_id = ?`, b.ID); err != nil {
		return Block{}, "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET state = ?, writer_id = ?, ticket = ?, lease_expires_at = ?,
		lease_epoch = lease_epoch + 1, failed_writer_id = '', failed_at = NULL, failed_reason = ''
		WHERE id = ?`,
		api.BlockStateAttached, writer, ticket, expires, b.ID); err != nil {
		return Block{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return Block{}, "", err
	}
	updated, err := s.Get(ctx, b.ID)
	if err != nil {
		return Block{}, "", err
	}
	return updated, ticket, nil
}

func (s *MySQL) ReleaseBox(ctx context.Context, boxID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	writer := "box:" + boxID
	var id, ticket string
	err = tx.QueryRowContext(ctx, `SELECT id, ticket FROM blocks WHERE writer_id = ? LIMIT 1`, writer).Scan(&id, &ticket)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if ticket != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE ticket = ?`, ticket); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET state = ?, writer_id = '', ticket = '', lease_expires_at = NULL,
		lease_epoch = lease_epoch + 1 WHERE id = ?`,
		api.BlockStateDetached, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *MySQL) Open(ctx context.Context, id, writer, ticket string) (Opened, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Opened{}, err
	}
	defer tx.Rollback()
	now := time.Now()
	if err := s.expireTx(tx, now); err != nil {
		return Opened{}, err
	}
	b, err := getBlockTx(tx, id)
	if err != nil {
		return Opened{}, err
	}
	if err := checkLease(b, writer, ticket, now); err != nil {
		return Opened{}, err
	}
	opened := Opened{Lease: leaseOf(b)}
	if b.HeadManifestKey == "" {
		return opened, tx.Commit()
	}
	raw, size, err := s.loadManifestRawTx(ctx, tx, b.HeadManifestKey)
	if err != nil {
		return Opened{}, fmt.Errorf("read the head manifest of block %s: %w", b.Name, err)
	}
	m, err := blockmanifest.Decode(raw)
	if err != nil {
		return Opened{}, fmt.Errorf("parse the head manifest of block %s: %w", b.Name, err)
	}
	opened.Manifest = m
	opened.Raw = raw
	opened.Size = size
	opened.Objects = manifestObjects(m)
	return opened, tx.Commit()
}

func (s *MySQL) Heartbeat(ctx context.Context, id, writer, ticket string) (api.BlockHeartbeat, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return api.BlockHeartbeat{}, err
	}
	defer tx.Rollback()
	now := time.Now()
	if err := s.expireTx(tx, now); err != nil {
		return api.BlockHeartbeat{}, err
	}
	b, err := getBlockTx(tx, id)
	if err != nil {
		return api.BlockHeartbeat{}, err
	}
	if err := checkLease(b, writer, ticket, now); err != nil {
		return api.BlockHeartbeat{}, err
	}
	expires := stamp(now.Add(LeaseTTL))
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET lease_expires_at = ? WHERE id = ?`, expires, id); err != nil {
		return api.BlockHeartbeat{}, err
	}
	if err := tx.Commit(); err != nil {
		return api.BlockHeartbeat{}, err
	}
	return api.BlockHeartbeat{LeaseExpiresAt: expires}, nil
}

func validObjectKey(b Block, ticket, key string) bool {
	prefix := "blocks/" + ticket + "/"
	return strings.HasPrefix(key, prefix) && len(key) > len(prefix) && !strings.Contains(key, "..")
}

func (s *MySQL) Stage(ctx context.Context, id, writer, ticket string, objects []api.BlockObject) ([]StagedObject, error) {
	if len(objects) == 0 {
		return nil, api.NewFault(400, api.CodeBadRequest, "no objects staged")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now()
	if err := s.expireTx(tx, now); err != nil {
		return nil, err
	}
	b, err := getBlockTx(tx, id)
	if err != nil {
		return nil, err
	}
	if err := checkLease(b, writer, ticket, now); err != nil {
		return nil, err
	}
	out := make([]StagedObject, 0, len(objects))
	seen := map[string]bool{}
	for _, o := range objects {
		if o.Key == "" || seen[o.Key] || !validObjectKey(b, ticket, o.Key) {
			return nil, api.NewFault(400, api.CodeBadRequest,
				"object %q is not in the ticket's namespace", o.Key)
		}
		if o.Size < 0 {
			return nil, api.NewFault(400, api.CodeBadRequest, "object %q has a negative size", o.Key)
		}
		seen[o.Key] = true
		kind := "pack"
		if strings.HasSuffix(o.Key, ".manifest") {
			kind = "manifest"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO block_staged
			(block_id, ticket, object_key, size, kind, mode, upload_id, part_size, created_at)
			VALUES (?, ?, ?, ?, ?, 'single', '', 0, ?)
			ON DUPLICATE KEY UPDATE
			size = VALUES(size), kind = VALUES(kind),
			mode = 'single', upload_id = '', part_size = 0, created_at = VALUES(created_at)`,
			id, ticket, o.Key, o.Size, kind, stamp(now)); err != nil {
			return nil, err
		}
		out = append(out, StagedObject{Key: o.Key, Size: o.Size, Kind: kind, Mode: "single"})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *MySQL) Staged(ctx context.Context, id, ticket string) ([]StagedObject, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT object_key, size, kind, mode, upload_id, part_size
		FROM block_staged WHERE block_id = ? AND ticket = ? ORDER BY object_key`, id, ticket)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanStaged(rows)
}

func stagedTx(ctx context.Context, tx *sql.Tx, id, ticket string) ([]StagedObject, error) {
	rows, err := tx.QueryContext(ctx, `SELECT object_key, size, kind, mode, upload_id, part_size
		FROM block_staged WHERE block_id = ? AND ticket = ? ORDER BY object_key`, id, ticket)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanStaged(rows)
}

func scanStaged(rows *sql.Rows) ([]StagedObject, error) {
	out := []StagedObject{}
	for rows.Next() {
		var o StagedObject
		if err := rows.Scan(&o.Key, &o.Size, &o.Kind, &o.Mode, &o.UploadID, &o.PartSize); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SetStagedMultipart records the S3 multipart upload assigned to a staged
// object.
func (s *MySQL) SetStagedMultipart(ctx context.Context, id, ticket, key, uploadID string, partSize int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE block_staged SET mode = 'multipart', upload_id = ?, part_size = ?
		WHERE block_id = ? AND ticket = ? AND object_key = ?`, uploadID, partSize, id, ticket, key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return api.NewFault(404, api.CodeBlockNotFound, "the staged object %q no longer exists", key)
	}
	return nil
}

// MultipartUploads lists every in-flight multipart upload recorded in the
// staging table.
func (s *MySQL) MultipartUploads(ctx context.Context) ([]MultipartUpload, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT block_id, ticket, object_key, upload_id, part_size
		FROM block_staged WHERE mode = 'multipart' AND upload_id != '' ORDER BY block_id, ticket, object_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MultipartUpload{}
	for rows.Next() {
		var u MultipartUpload
		if err := rows.Scan(&u.BlockID, &u.Ticket, &u.Key, &u.UploadID, &u.PartSize); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *MySQL) Commit(ctx context.Context, id, writer, ticket, expectedHead string, manifestKey string, manifestSize int64, manifestRaw []byte, objects []StagedObject) (api.BlockLease, error) {
	if len(manifestRaw) > maxManifestBytes {
		return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest,
			"the manifest is too large: %d bytes", len(manifestRaw))
	}
	m, err := blockmanifest.Decode(manifestRaw)
	if err != nil {
		return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest,
			"the manifest is not a valid protobuf manifest: %v", err)
	}
	if len(m.Extents) > maxManifestExtents {
		return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest,
			"the manifest is too large: %d extents", len(m.Extents))
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return api.BlockLease{}, err
	}
	defer tx.Rollback()
	now := time.Now()
	if err := s.expireTx(tx, now); err != nil {
		return api.BlockLease{}, err
	}
	b, err := getBlockTx(tx, id)
	if err != nil {
		return api.BlockLease{}, err
	}
	if err := checkLease(b, writer, ticket, now); err != nil {
		return api.BlockLease{}, err
	}
	// A commit whose reply was lost can be retried by the same ticket. The
	// manifest key is unique to one checkpoint, so finding it as the head
	// proves this exact commit already happened.
	if manifestKey != "" && b.HeadManifestKey == manifestKey && b.WriterID == writer && b.Ticket == ticket {
		expires := stamp(now.Add(LeaseTTL))
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET lease_expires_at = ? WHERE id = ?`, expires, id); err != nil {
			return api.BlockLease{}, err
		}
		if err := tx.Commit(); err != nil {
			return api.BlockLease{}, err
		}
		updated, err := s.Get(ctx, id)
		if err != nil {
			return api.BlockLease{}, err
		}
		return leaseOf(updated), nil
	}
	if b.HeadManifestKey != expectedHead {
		return api.BlockLease{}, api.NewFault(409, api.CodeBlockConflict,
			"the head of block %q changed while the checkpoint was being published", b.Name)
	}
	staged, err := stagedTx(ctx, tx, id, ticket)
	if err != nil {
		return api.BlockLease{}, err
	}
	stagedByKey := map[string]StagedObject{}
	for _, o := range staged {
		stagedByKey[o.Key] = o
	}
	// Packs already published under the current head keep their old
	// ticket's object keys: a new writer's ticket only names the newly
	// staged objects, not the lineage's whole history.
	publishedPacks := map[string]StagedObject{}
	if b.HeadManifestKey != "" {
		raw, _, err := s.loadManifestRawTx(ctx, tx, b.HeadManifestKey)
		if err != nil {
			return api.BlockLease{}, fmt.Errorf("read the head manifest of block %s: %w", b.Name, err)
		}
		base, err := blockmanifest.Decode(raw)
		if err != nil {
			return api.BlockLease{}, fmt.Errorf("parse the head manifest of block %s: %w", b.Name, err)
		}
		for _, o := range manifestObjects(base) {
			publishedPacks[o.Key] = StagedObject{Key: o.Key, Size: o.Size, Kind: "pack"}
		}
	}
	manifestStaged, ok := stagedByKey[manifestKey]
	if !ok || manifestStaged.Kind != "manifest" {
		return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest,
			"the manifest %q was not staged", manifestKey)
	}
	if manifestSize >= 0 && manifestStaged.Size != manifestSize {
		return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "the manifest size does not match what was staged")
	}
	// Validate the manifest's geometry, extent bounds and pack keys before
	// publishing it.
	if m.Size != b.SizeBytes {
		return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest,
			"the manifest size %d does not match the block size %d", m.Size, b.SizeBytes)
	}
	if m.FS != b.FS {
		return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest,
			"the manifest filesystem %q does not match the block filesystem %q", m.FS, b.FS)
	}
	extents := append([]api.BlockExtent(nil), m.Extents...)
	sort.SliceStable(extents, func(i, j int) bool { return extents[i].Start < extents[j].Start })
	var prevEnd int64
	for i := range extents {
		e := extents[i]
		if e.Start < 0 || e.Length <= 0 || e.Start%api.BlockExtentSize != 0 || e.Length%api.BlockExtentSize != 0 {
			return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "the manifest has an invalid extent")
		}
		if e.Start < prevEnd || e.Start+e.Length > m.Size {
			return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "the manifest extents overlap or leave the block")
		}
		prevEnd = e.Start + e.Length
		if e.Zero {
			if e.Pack != "" || e.Offset != 0 {
				return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "a zero extent must not name a pack")
			}
			continue
		}
		if e.Pack == "" {
			return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "the manifest has an extent with no pack")
		}
		if e.Offset < 0 || e.Offset%api.BlockExtentSize != 0 {
			return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "the manifest has an unaligned pack offset")
		}
		o, isStaged := stagedByKey[e.Pack]
		_, isPublished := publishedPacks[e.Pack]
		if isStaged {
			if o.Kind != "pack" {
				return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "the manifest refers to a non-pack object %q", e.Pack)
			}
			if !validObjectKey(b, ticket, e.Pack) {
				return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "the manifest refers to an object outside the ticket")
			}
		} else if isPublished {
			o = publishedPacks[e.Pack]
		} else {
			return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest, "the manifest refers to an object that was not staged or published: %q", e.Pack)
		}
		if o.Size <= 0 || e.Offset > o.Size-e.Length {
			return api.BlockLease{}, api.NewFault(400, api.CodeBadRequest,
				"the extent at %d leaves pack %q (offset %d, length %d, pack size %d)",
				e.Start, e.Pack, e.Offset, e.Length, o.Size)
		}
	}
	m.Size = b.SizeBytes
	m.FS = b.FS

	expires := stamp(now.Add(LeaseTTL))
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET head_manifest_key = ?, lease_expires_at = ? WHERE id = ?`,
		manifestKey, expires, id); err != nil {
		return api.BlockLease{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE block_id = ? AND ticket = ?`, id, ticket); err != nil {
		return api.BlockLease{}, err
	}
	if err := tx.Commit(); err != nil {
		return api.BlockLease{}, err
	}
	updated, err := s.Get(ctx, id)
	if err != nil {
		return api.BlockLease{}, err
	}
	return leaseOf(updated), nil
}

func (s *MySQL) Release(ctx context.Context, id, writer, ticket string) error {
	return s.clearLease(ctx, id, writer, ticket, false, "")
}

func (s *MySQL) Fail(ctx context.Context, id, writer, ticket, reason string) error {
	return s.clearLease(ctx, id, writer, ticket, true, reason)
}

func (s *MySQL) clearLease(ctx context.Context, id, writer, ticket string, failed bool, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	b, err := getBlockTx(tx, id)
	if err != nil {
		return err
	}
	if b.WriterID == "" {
		return tx.Commit()
	}
	if b.WriterID != writer || b.Ticket != ticket {
		return api.NewFault(409, api.CodeBlockWriter, "the writer does not hold the block %q", b.Name)
	}
	if ticket != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE ticket = ?`, ticket); err != nil {
			return err
		}
	}
	if failed {
		if strings.TrimSpace(reason) == "" {
			reason = "writer failed"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET state = ?, writer_id = '', ticket = '',
			lease_expires_at = NULL, lease_epoch = lease_epoch + 1,
			failed_writer_id = ?, failed_at = ?, failed_reason = ? WHERE id = ?`,
			api.BlockStateDetached, writer, stamp(time.Now()), reason, id); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET state = ?, writer_id = '', ticket = '',
			lease_expires_at = NULL, lease_epoch = lease_epoch + 1 WHERE id = ?`,
			api.BlockStateDetached, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Recover releases the block's writer lease (and drops its staged objects).
// Without force it refuses a lease that has not expired.
func (s *MySQL) Recover(ctx context.Context, id string, force bool) (RecoverResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecoverResult{}, err
	}
	defer tx.Rollback()
	b, err := getBlockTx(tx, id)
	if err != nil {
		return RecoverResult{}, err
	}
	if b.WriterID == "" {
		return RecoverResult{Block: b}, nil
	}
	if !force && b.LeaseExpiresAt != "" && b.LeaseExpiresAt > stamp(time.Now()) {
		return RecoverResult{}, api.NewFault(409, api.CodeBlockConflict,
			"block %q is attached by writer %q, lease expires at %s; pass --force to release the lease",
			b.Name, b.WriterID, b.LeaseExpiresAt)
	}
	dropped := int64(0)
	if b.Ticket != "" {
		res, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE block_id = ? AND ticket = ?`, id, b.Ticket)
		if err != nil {
			return RecoverResult{}, err
		}
		dropped, _ = res.RowsAffected()
	}
	reason := "lease released by recover"
	if !force {
		reason = "lease expired"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET state = ?, writer_id = '', ticket = '', lease_expires_at = NULL,
		lease_epoch = lease_epoch + 1, failed_writer_id = ?, failed_at = ?, failed_reason = ? WHERE id = ?`,
		api.BlockStateDetached, b.WriterID, stamp(time.Now()), reason, id); err != nil {
		return RecoverResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecoverResult{}, err
	}
	out := RecoverResult{
		Block:          b,
		Recovered:      true,
		ReleasedWriter: b.WriterID,
		DroppedStaged:  int(dropped),
	}
	out.Block.State = api.BlockStateDetached
	out.Block.WriterID = ""
	out.Block.Ticket = ""
	out.Block.LeaseExpiresAt = ""
	return out, nil
}

// Snapshot reads the published head and its referenced objects without a
// writer lease or any state change.
func (s *MySQL) Snapshot(ctx context.Context, id string) (Snapshot, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Snapshot{}, err
	}
	defer tx.Rollback()
	b, err := getBlockTx(tx, id)
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Block: b, Head: b.HeadManifestKey}
	if b.HeadManifestKey == "" {
		if err := tx.Commit(); err != nil {
			return Snapshot{}, err
		}
		return snap, nil
	}
	raw, size, err := s.loadManifestRawTx(ctx, tx, b.HeadManifestKey)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read the head manifest of block %s: %w", b.Name, err)
	}
	m, err := blockmanifest.Decode(raw)
	if err != nil {
		return Snapshot{}, fmt.Errorf("parse the head manifest of block %s: %w", b.Name, err)
	}
	snap.Manifest = m
	snap.Size = size
	snap.Objects = manifestObjects(m)
	if err := tx.Commit(); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// Inspect returns the metadata summary of a block.
func (s *MySQL) Inspect(ctx context.Context, id string) (Inspect, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Inspect{}, err
	}
	defer tx.Rollback()
	b, err := getBlockTx(tx, id)
	if err != nil {
		return Inspect{}, err
	}
	out := Inspect{Block: b, Packs: []api.BlockPackInfo{}, Staged: []api.BlockStagedInfo{}}
	if b.HeadManifestKey != "" {
		// A missing or unreadable head does not stop the view: the head
		// key is still shown, and the integrity check reports what could
		// not be read.
		if raw, size, err := s.loadManifestRawTx(ctx, tx, b.HeadManifestKey); err == nil {
			if m, err := blockmanifest.Decode(raw); err == nil {
				out.Manifest = m
				out.Size = size
				live := map[string]int64{}
				sizes := map[string]int64{}
				for _, e := range m.Extents {
					if e.Zero {
						out.ZeroExtents++
						continue
					}
					live[e.Pack] += e.Length
					if end := e.Offset + e.Length; end > sizes[e.Pack] {
						sizes[e.Pack] = end
					}
				}
				for key, bytes := range live {
					out.Packs = append(out.Packs, api.BlockPackInfo{Key: key, Size: sizes[key], LiveBytes: bytes})
				}
				sort.Slice(out.Packs, func(i, j int) bool { return out.Packs[i].Key < out.Packs[j].Key })
			}
		}
	}
	stagedRows, err := tx.QueryContext(ctx, `SELECT object_key, size FROM block_staged WHERE block_id = ? ORDER BY object_key`, id)
	if err != nil {
		return Inspect{}, err
	}
	for stagedRows.Next() {
		var o api.BlockStagedInfo
		if err := stagedRows.Scan(&o.Key, &o.Size); err != nil {
			stagedRows.Close()
			return Inspect{}, err
		}
		out.Staged = append(out.Staged, o)
	}
	if err := stagedRows.Err(); err != nil {
		stagedRows.Close()
		return Inspect{}, err
	}
	if err := stagedRows.Close(); err != nil {
		return Inspect{}, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM block_readers WHERE block_id = ?`, id).Scan(&out.Readers); err != nil {
		return Inspect{}, err
	}
	if err := tx.Commit(); err != nil {
		return Inspect{}, err
	}
	return out, nil
}

func (s *MySQL) loadManifestRawTx(ctx context.Context, _ *sql.Tx, manifestKey string) ([]byte, int64, error) {
	if s.manifests == nil {
		return nil, 0, fmt.Errorf("block repository is not configured")
	}
	raw, err := s.manifests.Get(ctx, manifestKey)
	if err != nil {
		return nil, 0, err
	}
	return raw, int64(len(raw)), nil
}

func manifestObjects(m *api.BlockManifest) []api.BlockObject {
	sizes := map[string]int64{}
	for _, e := range m.Extents {
		if e.Zero || e.Pack == "" {
			continue
		}
		if end := e.Offset + e.Length; end > sizes[e.Pack] {
			sizes[e.Pack] = end
		}
	}
	keys := make([]string, 0, len(sizes))
	for key := range sizes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]api.BlockObject, 0, len(keys))
	for _, key := range keys {
		out = append(out, api.BlockObject{Key: key, Size: sizes[key]})
	}
	return out
}

func (s *MySQL) loadManifestTx(ctx context.Context, tx *sql.Tx, manifestKey string) (*api.BlockManifest, int64, []api.BlockObject, error) {
	raw, size, err := s.loadManifestRawTx(ctx, tx, manifestKey)
	if err != nil {
		return nil, 0, nil, err
	}
	m, err := blockmanifest.Decode(raw)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("parse manifest %s: %w", manifestKey, err)
	}
	return m, size, manifestObjects(m), nil
}

// OpenReader creates a read-only pin for the block's current published head.
func (s *MySQL) OpenReader(ctx context.Context, blockID, projectID string, ttl time.Duration) (Reader, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Reader{}, err
	}
	defer tx.Rollback()
	b, err := getBlockTx(tx, blockID)
	if err != nil {
		return Reader{}, err
	}
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	id, err := randomToken("rdr_", 8)
	if err != nil {
		return Reader{}, err
	}
	now := time.Now()
	reader := Reader{
		ID: id, BlockID: blockID, ProjectID: projectID, HeadManifestKey: b.HeadManifestKey,
		CreatedAt: stamp(now), ExpiresAt: stamp(now.Add(ttl)),
		Objects: []api.BlockObject{},
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO block_readers (id, block_id, project_id, head_manifest_key, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`, reader.ID, reader.BlockID, reader.ProjectID, reader.HeadManifestKey, reader.CreatedAt, reader.ExpiresAt); err != nil {
		return Reader{}, err
	}
	if reader.HeadManifestKey != "" {
		m, size, objects, err := s.loadManifestTx(ctx, tx, reader.HeadManifestKey)
		if err != nil {
			return Reader{}, fmt.Errorf("read the head manifest of block %s: %w", b.Name, err)
		}
		reader.Manifest, reader.Size, reader.Objects = m, size, objects
	}
	if err := tx.Commit(); err != nil {
		return Reader{}, err
	}
	return reader, nil
}

// Reader returns the metadata of one reader pin without extending it.
func (s *MySQL) Reader(ctx context.Context, blockID, readerID string) (Reader, error) {
	var reader Reader
	err := s.db.QueryRowContext(ctx, `SELECT id, block_id, project_id, head_manifest_key, created_at, expires_at
		FROM block_readers WHERE id = ? AND block_id = ?`, readerID, blockID).
		Scan(&reader.ID, &reader.BlockID, &reader.ProjectID, &reader.HeadManifestKey, &reader.CreatedAt, &reader.ExpiresAt)
	if err == sql.ErrNoRows {
		return Reader{}, api.NewFault(404, "block_reader_not_found",
			"the block reader %q does not exist or has expired", readerID)
	}
	if err != nil {
		return Reader{}, err
	}
	return reader, nil
}

// RefreshReader extends a reader pin and returns its manifest data again.
func (s *MySQL) RefreshReader(ctx context.Context, blockID, readerID string, ttl time.Duration) (Reader, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Reader{}, err
	}
	defer tx.Rollback()
	var reader Reader
	err = tx.QueryRowContext(ctx, `SELECT id, block_id, project_id, head_manifest_key, created_at, expires_at
		FROM block_readers WHERE id = ? AND block_id = ?`, readerID, blockID).
		Scan(&reader.ID, &reader.BlockID, &reader.ProjectID, &reader.HeadManifestKey, &reader.CreatedAt, &reader.ExpiresAt)
	if err == sql.ErrNoRows {
		return Reader{}, api.NewFault(404, "block_reader_not_found",
			"the block reader %q does not exist or has expired", readerID)
	}
	if err != nil {
		return Reader{}, err
	}
	now := time.Now()
	if reader.ExpiresAt <= stamp(now) {
		_, _ = tx.ExecContext(ctx, `DELETE FROM block_readers WHERE id = ?`, readerID)
		_ = tx.Commit()
		return Reader{}, api.NewFault(404, "block_reader_not_found",
			"the block reader %q does not exist or has expired", readerID)
	}
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	reader.ExpiresAt = stamp(now.Add(ttl))
	if _, err := tx.ExecContext(ctx, `UPDATE block_readers SET expires_at = ? WHERE id = ?`, reader.ExpiresAt, readerID); err != nil {
		return Reader{}, err
	}
	reader.Objects = []api.BlockObject{}
	if reader.HeadManifestKey != "" {
		m, size, objects, err := s.loadManifestTx(ctx, tx, reader.HeadManifestKey)
		if err != nil {
			return Reader{}, fmt.Errorf("read the pinned manifest of block %s: %w", blockID, err)
		}
		reader.Manifest, reader.Size, reader.Objects = m, size, objects
	}
	if err := tx.Commit(); err != nil {
		return Reader{}, err
	}
	return reader, nil
}

// ReleaseReader drops a reader pin.
func (s *MySQL) ReleaseReader(ctx context.Context, blockID, readerID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM block_readers WHERE id = ? AND block_id = ?`, readerID, blockID)
	return err
}

// SweepExpiredReaders deletes reader pins whose lease has expired.
func (s *MySQL) SweepExpiredReaders(ctx context.Context, now time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM block_readers WHERE expires_at <= ?`, stamp(now))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *MySQL) SweepExpired(ctx context.Context, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	cutoff := stamp(now)
	rows, err := tx.QueryContext(ctx, `SELECT id, ticket FROM blocks
		WHERE writer_id != '' AND lease_expires_at IS NOT NULL AND lease_expires_at != '' AND lease_expires_at <= ?`, cutoff)
	if err != nil {
		return 0, err
	}
	type exp struct{ id, ticket string }
	list := []exp{}
	for rows.Next() {
		var e exp
		if err := rows.Scan(&e.id, &e.ticket); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, e)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, e := range list {
		if e.ticket != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM block_staged WHERE ticket = ?`, e.ticket); err != nil {
				return 0, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET state = ?, failed_writer_id = writer_id,
			writer_id = '', ticket = '', lease_expires_at = NULL,
			lease_epoch = lease_epoch + 1,
			failed_at = ?, failed_reason = 'lease expired' WHERE id = ?`,
			api.BlockStateDetached, cutoff, e.id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(list), nil
}

// WalkLiveObjectKeys visits every object key referenced by a published block,
// a reader pin, or a staged upload. Manifest keys are read in bounded batches
// so the caller can build a memory-bounded membership filter.
func (s *MySQL) WalkLiveObjectKeys(ctx context.Context, visit func(key string) error) error {
	const manifestBatch = 256
	last := ""
	for {
		rows, err := s.db.QueryContext(ctx, `SELECT head_manifest_key FROM blocks
			WHERE head_manifest_key != '' AND head_manifest_key > ?
			UNION
			SELECT head_manifest_key FROM block_readers
			WHERE head_manifest_key != '' AND head_manifest_key > ?
			ORDER BY 1 LIMIT ?`, last, last, manifestBatch)
		if err != nil {
			return err
		}
		batch := make([]string, 0, manifestBatch)
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, k)
		}
		rowsErr := rows.Err()
		closeErr := rows.Close()
		if rowsErr != nil {
			return rowsErr
		}
		if closeErr != nil {
			return closeErr
		}
		if len(batch) == 0 {
			break
		}
		if s.manifests == nil {
			return fmt.Errorf("block repository is not configured")
		}
		for _, manifestKey := range batch {
			if err := visit(manifestKey); err != nil {
				return err
			}
			raw, err := s.manifests.Get(ctx, manifestKey)
			if err != nil {
				return fmt.Errorf("read live manifest %s: %w", manifestKey, err)
			}
			m, err := blockmanifest.Decode(raw)
			if err != nil {
				return fmt.Errorf("parse live manifest %s: %w", manifestKey, err)
			}
			seen := make(map[string]struct{})
			for _, e := range m.Extents {
				if e.Zero || e.Pack == "" {
					continue
				}
				if _, ok := seen[e.Pack]; ok {
					continue
				}
				seen[e.Pack] = struct{}{}
				if err := visit(e.Pack); err != nil {
					return err
				}
			}
		}
		last = batch[len(batch)-1]
		if len(batch) < manifestBatch {
			break
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT object_key FROM block_staged`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		if err := visit(k); err != nil {
			rows.Close()
			return err
		}
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr != nil {
		return rowsErr
	}
	return closeErr
}
func (s *MySQL) AllBlocks(ctx context.Context) ([]Block, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+blockColumns+blockFrom+` ORDER BY bl.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Block{}
	for rows.Next() {
		b, err := scanBlock(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
