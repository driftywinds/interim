package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrReservationMissing = errors.New("upload reservation is missing or expired")
)

const fileColumns = `f.id, f.object_key, f.api_key_id, f.original_name, f.content_type,
	f.md5, f.sha256, f.size, f.view_count, f.download_count, f.delete_token_hash, f.created_at,
	f.expires_at, f.retention_seconds, f.deleting_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanFile(scanner rowScanner) (File, error) {
	var file File
	var apiKeyID sql.NullString
	var created, expires int64
	var retention, deleting sql.NullInt64
	err := scanner.Scan(
		&file.ID, &file.ObjectKey, &apiKeyID, &file.OriginalName, &file.ContentType,
		&file.MD5, &file.SHA256, &file.Size, &file.Views, &file.Downloads, &file.DeleteTokenHash,
		&created, &expires, &retention, &deleting,
	)
	if err != nil {
		return File{}, err
	}
	if apiKeyID.Valid {
		file.APIKeyID = &apiKeyID.String
	}
	file.CreatedAt = scanTime(created)
	file.ExpiresAt = scanTime(expires)
	if retention.Valid {
		value := retention.Int64
		file.RetentionSeconds = &value
	}
	file.DeletingAt = nullableUnix(deleting)
	return file, nil
}

func (s *Store) SetFileHashes(ctx context.Context, id, md5Hex, sha256Hex string) error {
	result, err := s.db.ExecContext(ctx,
		"UPDATE files SET md5 = ?, sha256 = ? WHERE id = ?",
		md5Hex, sha256Hex, id,
	)
	if err != nil {
		return fmt.Errorf("set file hashes: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("set file hashes rows: %w", err)
	}
	if affected != 1 {
		return ErrNotFound
	}
	return nil
}

// ReserveStorage atomically reserves capacity. A single INSERT ... SELECT keeps
// concurrent uploads from overshooting the configured global or per-client
// limits. Non-positive limits disable the corresponding check.
func (s *Store) ReserveStorage(ctx context.Context, id string, bytes int64, owner string, limits ReservationLimits, now, expiresAt time.Time) (bool, error) {
	// Expired reservations are no longer capacity. Delete them here (the
	// trigger adjusts reserved_bytes) so the fast path below never has to
	// aggregate old rows.
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM storage_reservations
		 WHERE expires_at <= ?
		   AND id NOT IN (SELECT id FROM upload_intents WHERE staging_hold_until > 0)`,
		toUnix(now),
	); err != nil {
		return false, fmt.Errorf("clear expired reservations: %w", err)
	}

	result, err := s.db.ExecContext(ctx,
		`INSERT INTO storage_reservations (id, bytes, owner, created_at, expires_at)
		 SELECT ?, ?, ?, ?, ?
		 WHERE (? <= 0 OR (
		     COALESCE((SELECT file_bytes FROM usage_totals WHERE id = 1), 0) +
		     COALESCE((SELECT reserved_bytes FROM usage_totals WHERE id = 1), 0) +
		     ?
		 ) <= ?)
		 AND (? <= 0 OR (
		     COALESCE((SELECT SUM(bytes) FROM storage_reservations
		               WHERE owner = ? AND (expires_at > ? OR id IN (
		                   SELECT id FROM upload_intents WHERE staging_hold_until > 0
		               ))), 0) +
		     ?
		 ) <= ?)
		 AND (? <= 0 OR (
		     SELECT COUNT(*) FROM storage_reservations
		     WHERE owner = ? AND (expires_at > ? OR id IN (
		         SELECT id FROM upload_intents WHERE staging_hold_until > 0
		     ))
		 ) < ?)
		 AND (? <= 0 OR (
		     (SELECT files FROM usage_totals WHERE id = 1) +
		     (SELECT COUNT(*) FROM storage_reservations
		      WHERE expires_at > ? OR id IN (
		          SELECT id FROM upload_intents WHERE staging_hold_until > 0
		      ))
		 ) < ?)`,
		id, bytes, owner, toUnix(now), toUnix(expiresAt),
		limits.TotalBytes, bytes, limits.TotalBytes,
		limits.ClientBytes, owner, toUnix(now), bytes, limits.ClientBytes,
		limits.ClientPending, owner, toUnix(now), limits.ClientPending,
		limits.TotalFiles, toUnix(now), limits.TotalFiles,
	)
	if err != nil {
		return false, fmt.Errorf("reserve storage: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("reserve storage rows: %w", err)
	}
	return affected == 1, nil
}

