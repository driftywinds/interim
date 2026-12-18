package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/driftywinds/interim/internal/config"
	"github.com/driftywinds/interim/internal/objects"
	"github.com/driftywinds/interim/internal/store"
	"github.com/driftywinds/interim/internal/units"
)

const uploadTokenHeader = "X-Upload-Token"

const (
	claimCompleting = "completing"
	claimAborting   = "aborting"
	claimExpiring   = "expiring"

	completionClaimTTL = 35 * time.Minute
	abortClaimTTL      = 5 * time.Minute
	stagingHoldMargin  = 2 * time.Minute
)

// completionStorageCallTimeout bounds one provider call inside the detached
// completion operation. The overall completion context remains 30 minutes so
// clients can retry across a series of slow-but-progressing calls.
var completionStorageCallTimeout = 45 * time.Second

// stagingHoldUntil keeps the reservation and known-object entry alive for as
// long as a completed/aborted single-PUT presigned URL can still recreate the
// staging key. Multipart part URLs are invalidated by abort/completion, so they
// need no hold.
func (s *Server) stagingHoldUntil(intent store.UploadIntent) time.Time {
	if intent.MultipartUploadID != "" {
		return time.Time{}
	}
	deadline := intent.URLEExpiresAt
	if deadline.IsZero() {
		deadline = intent.CreatedAt.Add(s.cfg.UploadURLTTL)
	}
	deadline = deadline.Add(stagingHoldMargin)
	if !deadline.After(s.now()) {
		return time.Time{}
	}
	return deadline
}

func (s *Server) releaseUploadClaim(id, claim string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.store.ReleaseUploadClaim(ctx, id, claim); err != nil {
		s.logger.Error("release upload claim", "upload_id", s.logID(id), "error", err)
	}
}

type uploadIntentDTO struct {
	UploadID          string            `json:"upload_id"`
	Mode              string            `json:"mode"`
	URL               string            `json:"url,omitempty"`
	Method            string            `json:"method,omitempty"`
	Headers           map[string]string `json:"headers,omitempty"`
	PartSize          int64             `json:"part_size,omitempty"`
	PartCount         int               `json:"part_count,omitempty"`
	Concurrency       int               `json:"concurrency,omitempty"`
	PartsURL          string            `json:"parts_url,omitempty"`
	StatusURL         string            `json:"status_url,omitempty"`
	ExpiresAt         time.Time         `json:"expires_at"`
	IntentExpiresAt   time.Time         `json:"intent_expires_at"`
	UploadToken       string            `json:"upload_token"`
	CompleteURL       string            `json:"complete_url"`
	AbortURL          string            `json:"abort_url"`
	DeleteToken       string            `json:"delete_token"`
	DeleteTokenHeader string            `json:"delete_token_header"`
	Warning           string            `json:"warning"`
}

type completeUploadDTO struct {
	UploadID string  `json:"upload_id"`
	File     fileDTO `json:"file"`
}

type uploadStatusDTO struct {
	UploadID       string    `json:"upload_id"`
	Mode           string    `json:"mode"`
	State          string    `json:"state"`
	PartSize       int64     `json:"part_size,omitempty"`
	PartCount      int       `json:"part_count,omitempty"`
	Concurrency    int       `json:"concurrency,omitempty"`
	CompletedParts []int     `json:"completed_parts"`
	ExpiresAt      time.Time `json:"expires_at"`
	CompleteURL    string    `json:"complete_url"`
	AbortURL       string    `json:"abort_url"`
	PartsURL       string    `json:"parts_url,omitempty"`
}

