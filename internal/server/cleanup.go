package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/driftywinds/interim/internal/objects"
)

const (
	janitorInterval             = time.Minute
	deepSweepInterval           = 30 * time.Minute
	orphanObjectGrace           = 15 * time.Minute
	terminalIntentRetention     = 24 * time.Hour
	janitorBatchSize            = 100
	janitorBatchesPerPass       = 10
	orphanSweepDeleteLimit      = 100
	unsignedMultipartAuditLimit = 100
)

func (s *Server) cleanupExpiredUploadIntents(ctx context.Context) (int, error) {
	now := s.now().UTC()
	total := 0
	var firstErr error
	for batch := 0; batch < janitorBatchesPerPass; batch++ {
		intents, err := s.store.ExpiredPendingUploadIntents(ctx, now, janitorBatchSize)
		if err != nil {
			return total, err
		}
		if len(intents) == 0 {
			break
		}
		for _, intent := range intents {
			claimed, err := s.store.ClaimUploadIntent(ctx, intent.ID, claimExpiring, now)
			if err != nil {
				s.logger.Error("janitor could not claim expired upload", "upload_id", s.logID(intent.ID), "error", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if !claimed {
				continue
			}
			if err := s.abortMultipartObject(intent.ObjectKey, intent.MultipartUploadID); err != nil {
				s.logger.Error("janitor could not abort expired multipart upload", "upload_id", s.logID(intent.ID), "error", err)
				s.releaseUploadClaim(intent.ID, claimExpiring)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			deleteCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err = s.objects.Delete(deleteCtx, intent.ObjectKey)
			cancel()
			if err != nil {
				s.logger.Error("janitor could not delete expired upload object", "upload_id", s.logID(intent.ID), "error", err)
				s.releaseUploadClaim(intent.ID, claimExpiring)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			closed, err := s.store.CloseUploadIntent(ctx, intent.ID, claimExpiring, "expired", now, s.stagingHoldUntil(intent))
			if err != nil {
				s.logger.Error("janitor could not close expired upload intent", "upload_id", s.logID(intent.ID), "error", err)
				s.releaseUploadClaim(intent.ID, claimExpiring)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if closed {
				total++
			} else {
				s.releaseUploadClaim(intent.ID, claimExpiring)
			}
		}
		if len(intents) < janitorBatchSize {
			break
		}
	}
	return total, firstErr
}

func (s *Server) cleanupStagingHolds(ctx context.Context) (int, error) {
	total := 0
	var firstErr error
	for batch := 0; batch < janitorBatchesPerPass; batch++ {
		intents, err := s.store.ExpiredStagingHolds(ctx, s.now(), janitorBatchSize)
		if err != nil {
			return total, err
		}
		if len(intents) == 0 {
			break
		}
		progress := 0
		for _, intent := range intents {
			deleteCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := s.objects.Delete(deleteCtx, intent.ObjectKey)
			cancel()
			if err != nil {
				s.logger.Error("janitor could not delete held staging object", "upload_id", s.logID(intent.ID), "error", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if err := s.store.FinishStagingHold(ctx, intent.ID); err != nil {
				s.logger.Error("janitor could not finish staging hold", "upload_id", s.logID(intent.ID), "error", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			progress++
			total++
		}
		if len(intents) < janitorBatchSize || progress == 0 {
			break
		}
	}
	return total, firstErr
}

func (s *Server) recoverStaleUploadClaims(ctx context.Context) {
	now := s.now().UTC()
	intents, err := s.store.StaleUploadClaims(ctx, now.Add(-abortClaimTTL), 100)
	if err != nil {
		s.logger.Warn("stale upload claim scan failed", "error", err)
		return
	}
	for _, intent := range intents {
		if intent.Claim == claimCompleting {
			if now.Sub(intent.ClaimAt) < completionClaimTTL {
				continue
			}
			s.logger.Warn("releasing stale completion claim", "upload_id", s.logID(intent.ID))
			s.releaseUploadClaim(intent.ID, claimCompleting)
			continue
		}
		deleteCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		abortErr := s.abortMultipartObject(intent.ObjectKey, intent.MultipartUploadID)
		if abortErr == nil {
			abortErr = s.objects.Delete(deleteCtx, intent.ObjectKey)
		}
		cancel()
		if abortErr != nil {
			s.logger.Error("stale upload claim cleanup failed", "upload_id", s.logID(intent.ID), "error", abortErr)
			continue
		}
		state := "expired"
		if intent.Claim == claimAborting {
			state = "aborted"
		}
		closed, closeErr := s.store.CloseUploadIntent(ctx, intent.ID, intent.Claim, state, now, s.stagingHoldUntil(intent))
		if closeErr != nil {
			s.logger.Error("stale upload claim close failed", "upload_id", s.logID(intent.ID), "error", closeErr)
			continue
		}
		if !closed {
			s.releaseUploadClaim(intent.ID, intent.Claim)
		}
	}
}

func (s *Server) cleanupTerminalUploadIntents(ctx context.Context) (int64, error) {
	before := s.now().UTC().Add(-terminalIntentRetention)
	var total int64
	for batch := 0; batch < janitorBatchesPerPass; batch++ {
		removed, err := s.store.DeleteTerminalUploadIntents(ctx, before, janitorBatchSize)
		if err != nil {
			return total, err
		}
		total += removed
		if removed < janitorBatchSize {
			break
		}
	}
	return total, nil
}

// deepSweep is an opt-in safety net for objects that no longer have a live
// database owner. It only considers interim's exact generated key shapes below
// objects/ and uploads/; foreign keys under a shared S3_OBJECT_PREFIX are left
// alone. Startup and runtime passes require an explicit dedicated-prefix
// opt-in (SWEEP_ON_STARTUP or SWEEP_ORPHANS). During runtime a grace period
// protects the window between an S3 PUT completing and completion committing.
func (s *Server) deepSweep(ctx context.Context, startup bool) (int, error) {
	if startup {
		if !s.cfg.SweepOnStartup {
			return 0, nil
		}
	} else if !s.cfg.SweepOrphans && !s.cfg.SweepOnStartup {
		return 0, nil
	}

	listCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var objectsList []objects.ObjectInfo
	for _, prefix := range []string{s.cfg.S3.Prefix + "objects/", s.cfg.S3.Prefix + "uploads/"} {
		listed, err := s.objects.List(listCtx, prefix)
		if err != nil {
			return 0, err
		}
		objectsList = append(objectsList, listed...)
	}
	known, err := s.store.KnownObjectKeys(ctx, s.now())
	if err != nil {
		return 0, err
	}

	skippedNonOwned := 0
	listedKnown := 0
	var unknown []objects.ObjectInfo
	for _, object := range objectsList {
		if !s.ownedObjectKey(object.Key) {
			skippedNonOwned++
			continue
		}
		if _, protected := known[object.Key]; protected {
			listedKnown++
			continue
		}
		unknown = append(unknown, object)
	}
	// Refuse catastrophe using only owned keys actually present now. Counting
	// known rows whose objects are already missing would dilute this ratio.
	if len(unknown) > 0 {
		if listedKnown == 0 {
			return 0, errors.New("refusing orphan sweep: no listed owned object matches the database")
		}
		if len(unknown) > listedKnown {
			return 0, errors.New("refusing orphan sweep: more than half of the listed owned objects are unknown")
		}
	}
	now := s.now().UTC()
	deleted := 0
	attempted := 0
	hitCap := false
	var firstErr error
	for _, object := range unknown {
		if !startup {
			if object.LastModified.IsZero() || now.Sub(object.LastModified) < orphanObjectGrace {
				continue
			}
		}
		if attempted >= orphanSweepDeleteLimit {
			hitCap = true
			break
		}
		attempted++
		deleteCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.objects.Delete(deleteCtx, object.Key)
		cancel()
		if err != nil {
			s.logger.Error("janitor could not delete orphan object", "key", object.Key, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		s.logger.Warn("janitor deleted orphan object", "key", object.Key, "size", object.Size)
		deleted++
	}
	if skippedNonOwned > 0 {
		s.logger.Warn("janitor ignored non-owned object keys", "count", skippedNonOwned)
	}
	if hitCap {
		s.logger.Warn("janitor reached orphan object sweep deletion cap", "cap", orphanSweepDeleteLimit)
	}

	uploads, listErr := s.objects.ListMultipartUploads(listCtx, s.cfg.S3.Prefix+"uploads/")
	if listErr != nil {
		s.logger.Warn("janitor could not list multipart uploads", "error", listErr)
		return deleted, firstErr
	}
	knownUploads, err := s.store.KnownMultipartUploads(ctx)
	if err != nil {
		if firstErr == nil {
			firstErr = err
		}
		return deleted, firstErr
	}
	skippedNonOwnedUploads := 0
	skippedUploadKeyMismatch := 0
	attemptedUploads := 0
	hitUploadCap := false
	for _, upload := range uploads {
		if !s.ownedMultipartUploadKey(upload.Key) {
			skippedNonOwnedUploads++
			continue
		}
		if knownKey, ok := knownUploads[upload.UploadID]; ok {
			if knownKey != upload.Key {
				skippedUploadKeyMismatch++
			}
			continue
		}
		if !startup && (upload.Initiated.IsZero() || now.Sub(upload.Initiated) < orphanObjectGrace) {
			continue
		}
		if attemptedUploads >= orphanSweepDeleteLimit {
			hitUploadCap = true
			break
		}
		attemptedUploads++
		abortCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.objects.AbortMultipart(abortCtx, upload.Key, upload.UploadID)
		cancel()
		if err != nil {
			s.logger.Error("janitor could not abort orphan multipart upload", "key", upload.Key, "upload_id", s.logID(upload.UploadID), "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		s.logger.Warn("janitor aborted orphan multipart upload", "key", upload.Key, "upload_id", s.logID(upload.UploadID))
	}
	if skippedNonOwnedUploads > 0 {
		s.logger.Warn("janitor ignored non-owned multipart upload keys", "count", skippedNonOwnedUploads)
	}
	if skippedUploadKeyMismatch > 0 {
		s.logger.Warn("janitor ignored multipart uploads whose known ID has a different key", "count", skippedUploadKeyMismatch)
	}
	if hitUploadCap {
		s.logger.Warn("janitor reached orphan multipart sweep abort cap", "cap", orphanSweepDeleteLimit)
	}
	return deleted, firstErr
}

func isOwnedRandomToken(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func (s *Server) ownedObjectKey(key string) bool {
	if rest, ok := strings.CutPrefix(key, s.cfg.S3.Prefix+"objects/"); ok {
		return isOwnedRandomToken(rest, 22)
	}
	return s.ownedMultipartUploadKey(key)
}

func (s *Server) ownedMultipartUploadKey(key string) bool {
	rest, ok := strings.CutPrefix(key, s.cfg.S3.Prefix+"uploads/")
	return ok && isOwnedRandomToken(rest, 16)
}

func (s *Server) cleanupExpiredFiles(ctx context.Context) (int, error) {
	deleted := 0
	var firstErr error
	for batch := 0; batch < janitorBatchesPerPass; batch++ {
		files, err := s.store.ExpiredFiles(ctx, s.now(), janitorBatchSize)
		if err != nil {
			return deleted, err
		}
		if len(files) == 0 {
			break
		}
		progress := 0
		for _, file := range files {
			// Claim the expired row before touching the object. ClaimExpiredFile
			// only succeeds while deleting_at is NULL and the row is still expired;
			// a concurrent download extension makes the claim lose, so the object
			// is left alone.
			claimed, err := s.store.ClaimExpiredFile(ctx, file.ID, s.now())
			if err != nil {
				s.logger.Error("claim expired file", "file_id", s.logID(file.ID), "error", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if !claimed {
				progress++
				continue
			}
			deleteCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err = s.objects.Delete(deleteCtx, file.ObjectKey)
			cancel()
			if err != nil {
				s.logger.Error("delete expired object", "file_id", s.logID(file.ID), "key", file.ObjectKey, "error", err)
				if releaseErr := s.store.ReleaseFileDeletion(ctx, file.ID); releaseErr != nil {
					s.logger.Error("release expired file claim", "file_id", s.logID(file.ID), "error", releaseErr)
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			removed, err := s.store.FinishFileDeletion(ctx, file.ID)
			if err != nil {
				s.logger.Error("finish expired file deletion", "file_id", s.logID(file.ID), "error", err)
				if releaseErr := s.store.ReleaseFileDeletion(ctx, file.ID); releaseErr != nil {
					s.logger.Error("release expired file claim", "file_id", s.logID(file.ID), "error", releaseErr)
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if removed {
				deleted++
				progress++
			}
		}
		if len(files) < janitorBatchSize || progress == 0 {
			break
		}
	}
	return deleted, firstErr
}

// auditUnsignedMultipartUploads closes the unbounded-provider-part window when
// signed Content-Length cannot be relied on. Every fast janitor pass lists up
// to 100 pending multipart uploads and compares provider-reported part sizes
// with the intended bounds. Oversized/invalid provider parts abort the whole
// upload and release its reservation through the normal failure path.
func (s *Server) auditUnsignedMultipartUploads(ctx context.Context) (int, error) {
	if !s.cfg.MultipartEnabled || s.cfg.MultipartSignPartLength {
		return 0, nil
	}
	now := s.now()
	intents, err := s.store.PendingMultipartUploadIntents(ctx, now, unsignedMultipartAuditLimit)
	if err != nil {
		return 0, err
	}
	failed := 0
	var firstErr error
	for _, intent := range intents {
		claimed, err := s.store.ClaimUploadIntent(ctx, intent.ID, claimExpiring, now)
		if err != nil {
			s.logger.Error("claim upload for multipart size audit", "upload_id", s.logID(intent.ID), "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !claimed {
			continue
		}
		listCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		providerParts, listErr := s.objects.ListParts(listCtx, intent.ObjectKey, intent.MultipartUploadID)
		cancel()
		if listErr != nil {
			if errors.Is(listErr, objects.ErrNoSuchUpload) {
				s.logger.Warn("multipart size audit found missing provider upload", "upload_id", s.logID(intent.ID))
				s.failUploadIntentWithClaim(intent, claimExpiring, "Provider multipart upload disappeared during size audit.")
				failed++
				continue
			}
			s.logger.Warn("multipart size audit could not list provider parts", "upload_id", s.logID(intent.ID), "error", listErr)
			s.releaseUploadClaim(intent.ID, claimExpiring)
			if firstErr == nil {
				firstErr = listErr
			}
			continue
		}
		if !providerPartsWithinDeclaredBounds(intent, providerParts) {
			s.failUploadIntentWithClaim(intent, claimExpiring, "Provider part reported outside the declared bounds during size audit.")
			failed++
			continue
		}
		s.releaseUploadClaim(intent.ID, claimExpiring)
	}
	return failed, firstErr
}

// MaintenanceOnce is the fast lane: expired intents, expired files, sessions,
// and old terminal intent rows. It runs every minute and at startup.
func (s *Server) MaintenanceOnce(ctx context.Context) {
	s.recoverStaleUploadClaims(ctx)
	if count, err := s.cleanupExpiredUploadIntents(ctx); err != nil {
		s.logger.Warn("expired upload intent cleanup incomplete", "error", err)
	} else if count > 0 {
		s.logger.Info("janitor expired uploads", "count", count)
	}
	if aborted, err := s.auditUnsignedMultipartUploads(ctx); err != nil {
		s.logger.Warn("multipart size audit incomplete", "error", err)
	} else if aborted > 0 {
		s.logger.Warn("janitor aborted multipart uploads exceeding declared part bounds", "count", aborted)
	}
	if count, err := s.cleanupStagingHolds(ctx); err != nil {
		s.logger.Warn("staging hold cleanup incomplete", "error", err)
	} else if count > 0 {
		s.logger.Info("janitor released staging holds", "count", count)
	}
	if deleted, err := s.cleanupExpiredFiles(ctx); err != nil {
		s.logger.Warn("expired file cleanup incomplete", "error", err)
	} else if deleted > 0 {
		s.logger.Info("janitor deleted expired files", "count", deleted)
	}
	if removed, err := s.cleanupTerminalUploadIntents(ctx); err != nil {
		s.logger.Warn("terminal upload intent cleanup failed", "error", err)
	} else if removed > 0 {
		s.logger.Info("janitor removed terminal upload intents", "count", removed)
	}
	if removed, err := s.store.ClearExpiredReservations(ctx, s.now()); err != nil {
		s.logger.Warn("expired reservation cleanup failed", "error", err)
	} else if removed > 0 {
		s.logger.Info("janitor cleared expired upload reservations", "count", removed)
	}
	if removed, err := s.store.DeleteExpiredSessions(ctx, s.now()); err != nil {
		s.logger.Warn("expired session cleanup failed", "error", err)
	} else if removed > 0 {
		s.logger.Info("janitor cleared expired admin sessions", "count", removed)
	}
	if s.cfg.AdminIdleTimeout > 0 {
		if removed, err := s.store.DeleteIdleSessions(ctx, s.now().Add(-s.cfg.AdminIdleTimeout)); err != nil {
			s.logger.Warn("idle session cleanup failed", "error", err)
		} else if removed > 0 {
			s.logger.Info("janitor cleared idle admin sessions", "count", removed)
		}
	}
}

// StartupMaintenance runs before the HTTP listener and performs both the fast
// cleanup and a zero-grace orphan sweep.
func (s *Server) StartupMaintenance(ctx context.Context) {
	s.MaintenanceOnce(ctx)
	if !s.cfg.SweepOnStartup {
		s.logger.Info("startup orphan sweep disabled; set SWEEP_ON_STARTUP=true to enable it")
		return
	}
	if deleted, err := s.deepSweep(ctx, true); err != nil {
		s.logger.Warn("startup orphan object sweep failed", "error", err)
	} else if deleted > 0 {
		s.logger.Info("janitor deleted orphan objects at startup", "count", deleted)
	}
}

func (s *Server) RunMaintenance(ctx context.Context) {
	fast := time.NewTicker(janitorInterval)
	defer fast.Stop()
	deep := time.NewTicker(deepSweepInterval)
	defer deep.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-fast.C:
			s.MaintenanceOnce(ctx)
		case <-deep.C:
			if deleted, err := s.deepSweep(ctx, false); err != nil {
				s.logger.Warn("orphan object sweep failed", "error", err)
			} else if deleted > 0 {
				s.logger.Info("janitor deleted orphan objects", "count", deleted)
			}
		}
	}
}