func (s *Store) ReleaseReservation(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM storage_reservations WHERE id = ?", id); err != nil {
		return fmt.Errorf("release storage reservation: %w", err)
	}
	return nil
}

func (s *Store) ClearExpiredReservations(ctx context.Context, now time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx,
		`DELETE FROM storage_reservations
		 WHERE expires_at <= ?
		   AND id NOT IN (SELECT id FROM upload_intents WHERE staging_hold_until > 0)`,
		toUnix(now),
	)
	if err != nil {
		return 0, fmt.Errorf("clear expired reservations: %w", err)
	}
	return result.RowsAffected()
}

func (s *Store) FileByID(ctx context.Context, id string) (File, error) {
	file, err := scanFile(s.db.QueryRowContext(ctx,
		"SELECT "+fileColumns+" FROM files f WHERE f.id = ?", id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, ErrNotFound
	}
	if err != nil {
		return File{}, fmt.Errorf("get file: %w", err)
	}
	return file, nil
}

func (s *Store) IncrementFileViews(ctx context.Context, id string) error {
	return s.incrementFileCounter(ctx, id, "view_count")
}

func (s *Store) IncrementFileDownloads(ctx context.Context, id string) error {
	return s.incrementFileCounter(ctx, id, "download_count")
}

func (s *Store) incrementFileCounter(ctx context.Context, id, column string) error {
	result, err := s.db.ExecContext(ctx,
		"UPDATE files SET "+column+" = "+column+" + 1 WHERE id = ?", id,
	)
	if err != nil {
		return fmt.Errorf("increment %s: %w", column, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("increment %s rows: %w", column, err)
	}
	if affected != 1 {
		return ErrNotFound
	}
	return nil
}

// ExtendFileExpiry moves a file's expiry forward. The UPDATE only matches a
// row that is still live and would actually move later, so a download racing
// the janitor cannot resurrect an expired file, shorten a longer deadline, or
// extend a file whose object deletion is already in progress.
func (s *Store) ExtendFileExpiry(ctx context.Context, id string, now, expiresAt time.Time) (bool, error) {
	if !expiresAt.After(now) {
		return false, nil
	}
	result, err := s.db.ExecContext(ctx,
		`UPDATE files SET expires_at = ?
		 WHERE id = ? AND expires_at > ? AND expires_at < ? AND deleting_at IS NULL`,
		toUnix(expiresAt), id, toUnix(now), toUnix(expiresAt),
	)
	if err != nil {
		return false, fmt.Errorf("extend file expiry: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("extend file expiry rows: %w", err)
	}
	return affected == 1, nil
}

// ClaimExpiredFile marks an expired file as being deleted. The conditional
// UPDATE is the race guard: a download can extend the expiry only while
// deleting_at is NULL, and the janitor can claim only a row that is still
// expired. Whoever updates first wins, so the object is never deleted out from
// under a file that was just extended.
func (s *Store) ClaimExpiredFile(ctx context.Context, id string, now time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx,
		`UPDATE files SET deleting_at = ?
		 WHERE id = ? AND expires_at <= ? AND deleting_at IS NULL`,
		toUnix(now), id, toUnix(now),
	)
	if err != nil {
		return false, fmt.Errorf("claim expired file: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim expired file rows: %w", err)
	}
	return affected == 1, nil
}

// ClaimFileDeletion marks a live file as being deleted before any object call.
// All public read/download paths treat a marked row as gone.
func (s *Store) ClaimFileDeletion(ctx context.Context, id string, now time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx,
		"UPDATE files SET deleting_at = ? WHERE id = ? AND deleting_at IS NULL",
		toUnix(now), id,
	)
	if err != nil {
		return false, fmt.Errorf("claim file deletion: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim file deletion rows: %w", err)
	}
	return affected == 1, nil
}

// ClaimFilesForDeletion atomically marks up to 200 selected files so admin bulk
// delete needs no storage calls in the request path. The janitor finishes the
// objects after the claim grace period; ids already claimed are not counted.
func (s *Store) ClaimFilesForDeletion(ctx context.Context, ids []string, now time.Time) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if len(ids) > 200 {
		ids = ids[:200]
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+1)
	args = append(args, toUnix(now))
	for _, id := range ids {
		args = append(args, id)
	}
	result, err := s.db.ExecContext(ctx,
		"UPDATE files SET deleting_at = ? WHERE deleting_at IS NULL AND id IN ("+placeholders+")",
		args...,
	)
	if err != nil {
		return 0, fmt.Errorf("claim files for deletion: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("claim files for deletion rows: %w", err)
	}
	return affected, nil
}

// FinishFileDeletion removes a claimed row after its object is gone.
func (s *Store) FinishFileDeletion(ctx context.Context, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx,
		"DELETE FROM files WHERE id = ? AND deleting_at IS NOT NULL", id,
	)
	if err != nil {
		return false, fmt.Errorf("finish file deletion: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("finish file deletion rows: %w", err)
	}
	return affected == 1, nil
}

// ReleaseFileDeletion clears a claim for explicit recovery/tests. Production
// deletion paths retain failed claims so the janitor retries safely.
func (s *Store) ReleaseFileDeletion(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx,
		"UPDATE files SET deleting_at = NULL WHERE id = ?", id,
	); err != nil {
		return fmt.Errorf("release file deletion: %w", err)
	}
	return nil
}