type uploadPartURLDTO struct {
	PartNumber int       `json:"part_number"`
	URL        string    `json:"url"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type uploadPartURLsDTO struct {
	Parts []uploadPartURLDTO `json:"parts"`
}

func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request) {
	key, err := s.optionalAPIKey(r)
	if err != nil {
		if s.writeAPIKeyRateLimit(w, r, err) {
			return
		}
		s.writeAPIError(w, r, http.StatusUnauthorized, "unauthorized", "The supplied user hash is invalid or revoked.")
		return
	}
	if !s.cfg.PublicUploadsEnabled {
		if key == nil {
			s.writeAPIError(w, r, http.StatusUnauthorized, "uploads_restricted", "Uploads are restricted to approved user hashes. Ask the admin for a user hash.")
			return
		}
		if !key.Approved {
			s.writeAPIError(w, r, http.StatusForbidden, "upload_not_allowed", "This user hash is valid but is not approved for uploads.")
			return
		}
	}
	ip := s.clientIP(r)
	if allowed, retry := s.limiter.allow("uploadintent:"+ip, 120, 10*time.Minute); !allowed {
		w.Header().Set("Retry-After", retryString(retry))
		s.writeAPIError(w, r, http.StatusTooManyRequests, "rate_limited", "Too many uploads requested. Try again shortly.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var request struct {
		Name        string `json:"name"`
		Size        int64  `json:"size"`
		ContentType string `json:"content_type"`
	}
	if err := decodeJSONStrict(r.Body, &request); err != nil {
		if errors.Is(err, io.EOF) {
			s.writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "A JSON body with name and size is required.")
			return
		}
		s.writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
		return
	}

	name := sanitizeFilename(request.Name)
	if request.Size <= 0 {
		s.writeAPIError(w, r, http.StatusBadRequest, "empty_file", "The file size must be greater than zero.")
		return
	}
	maxFileSize, _ := s.keyLimits(key)
	if maxFileSize > 0 && request.Size > maxFileSize {
		s.writeAPIError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", fmt.Sprintf("The file exceeds the %s per-file limit for this user hash.", units.FormatBytes(maxFileSize)))
		return
	}
	multipart := s.cfg.MultipartEnabled && request.Size > s.cfg.MultipartThreshold
	if !multipart && request.Size > config.MaxSinglePutSize {
		s.writeAPIError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Direct uploads support at most 5 GB per file.")
		return
	}
	if multipart && request.Size > config.MaxMultipartObjectSize {
		s.writeAPIError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", fmt.Sprintf("Multipart uploads support at most %s per file.", units.FormatBytes(config.MaxMultipartObjectSize)))
		return
	}
	contentType := objects.SanitizeContentType(request.ContentType)

	var partSize int64
	var partCount int
	if multipart {
		partSize = s.multipartPartSize(request.Size)
		partCount = int((request.Size + partSize - 1) / partSize)
		if partCount < 1 || partCount > config.MaxMultipartParts {
			s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not choose a multipart part size.")
			return
		}
	}

	now := s.now().UTC()
	uploadID, err := randomToken(12)
	if err != nil {
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not create an upload.")
		return
	}
	uploadToken, err := randomToken(32)
	if err != nil {
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not create an upload.")
		return
	}
	deleteToken, err := randomToken(32)
	if err != nil {
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not create an upload.")
		return
	}

	objectKey := s.cfg.S3.Prefix + "uploads/" + uploadID
	intentExpires := now.Add(s.cfg.UploadIntentTTL)
	// A per-hash file-size grant must also fit the per-client reservation cap.
	// Unlimited (-0) on the key disables that client cap; MAX_STORAGE still
	// bounds the total.
	clientBytes := s.cfg.MaxReservedBytesPerClient
	if key != nil {
		if maxFileSize == 0 {
			clientBytes = 0
		} else if maxFileSize > clientBytes {
			clientBytes = maxFileSize
		}
	}
	reserved, err := s.store.ReserveStorage(r.Context(), uploadID, request.Size, s.reservationOwner(key, ip), store.ReservationLimits{
		TotalBytes:    s.cfg.MaxStorage,
		TotalFiles:    s.cfg.MaxFiles,
		ClientBytes:   clientBytes,
		ClientPending: s.cfg.MaxPendingUploadsPerClient,
	}, now, intentExpires)
	if err != nil {
		s.logger.Error("reserve upload storage", "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not reserve storage.")
		return
	}
	if !reserved {
		s.writeAPIError(w, r, http.StatusInsufficientStorage, "storage_full", "Storage maxed out or too many pending uploads — please try again later.")
		return
	}

	intent := store.UploadIntent{
		ID:              uploadID,
		ObjectKey:       objectKey,
		APIKeyID:        apiKeyID(key),
		OriginalName:    name,
		ContentType:     contentType,
		DeclaredSize:    request.Size,
		UploadTokenHash: tokenHash(uploadToken),
		DeleteTokenHash: tokenHash(deleteToken),
		PartSize:        partSize,
		PartCount:       partCount,
		State:           "pending",
		CreatedAt:       now,
		ExpiresAt:       intentExpires,
		URLEExpiresAt:   now.Add(s.cfg.UploadURLTTL),
	}
	if err := s.store.CreateUploadIntent(r.Context(), intent); err != nil {
		s.releaseReservationDetached(uploadID)
		s.logger.Error("create upload intent", "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not create an upload.")
		return
	}

	disposition := objects.AttachmentDisposition(name)
	response := uploadIntentDTO{
		UploadID:          uploadID,
		Mode:              "single",
		IntentExpiresAt:   intentExpires,
		ExpiresAt:         intentExpires,
		UploadToken:       uploadToken,
		CompleteURL:       s.cfg.PublicBaseURL + "/api/v1/uploads/" + uploadID + "/complete",
		AbortURL:          s.cfg.PublicBaseURL + "/api/v1/uploads/" + uploadID,
		DeleteToken:       deleteToken,
		DeleteTokenHeader: "X-Delete-Token",
		Warning:           "Upload directly to the signed URL, then call complete_url with the upload token. Keep delete_token private.",
	}
	if multipart {
		multipartID, err := s.objects.CreateMultipart(r.Context(), objectKey, contentType, disposition)
		if err != nil {
			s.logger.Error("create multipart upload", "upload_id", s.logID(uploadID), "error", err)
			_, _ = s.store.CloseUploadIntent(r.Context(), uploadID, "", "failed", s.now(), time.Time{})
			s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not create a multipart upload.")
			return
		}
		if err := s.store.SetUploadMultipartID(r.Context(), uploadID, multipartID); err != nil {
			if abortErr := s.abortMultipartObject(objectKey, multipartID); abortErr != nil {
				s.logger.Error("abort untracked multipart upload", "upload_id", s.logID(uploadID), "error", abortErr)
			}
			_, _ = s.store.CloseUploadIntent(r.Context(), uploadID, "", "failed", s.now(), time.Time{})
			s.logger.Error("save multipart upload id", "upload_id", s.logID(uploadID), "error", err)
			s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not create a multipart upload.")
			return
		}
		response.Mode = "multipart"
		response.PartSize = partSize
		response.PartCount = partCount
		response.Concurrency = s.cfg.MultipartConcurrency
		response.PartsURL = s.cfg.PublicBaseURL + "/api/v1/uploads/" + uploadID + "/parts"
		response.StatusURL = s.cfg.PublicBaseURL + "/api/v1/uploads/" + uploadID
		response.Warning = "Request part URLs, PUT each part, report its ETag, then call complete_url with the upload token. Keep delete_token private."
	} else {
		url, expiresAt, err := s.objects.PresignPut(r.Context(), objectKey, contentType, disposition, request.Size, s.cfg.UploadURLTTL)
		if err != nil {
			s.logger.Error("presign upload", "upload_id", s.logID(uploadID), "error", err)
			if _, closeErr := s.store.CloseUploadIntent(r.Context(), uploadID, "", "failed", s.now(), time.Time{}); closeErr != nil {
				s.logger.Error("close failed upload intent", "upload_id", s.logID(uploadID), "error", closeErr)
			}
			s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not create an upload URL.")
			return
		}
		response.URL = url
		response.Method = http.MethodPut
		response.Headers = map[string]string{
			"Content-Type":        contentType,
			"Content-Disposition": disposition,
		}
		response.ExpiresAt = expiresAt
	}
	w.Header().Set("Location", response.CompleteURL)
	s.writeJSON(w, http.StatusCreated, response)
}

func validMultipartParts(intent store.UploadIntent, parts []store.UploadPart) bool {
	if len(parts) != intent.PartCount || intent.PartCount < 1 || intent.PartSize <= 0 {
		return false
	}
	for i, part := range parts {
		if part.PartNumber != i+1 || part.ETag == "" || part.Size != expectedPartSize(intent, part.PartNumber) {
			return false
		}
	}
	return true
}

func expectedPartSize(intent store.UploadIntent, partNumber int) int64 {
	if partNumber < 1 || partNumber > intent.PartCount {
		return 0
	}
	if partNumber < intent.PartCount {
		return intent.PartSize
	}
	return intent.DeclaredSize - int64(intent.PartCount-1)*intent.PartSize
}

func providerPartsMatch(intent store.UploadIntent, reported []store.UploadPart, provider []objects.MultipartPartInfo) bool {
	if len(reported) != len(provider) {
		return false
	}
	for i, part := range reported {
		actual := provider[i]
		if actual.PartNumber != int32(part.PartNumber) || actual.Size != expectedPartSize(intent, part.PartNumber) ||
			strings.Trim(actual.ETag, `"`) != strings.Trim(part.ETag, `"`) {
			return false
		}
	}
	return true
}

// providerPartsWithinDeclaredBounds is the early-audit predicate used when
// MULTIPART_SIGN_PART_LENGTH is disabled. Smaller/incomplete parts may still
// be uploaded, but no provider-listed part may be for an unknown number or
// larger than the part size reserved for that number.
func providerPartsWithinDeclaredBounds(intent store.UploadIntent, provider []objects.MultipartPartInfo) bool {
	if intent.PartCount < 1 || intent.PartSize <= 0 {
		return false
	}
	for _, part := range provider {
		position := int(part.PartNumber)
		if position < 1 || position > intent.PartCount || part.Size <= 0 || part.Size > expectedPartSize(intent, position) {
			return false
		}
	}
	return true
}

func (s *Server) headForCompletion(ctx context.Context, key string) (objects.ObjectInfo, error) {
	callCtx, cancel := context.WithTimeout(ctx, completionStorageCallTimeout)
	defer cancel()
	return s.objects.Head(callCtx, key)
}

func (s *Server) listPartsForCompletion(ctx context.Context, key, uploadID string) ([]objects.MultipartPartInfo, error) {
	callCtx, cancel := context.WithTimeout(ctx, completionStorageCallTimeout)
	defer cancel()
	return s.objects.ListParts(callCtx, key, uploadID)
}

func (s *Server) completeMultipartForCompletion(ctx context.Context, key, uploadID string, parts []objects.MultipartPart) error {
	callCtx, cancel := context.WithTimeout(ctx, completionStorageCallTimeout)
	defer cancel()
	return s.objects.CompleteMultipart(callCtx, key, uploadID, parts)
}

func (s *Server) copyForCompletion(ctx context.Context, srcKey, dstKey, contentType, contentDisposition, sourceETag string) error {
	callCtx, cancel := context.WithTimeout(ctx, completionStorageCallTimeout)
	defer cancel()
	return s.objects.Copy(callCtx, srcKey, dstKey, contentType, contentDisposition, sourceETag)
}

func (s *Server) multipartPartSize(size int64) int64 {
	partSize := s.cfg.MultipartPartSize
	if partSize <= 0 {
		partSize = config.MinMultipartPartSize
	}
	minPartSize := (size + int64(config.MaxMultipartParts) - 1) / int64(config.MaxMultipartParts)
	if partSize < minPartSize {
		partSize = minPartSize
	}
	if partSize < 1 {
		partSize = 1
	}
	return partSize
}

func (s *Server) uploadRateLimit(w http.ResponseWriter, r *http.Request, key string, limit int, window time.Duration) bool {
	allowed, retry := s.limiter.allow(key, limit, window)
	if allowed {
		return true
	}
	w.Header().Set("Retry-After", retryString(retry))
	s.writeAPIError(w, r, http.StatusTooManyRequests, "rate_limited", "Too many upload requests. Try again shortly.")
	return false
}

func (s *Server) handleCompleteUpload(w http.ResponseWriter, r *http.Request) {
	if !s.uploadRateLimit(w, r, "uploadcontrol:"+s.clientIP(r), 600, time.Minute) {
		return
	}
	intent, ok := s.authenticateUploadIntent(w, r)
	if !ok {
		return
	}
	if !s.uploadRateLimit(w, r, "uploadcomplete:"+intent.ID+":"+s.clientIP(r), 20, time.Minute) {
		return
	}
	if !s.acquireCompletion() {
		w.Header().Set("Retry-After", "5")
		s.writeAPIError(w, r, http.StatusTooManyRequests, "completion_busy", "Too many uploads are finalizing. Retry completion shortly.")
		return
	}
	defer s.releaseCompletion()

	// Finalization can outlive proxy/server write timeouts and must survive a
	// client disconnect. The operation is idempotent, so a client that gives up
	// can safely retry completion.
	completionCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if requestID := requestIDFromContext(r.Context()); requestID != "" {
		completionCtx = context.WithValue(completionCtx, requestIDKey, requestID)
	}
	r = r.WithContext(completionCtx)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	switch intent.State {
	case "committed":
		if intent.FileID == nil {
			s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "The upload was committed but its file link is missing.")
			return
		}
		file, err := s.store.FileByID(r.Context(), *intent.FileID)
		if err != nil {
			s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "The upload was committed but its file record is unavailable.")
			return
		}
		s.writeJSON(w, http.StatusOK, completeUploadDTO{UploadID: intent.ID, File: s.fileDTO(file)})
		return
	case "aborted", "expired", "failed":
		s.writeAPIError(w, r, http.StatusGone, "upload_closed", "This upload is no longer pending.")
		return
	}
	if intent.Claim != "" {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "Another completion, abort, or expiry is already in progress. Retry shortly.")
		return
	}

	now := s.now().UTC()
	if !intent.ExpiresAt.After(now) {
		s.expireUploadIntent(r.Context(), intent)
		s.writeAPIError(w, r, http.StatusGone, "upload_expired", "The upload window expired. The temporary object has been deleted.")
		return
	}

	claimed, err := s.store.ClaimUploadIntent(r.Context(), intent.ID, claimCompleting, now)
	if err != nil {
		s.logger.Error("claim upload completion", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not claim the upload for completion.")
		return
	}
	if !claimed {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "Another completion, abort, or expiry is already in progress. Retry shortly.")
		return
	}
	committed := false
	defer func() {
		if !committed {
			s.releaseUploadClaim(intent.ID, claimCompleting)
		}
	}()

	maxFileSize, retention, err := s.keyLimitsForID(r.Context(), intent.APIKeyID)
	if err != nil {
		if errors.Is(err, errUploadKeyUnavailable) {
			s.failUploadIntent(intent, "The upload's user hash was revoked, unapproved, or removed.")
			s.writeAPIError(w, r, http.StatusForbidden, "upload_not_allowed", "The upload's user hash is no longer allowed to upload.")
			return
		}
		s.logger.Error("read user hash limits", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not read the user hash limits.")
		return
	}

	if intent.MultipartUploadID != "" {
		parts, err := s.store.UploadParts(r.Context(), intent.ID)
		if err != nil {
			s.logger.Error("list upload parts", "upload_id", s.logID(intent.ID), "error", err)
			s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not read the uploaded parts.")
			return
		}
		if !validMultipartParts(intent, parts) {
			s.writeAPIError(w, r, http.StatusConflict, "upload_parts_incomplete", "Upload all parts from 1 through part_count and report each ETag before completing.")
			return
		}
		completedParts := make([]objects.MultipartPart, 0, len(parts))
		for _, part := range parts {
			completedParts = append(completedParts, objects.MultipartPart{
				PartNumber: int32(part.PartNumber),
				ETag:       part.ETag,
			})
		}
		if _, err := s.headForCompletion(r.Context(), intent.ObjectKey); errors.Is(err, objects.ErrNotFound) {
			providerParts, listErr := s.listPartsForCompletion(r.Context(), intent.ObjectKey, intent.MultipartUploadID)
			if listErr != nil {
				if errors.Is(listErr, objects.ErrNoSuchUpload) {
					if _, headErr := s.headForCompletion(r.Context(), intent.ObjectKey); headErr == nil {
						// Another completion won the race.
					} else {
						s.logger.Error("list multipart parts", "upload_id", s.logID(intent.ID), "error", listErr)
						s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not verify the multipart parts.")
						return
					}
				} else {
					s.logger.Error("list multipart parts", "upload_id", s.logID(intent.ID), "error", listErr)
					s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not verify the multipart parts.")
					return
				}
			} else if !providerPartsMatch(intent, parts, providerParts) {
				s.failUploadIntent(intent, "Provider part sizes or ETags did not match the declared parts.")
				s.writeAPIError(w, r, http.StatusRequestEntityTooLarge, "part_size_mismatch", "A multipart part does not match its declared size.")
				return
			}
			if err := s.completeMultipartForCompletion(r.Context(), intent.ObjectKey, intent.MultipartUploadID, completedParts); err != nil {
				// A retry can race a completion that already succeeded. If the
				// staging object now exists, continue with the common checks.
				if _, headErr := s.headForCompletion(r.Context(), intent.ObjectKey); headErr != nil {
					s.logger.Error("complete multipart upload", "upload_id", s.logID(intent.ID), "error", err)
					s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not complete the multipart upload. Retry completion.")
					return
				}
			}
		} else if err != nil {
			s.logger.Error("head multipart staging object", "upload_id", s.logID(intent.ID), "error", err)
			s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not verify the multipart upload.")
			return
		}
	}

	info, err := s.headForCompletion(r.Context(), intent.ObjectKey)
	if err != nil {
		if errors.Is(err, objects.ErrNotFound) {
			s.writeAPIError(w, r, http.StatusConflict, "upload_missing", "The object has not reached storage yet. Retry completion after the PUT finishes.")
			return
		}
		s.logger.Error("head uploaded object", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not verify the uploaded object.")
		return
	}
	switch {
	case info.Size <= 0:
		s.failUploadIntent(intent, "Uploaded object is empty.")
		s.writeAPIError(w, r, http.StatusBadRequest, "empty_file", "The uploaded object is empty.")
		return
	case info.Size != intent.DeclaredSize:
		s.failUploadIntent(intent, "Uploaded object size does not match the declared size.")
		s.writeAPIError(w, r, http.StatusRequestEntityTooLarge, "file_size_mismatch", "The uploaded object size does not match the declared size.")
		return
	case maxFileSize > 0 && info.Size > maxFileSize:
		s.failUploadIntent(intent, "Uploaded object exceeds the user hash per-file cap.")
		s.writeAPIError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "The uploaded object exceeds the per-file limit for this user hash.")
		return
	}

	liveKey := intent.ObjectKey
	if intent.MultipartUploadID == "" {
		liveKey, err = s.newLiveObjectKey()
		if err != nil {
			s.logger.Error("generate live object key", "upload_id", s.logID(intent.ID), "error", err)
			s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not finalize the uploaded file.")
			return
		}
		if err := s.copyForCompletion(
			r.Context(),
			intent.ObjectKey,
			liveKey,
			intent.ContentType,
			objects.AttachmentDisposition(intent.OriginalName),
			info.ETag,
		); err != nil {
			// Another completion may have committed the intent while this one was
			// copying. Return the committed file instead of failing the retry.
			if existing, ok := s.committedFile(r.Context(), intent.ID); ok {
				s.writeJSON(w, http.StatusOK, completeUploadDTO{UploadID: intent.ID, File: s.fileDTO(existing)})
				committed = true
				return
			}
			if errors.Is(err, objects.ErrPreconditionFailed) {
				s.failUploadIntent(intent, "Staging object changed between verification and copy.")
				s.writeAPIError(w, r, http.StatusConflict, "upload_changed", "The uploaded object changed during finalization. Upload it again.")
				return
			}
			s.logger.Error("copy uploaded object", "upload_id", s.logID(intent.ID), "error", err)
			s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not finalize the uploaded object. Retry completion.")
			return
		}
	}

	completedAt := s.now().UTC()
	retentionSeconds := int64(retention / time.Second)
	expiresAt := neverExpires
	if retention > 0 {
		expiresAt = completedAt.Add(time.Duration(retentionSeconds) * time.Second)
	}
	file := store.File{
		ID:               intent.ID,
		ObjectKey:        liveKey,
		APIKeyID:         intent.APIKeyID,
		OriginalName:     intent.OriginalName,
		ContentType:      intent.ContentType,
		Size:             info.Size,
		DeleteTokenHash:  intent.DeleteTokenHash,
		CreatedAt:        completedAt,
		ExpiresAt:        expiresAt,
		RetentionSeconds: &retentionSeconds,
	}
	if err := s.store.CommitUploadIntent(r.Context(), intent.ID, file, completedAt, s.stagingHoldUntil(intent)); err != nil {
		// A commit error can be ambiguous on an embedded database. If the row
		// is present, keep the live object and return it instead of deleting it.
		if existing, ok := s.committedFile(r.Context(), intent.ID); ok {
			if existing.ObjectKey != liveKey {
				s.deleteObjectBestEffort(liveKey, "delete duplicate live object")
			}
			s.writeJSON(w, http.StatusOK, completeUploadDTO{UploadID: intent.ID, File: s.fileDTO(existing)})
			committed = true
			return
		}
		if liveKey != intent.ObjectKey {
			s.deleteObjectBestEffort(liveKey, "delete uncommitted live object")
		}
		switch {
		case errors.Is(err, store.ErrUploadIntentState):
			s.writeAPIError(w, r, http.StatusConflict, "upload_closed", "The upload is no longer pending.")
		case errors.Is(err, store.ErrReservationMissing):
			s.deleteObjectBestEffort(intent.ObjectKey, "delete staging object after missing reservation")
			_, _ = s.store.CloseUploadIntent(context.Background(), intent.ID, claimCompleting, "failed", s.now(), time.Time{})
			s.logger.Warn("upload reservation missing at completion", "upload_id", s.logID(intent.ID))
			s.writeAPIError(w, r, http.StatusGone, "upload_expired", "The upload reservation is no longer valid.")
		default:
			s.logger.Error("commit upload intent", "upload_id", s.logID(intent.ID), "error", err)
			s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not commit the uploaded file.")
		}
		return
	}

	committed = true
	if liveKey != intent.ObjectKey {
		s.deleteObjectBestEffort(intent.ObjectKey, "delete staging object after commit")
	}
	s.writeJSON(w, http.StatusCreated, completeUploadDTO{UploadID: intent.ID, File: s.fileDTO(file)})
}

// rejectUnavailableUploadOwner closes a pending upload when its owning user
// hash was revoked, is no longer approved in restricted mode, or was removed.
// It claims the intent before aborting/refunding. Abort itself only uses the
// upload token and is intentionally not gated by this check.
func (s *Server) rejectUnavailableUploadOwner(w http.ResponseWriter, r *http.Request, intent store.UploadIntent) bool {
	if intent.APIKeyID == nil {
		return false
	}
	if _, _, err := s.keyLimitsForID(r.Context(), intent.APIKeyID); err == nil {
		return false
	} else if !errors.Is(err, errUploadKeyUnavailable) {
		s.logger.Error("recheck upload user hash", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not verify the upload's user hash.")
		return true
	}
	claimed, err := s.store.ClaimUploadIntent(r.Context(), intent.ID, claimExpiring, s.now())
	if err != nil {
		s.logger.Error("claim denied upload", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not close the upload.")
		return true
	}
	if !claimed {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "Another completion, abort, or expiry is already in progress. Retry shortly.")
		return true
	}
	s.failUploadIntentWithClaim(intent, claimExpiring, "The upload's user hash was revoked, unapproved, or removed.")
	s.writeAPIError(w, r, http.StatusForbidden, "upload_not_allowed", "The upload's user hash is no longer allowed to upload.")
	return true
}

func (s *Server) handleUploadStatus(w http.ResponseWriter, r *http.Request) {
	if !s.uploadRateLimit(w, r, "uploadcontrol:"+s.clientIP(r), 600, time.Minute) {
		return
	}
	intent, ok := s.authenticateUploadIntent(w, r)
	if !ok {
		return
	}
	if !s.uploadRateLimit(w, r, "uploadstatus:"+intent.ID+":"+s.clientIP(r), 120, time.Minute) {
		return
	}
	if intent.State != "pending" && intent.State != "committed" {
		s.writeAPIError(w, r, http.StatusGone, "upload_closed", "This upload is no longer available.")
		return
	}
	if intent.Claim != "" {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "This upload is finalizing. Retry shortly.")
		return
	}
	if intent.State == "pending" && s.rejectUnavailableUploadOwner(w, r, intent) {
		return
	}
	if intent.State == "pending" && !intent.ExpiresAt.After(s.now().UTC()) {
		s.expireUploadIntent(r.Context(), intent)
		s.writeAPIError(w, r, http.StatusGone, "upload_expired", "The upload window expired.")
		return
	}
	completed := make([]int, 0)
	if intent.MultipartUploadID != "" {
		parts, err := s.store.UploadParts(r.Context(), intent.ID)
		if err != nil {
			s.logger.Error("list upload parts for status", "upload_id", s.logID(intent.ID), "error", err)
			s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not read upload parts.")
			return
		}
		for _, part := range parts {
			completed = append(completed, part.PartNumber)
		}
	}
	mode := "single"
	partsURL := ""
	if intent.MultipartUploadID != "" {
		mode = "multipart"
		partsURL = s.cfg.PublicBaseURL + "/api/v1/uploads/" + intent.ID + "/parts"
	}
	s.writeJSON(w, http.StatusOK, uploadStatusDTO{
		UploadID:       intent.ID,
		Mode:           mode,
		State:          intent.State,
		PartSize:       intent.PartSize,
		PartCount:      intent.PartCount,
		Concurrency:    s.cfg.MultipartConcurrency,
		CompletedParts: completed,
		ExpiresAt:      intent.ExpiresAt,
		CompleteURL:    s.cfg.PublicBaseURL + "/api/v1/uploads/" + intent.ID + "/complete",
		AbortURL:       s.cfg.PublicBaseURL + "/api/v1/uploads/" + intent.ID,
		PartsURL:       partsURL,
	})
}

func (s *Server) handleUploadPartURLs(w http.ResponseWriter, r *http.Request) {
	if !s.uploadRateLimit(w, r, "uploadparturl-ip:"+s.clientIP(r), 3000, time.Minute) {
		return
	}
	intent, ok := s.authenticateUploadIntent(w, r)
	if !ok {
		return
	}
	if intent.State != "pending" {
		s.writeAPIError(w, r, http.StatusGone, "upload_closed", "This upload is no longer pending.")
		return
	}
	if intent.Claim != "" {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "This upload is finalizing. Retry shortly.")
		return
	}
	if s.rejectUnavailableUploadOwner(w, r, intent) {
		return
	}
	partURLBudget := intent.PartCount*2 + 200
	if !s.uploadRateLimit(w, r, "uploadparturl:"+intent.ID+":"+s.clientIP(r), partURLBudget, 10*time.Minute) {
		return
	}
	if !intent.ExpiresAt.After(s.now().UTC()) {
		s.expireUploadIntent(r.Context(), intent)
		s.writeAPIError(w, r, http.StatusGone, "upload_expired", "The upload window expired.")
		return
	}
	if intent.MultipartUploadID == "" {
		s.writeAPIError(w, r, http.StatusBadRequest, "not_multipart", "This upload does not use multipart parts.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var request struct {
		PartNumbers []int `json:"part_numbers"`
	}
	if err := decodeJSONStrict(r.Body, &request); err != nil {
		s.writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "A JSON body with part_numbers is required.")
		return
	}
	if len(request.PartNumbers) == 0 || len(request.PartNumbers) > 100 {
		s.writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "Request between 1 and 100 part URLs at a time.")
		return
	}
	seen := make(map[int]struct{}, len(request.PartNumbers))
	response := uploadPartURLsDTO{Parts: make([]uploadPartURLDTO, 0, len(request.PartNumbers))}
	for _, partNumber := range request.PartNumbers {
		if partNumber < 1 || partNumber > intent.PartCount {
			s.writeAPIError(w, r, http.StatusBadRequest, "invalid_part", "Part number is outside this upload.")
			return
		}
		if _, duplicate := seen[partNumber]; duplicate {
			continue
		}
		seen[partNumber] = struct{}{}
		expectedSize := int64(0)
		if s.cfg.MultipartSignPartLength {
			expectedSize = expectedPartSize(intent, partNumber)
		}
		url, expiresAt, err := s.objects.PresignUploadPart(r.Context(), intent.ObjectKey, intent.MultipartUploadID, partNumber, expectedSize, s.cfg.UploadURLTTL)
		if err != nil {
			s.logger.Error("presign upload part", "upload_id", s.logID(intent.ID), "part", partNumber, "error", err)
			s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not create a part URL.")
			return
		}
		response.Parts = append(response.Parts, uploadPartURLDTO{
			PartNumber: partNumber,
			URL:        url,
			ExpiresAt:  expiresAt,
		})
	}
	s.writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleUploadPartReport(w http.ResponseWriter, r *http.Request) {
	if !s.uploadRateLimit(w, r, "uploadpartreport-ip:"+s.clientIP(r), 3000, time.Minute) {
		return
	}
	intent, ok := s.authenticateUploadIntent(w, r)
	if !ok {
		return
	}
	if intent.State != "pending" {
		s.writeAPIError(w, r, http.StatusGone, "upload_closed", "This upload is no longer pending.")
		return
	}
	if intent.Claim != "" {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "This upload is finalizing. Retry shortly.")
		return
	}
	if s.rejectUnavailableUploadOwner(w, r, intent) {
		return
	}
	reportBudget := intent.PartCount*3 + 100
	if !s.uploadRateLimit(w, r, "uploadpartreport:"+intent.ID+":"+s.clientIP(r), reportBudget, 10*time.Minute) {
		return
	}
	if !intent.ExpiresAt.After(s.now().UTC()) {
		s.expireUploadIntent(r.Context(), intent)
		s.writeAPIError(w, r, http.StatusGone, "upload_expired", "The upload window expired.")
		return
	}
	if intent.MultipartUploadID == "" {
		s.writeAPIError(w, r, http.StatusBadRequest, "not_multipart", "This upload does not use multipart parts.")
		return
	}
	partNumber, err := strconv.Atoi(r.PathValue("part"))
	if err != nil || partNumber < 1 || partNumber > intent.PartCount {
		s.writeAPIError(w, r, http.StatusBadRequest, "invalid_part", "Part number is outside this upload.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var request struct {
		ETag string `json:"etag"`
		Size int64  `json:"size"`
	}
	if err := decodeJSONStrict(r.Body, &request); err != nil {
		s.writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "A JSON body with etag and size is required.")
		return
	}
	request.ETag = strings.TrimSpace(request.ETag)
	if !validETag(request.ETag) {
		s.writeAPIError(w, r, http.StatusBadRequest, "invalid_etag", "The part ETag is invalid.")
		return
	}
	if request.Size != expectedPartSize(intent, partNumber) {
		s.writeAPIError(w, r, http.StatusBadRequest, "invalid_part_size", "The part size does not match the expected size.")
		return
	}
	if err := s.store.SaveUploadPart(r.Context(), intent.ID, partNumber, request.ETag, request.Size, s.now()); err != nil {
		s.logger.Error("save upload part", "upload_id", s.logID(intent.ID), "part", partNumber, "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not record the uploaded part.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func validETag(value string) bool {
	if value == "" || len(value) > 256 {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (s *Server) abortMultipartObject(key, uploadID string) error {
	if uploadID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.objects.AbortMultipart(ctx, key, uploadID); err != nil {
		return fmt.Errorf("abort multipart upload: %w", err)
	}
	return nil
}

func (s *Server) newLiveObjectKey() (string, error) {
	token, err := randomToken(16)
	if err != nil {
		return "", err
	}
	return s.cfg.S3.Prefix + "objects/" + token, nil
}

func (s *Server) committedFile(ctx context.Context, intentID string) (store.File, bool) {
	reloaded, err := s.store.UploadIntentByID(ctx, intentID)
	if err != nil || reloaded.State != "committed" || reloaded.FileID == nil {
		return store.File{}, false
	}
	file, err := s.store.FileByID(ctx, *reloaded.FileID)
	if err != nil {
		return store.File{}, false
	}
	return file, true
}

func (s *Server) deleteObjectBestEffort(key, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.objects.Delete(ctx, key); err != nil {
		s.logger.Warn(reason, "key", key, "error", err)
	}
}

// reservationOwner namespaces quota accounting. Only admin-approved hashes get
// an independent bucket; self-service and anonymous uploads share the network
// owner. Otherwise anyone can mint a fresh hash and reserve another full quota
// without uploading a byte.
func (s *Server) reservationOwner(key *store.APIKey, ip string) string {
	if key != nil && key.Approved {
		return "key:" + key.ID
	}
	mac := hmac.New(sha256.New, s.cfg.SessionSecret)
	_, _ = mac.Write([]byte(ip))
	return "ip:" + hex.EncodeToString(mac.Sum(nil)[:16])
}

func (s *Server) handleAbortUpload(w http.ResponseWriter, r *http.Request) {
	if !s.uploadRateLimit(w, r, "uploadcontrol:"+s.clientIP(r), 600, time.Minute) {
		return
	}
	intent, ok := s.authenticateUploadIntent(w, r)
	if !ok {
		return
	}
	if !s.uploadRateLimit(w, r, "uploadabort:"+intent.ID+":"+s.clientIP(r), 20, time.Minute) {
		return
	}
	switch intent.State {
	case "committed":
		s.writeAPIError(w, r, http.StatusConflict, "already_committed", "This upload has already been committed.")
		return
	case "aborted", "expired", "failed":
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if intent.Claim != "" {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "A completion or expiry is already in progress. Retry shortly.")
		return
	}

	claimed, err := s.store.ClaimUploadIntent(r.Context(), intent.ID, claimAborting, s.now())
	if err != nil {
		s.logger.Error("claim upload abort", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not claim the upload for abort.")
		return
	}
	if !claimed {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "A completion or expiry is already in progress. Retry shortly.")
		return
	}
	closed := false
	defer func() {
		if !closed {
			s.releaseUploadClaim(intent.ID, claimAborting)
		}
	}()

	if err := s.abortMultipartObject(intent.ObjectKey, intent.MultipartUploadID); err != nil {
		s.logger.Error("abort multipart upload", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not abort the multipart upload. Retry the abort.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.objects.Delete(ctx, intent.ObjectKey); err != nil {
		s.logger.Error("delete aborted upload object", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusBadGateway, "storage_error", "Could not remove the uploaded object. Retry the abort.")
		return
	}
	closed, err = s.store.CloseUploadIntent(r.Context(), intent.ID, claimAborting, "aborted", s.now(), s.stagingHoldUntil(intent))
	if err != nil {
		s.logger.Error("close aborted upload", "upload_id", s.logID(intent.ID), "error", err)
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not close the upload.")
		return
	}
	if !closed {
		s.writeAPIError(w, r, http.StatusConflict, "upload_busy", "The upload changed while it was being aborted. Reload its status.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) authenticateUploadIntent(w http.ResponseWriter, r *http.Request) (store.UploadIntent, bool) {
	token := r.Header.Get(uploadTokenHeader)
	if token == "" || len(token) > 256 {
		s.writeAPIError(w, r, http.StatusUnauthorized, "unauthorized", "The upload token is required.")
		return store.UploadIntent{}, false
	}
	intent, err := s.store.UploadIntentByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.writeAPIError(w, r, http.StatusNotFound, "not_found", "Upload not found.")
			return store.UploadIntent{}, false
		}
		s.writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Could not read the upload.")
		return store.UploadIntent{}, false
	}
	if !hashEquals(tokenHash(token), intent.UploadTokenHash) {
		s.writeAPIError(w, r, http.StatusForbidden, "forbidden", "The upload token is invalid.")
		return store.UploadIntent{}, false
	}
	return intent, true
}

func (s *Server) expireUploadIntent(ctx context.Context, intent store.UploadIntent) {
	claimed, err := s.store.ClaimUploadIntent(ctx, intent.ID, claimExpiring, s.now())
	if err != nil {
		s.logger.Error("claim expired upload", "upload_id", s.logID(intent.ID), "error", err)
		return
	}
	if !claimed {
		return
	}
	deleteCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.abortMultipartObject(intent.ObjectKey, intent.MultipartUploadID); err != nil {
		s.logger.Error("abort expired multipart upload", "upload_id", s.logID(intent.ID), "error", err)
		s.releaseUploadClaim(intent.ID, claimExpiring)
		return
	}
	if err := s.objects.Delete(deleteCtx, intent.ObjectKey); err != nil {
		s.logger.Error("delete expired upload object", "upload_id", s.logID(intent.ID), "error", err)
		s.releaseUploadClaim(intent.ID, claimExpiring)
		return
	}
	closed, err := s.store.CloseUploadIntent(deleteCtx, intent.ID, claimExpiring, "expired", s.now(), s.stagingHoldUntil(intent))
	if err != nil {
		s.logger.Error("close expired upload", "upload_id", s.logID(intent.ID), "error", err)
		s.releaseUploadClaim(intent.ID, claimExpiring)
		return
	}
	if !closed {
		s.releaseUploadClaim(intent.ID, claimExpiring)
	}
}

func (s *Server) failUploadIntent(intent store.UploadIntent, reason string) {
	s.failUploadIntentWithClaim(intent, claimCompleting, reason)
}

func (s *Server) failUploadIntentWithClaim(intent store.UploadIntent, claim, reason string) {
	s.logger.Warn("upload failed verification", "upload_id", s.logID(intent.ID), "reason", reason)
	deleteCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.abortMultipartObject(intent.ObjectKey, intent.MultipartUploadID); err != nil {
		s.logger.Error("abort failed multipart upload", "upload_id", s.logID(intent.ID), "error", err)
		s.releaseUploadClaim(intent.ID, claim)
		return
	}
	if err := s.objects.Delete(deleteCtx, intent.ObjectKey); err != nil {
		s.logger.Error("delete failed upload object", "upload_id", s.logID(intent.ID), "error", err)
		s.releaseUploadClaim(intent.ID, claim)
		return
	}
	closed, err := s.store.CloseUploadIntent(deleteCtx, intent.ID, claim, "failed", s.now(), s.stagingHoldUntil(intent))
	if err != nil {
		s.logger.Error("close failed upload", "upload_id", s.logID(intent.ID), "error", err)
		s.releaseUploadClaim(intent.ID, claim)
		return
	}
	if !closed {
		s.releaseUploadClaim(intent.ID, claim)
	}
}

func apiKeyID(key *store.APIKey) *string {
	if key == nil {
		return nil
	}
	id := key.ID
	return &id
}