func (s *Store) DeleteFileRow(ctx context.Context, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx, "DELETE FROM files WHERE id = ?", id)
	if err != nil {
		return false, fmt.Errorf("delete file row: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete file row count: %w", err)
	}
	return affected == 1, nil
}

func (s *Store) ExpiredFiles(ctx context.Context, now time.Time, limit int) ([]File, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+fileColumns+" FROM files f WHERE f.expires_at <= ? AND f.deleting_at IS NULL ORDER BY f.expires_at ASC LIMIT ?",
		toUnix(now), limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query expired files: %w", err)
	}
	defer rows.Close()

	var files []File
	for rows.Next() {
		file, err := scanFile(rows)
		if err != nil {
			return nil, fmt.Errorf("scan expired file: %w", err)
		}
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate expired files: %w", err)
	}
	return files, nil
}

// FilesPendingDeletion returns unclaimed expired files plus rows whose manual
// or expired deletion claim is old enough for the janitor to resume. Keeping
// claims across failures/restarts makes object deletion retryable without
// exposing a row that may already have lost its object.
func (s *Store) FilesPendingDeletion(ctx context.Context, now, claimedBefore time.Time, limit int) ([]File, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+fileColumns+` FROM files f
		 WHERE (f.deleting_at IS NOT NULL AND f.deleting_at <= ?)
		    OR (f.expires_at <= ? AND f.deleting_at IS NULL)
		 ORDER BY CASE WHEN f.deleting_at IS NOT NULL THEN 0 ELSE 1 END, f.expires_at ASC
		 LIMIT ?`,
		toUnix(claimedBefore), toUnix(now), limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query files pending deletion: %w", err)
	}
	defer rows.Close()

	var files []File
	for rows.Next() {
		file, err := scanFile(rows)
		if err != nil {
			return nil, fmt.Errorf("scan file pending deletion: %w", err)
		}
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate files pending deletion: %w", err)
	}
	return files, nil
}

func (s *Store) StorageUsage(ctx context.Context, now time.Time) (Usage, error) {
	// The janitor clears expired reservations every minute and adjusts the
	// trigger-maintained total. Reading the counter keeps status/health cheap.
	var usage Usage
	if err := s.db.QueryRowContext(ctx,
		"SELECT files, file_bytes, reserved_bytes FROM usage_totals WHERE id = 1",
	).Scan(&usage.Files, &usage.Used, &usage.Reserved); err != nil {
		return Usage{}, fmt.Errorf("read storage usage: %w", err)
	}
	return usage, nil
}

func (s *Store) ListFilesAdmin(ctx context.Context, filter FileFilter) ([]AdminFile, int64, error) {
	if filter.Limit <= 0 || filter.Limit > 200 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	search := strings.TrimSpace(filter.Search)
	where := `WHERE f.deleting_at IS NULL AND (? = '' OR instr(lower(f.original_name), lower(?)) > 0 OR instr(lower(f.id), lower(?)) > 0)`

	var total int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM files f "+where,
		search, search, search,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count admin files: %w", err)
	}
	// Match the page shown by the admin handler when the result set shrinks.
	if total > 0 && int64(filter.Offset) >= total {
		filter.Offset = (int(total) - 1) / filter.Limit * filter.Limit
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT `+fileColumns+`, COALESCE(k.key_prefix, ''), COALESCE(k.name, '')
		 FROM files f
		 LEFT JOIN api_keys k ON k.id = f.api_key_id
		 `+where+`
		 ORDER BY f.created_at DESC
		 LIMIT ? OFFSET ?`,
		search, search, search, filter.Limit, filter.Offset,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list admin files: %w", err)
	}
	defer rows.Close()

	var files []AdminFile
	for rows.Next() {
		var adminFile AdminFile
		var apiKeyID sql.NullString
		var created, expires int64
		var retention, deleting sql.NullInt64
		if err := rows.Scan(
			&adminFile.ID, &adminFile.ObjectKey, &apiKeyID, &adminFile.OriginalName,
			&adminFile.ContentType, &adminFile.MD5, &adminFile.SHA256, &adminFile.Size,
			&adminFile.Views, &adminFile.Downloads,
			&adminFile.DeleteTokenHash, &created, &expires, &retention, &deleting,
			&adminFile.KeyPrefix, &adminFile.KeyName,
		); err != nil {
			return nil, 0, fmt.Errorf("scan admin file: %w", err)
		}
		if apiKeyID.Valid {
			adminFile.APIKeyID = &apiKeyID.String
		}
		adminFile.CreatedAt = scanTime(created)
		adminFile.ExpiresAt = scanTime(expires)
		if retention.Valid {
			value := retention.Int64
			adminFile.RetentionSeconds = &value
		}
		adminFile.DeletingAt = nullableUnix(deleting)
		files = append(files, adminFile)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate admin files: %w", err)
	}
	return files, total, nil
}

func (s *Store) FilesByAPIKey(ctx context.Context, keyID string, now time.Time, limit, offset int) ([]File, int64, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM files WHERE api_key_id = ? AND expires_at > ? AND deleting_at IS NULL",
		keyID, toUnix(now),
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count api files: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT "+fileColumns+" FROM files f WHERE f.api_key_id = ? AND f.expires_at > ? AND f.deleting_at IS NULL ORDER BY f.created_at DESC LIMIT ? OFFSET ?",
		keyID, toUnix(now), limit, offset,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list api files: %w", err)
	}
	defer rows.Close()

	files := make([]File, 0, limit)
	for rows.Next() {
		file, err := scanFile(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan api file: %w", err)
		}
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate api files: %w", err)
	}
	return files, total, nil
}
