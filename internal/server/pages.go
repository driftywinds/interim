package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"time"

	"github.com/driftywinds/interim/internal/store"
	"github.com/driftywinds/interim/internal/units"
)

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	status, err := s.status(r.Context())
	if err != nil {
		s.logger.Error("home status", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "Storage unavailable", "The storage status could not be read. Please try again.")
		return
	}
	page := s.basePage(r, "Temporary file hosting", "home")
	if s.cfg.PublicUploadsEnabled {
		page.Description = fmt.Sprintf("interim is a temporary file host. Upload anonymously or with a user hash. Every file is permanently deleted after %s.", page.RetentionLabel)
	} else {
		page.Description = fmt.Sprintf("interim is a temporary file host. Uploads require an admin-approved user hash. Every file is permanently deleted after %s.", page.RetentionLabel)
	}
	s.render(w, r, http.StatusOK, "home", HomeView{PageData: page, Status: status})
}

func (s *Server) handleFilePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if allowed, retry := s.limiter.allow("file-read:"+s.clientIP(r), 120, time.Minute); !allowed {
		w.Header().Set("Retry-After", retryString(retry))
		s.renderError(w, r, http.StatusTooManyRequests, "Slow down", "Too many file requests were sent from this address. Try again shortly.")
		return
	}
	file, err := s.store.FileByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderError(w, r, http.StatusNotFound, "Not found", "That file does not exist, or its lifetime is already over.")
			return
		}
		s.logger.Error("file page", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "Something broke", "Could not read the file details.")
		return
	}
	if file.DeletingAt != nil {
		s.renderError(w, r, http.StatusNotFound, "Not found", "That file does not exist, or its lifetime is already over.")
		return
	}

	expired := !file.ExpiresAt.After(s.now())
	if expired {
		// Do not disclose the filename, size, or dates of an expired file.
		s.renderError(w, r, http.StatusGone, "Expired", "This file has been permanently deleted.")
		return
	}
	page := s.basePage(r, file.OriginalName, "")
	page.NoIndex = true
	retention := s.fileRetention(file)
	page.RetentionLabel = retentionLabel(retention)
	if retention <= 0 {
		page.RetentionLabel = "never"
		page.Description = fmt.Sprintf("Download %s from interim. This file does not expire.", file.OriginalName)
	} else {
		page.Description = fmt.Sprintf("Download %s from interim. Available for %s.", file.OriginalName, page.RetentionLabel)
	}
	if isBrowserPageNavigation(r) {
		if err := s.store.IncrementFileViews(r.Context(), file.ID); err != nil {
			s.logger.Warn("increment file views", "file_id", s.logID(file.ID), "error", err)
		} else {
			file.Views++
		}
	}
	hashes := fileHashes{}
	hashesUnavailable := false
	if s.cfg.FileHashingEnabled {
		hashes = fileHashes{MD5: file.MD5, SHA256: file.SHA256}
		hashesUnavailable = hashes.MD5 == "" || hashes.SHA256 == ""
		if hashesUnavailable && file.Size <= pageHashMaxBytes {
			hashCtx, cancel := context.WithTimeout(r.Context(), pageHashTimeout)
			computed, err := s.hashObject(hashCtx, file.ObjectKey)
			cancel()
			if err != nil {
				s.logger.Warn("hash file for page", "file_id", s.logID(file.ID), "error", err)
			} else {
				hashes = computed
				hashesUnavailable = false
				if err := s.store.SetFileHashes(r.Context(), file.ID, hashes.MD5, hashes.SHA256); err != nil {
					s.logger.Warn("save file hashes", "file_id", s.logID(file.ID), "error", err)
				}
			}
		}
	}
	view := FilePageView{
		PageData:          page,
		ID:                file.ID,
		Name:              file.OriginalName,
		Size:              file.Size,
		ContentType:       file.ContentType,
		CreatedAt:         file.CreatedAt,
		ExpiresAt:         file.ExpiresAt,
		MD5:               hashes.MD5,
		SHA256:            hashes.SHA256,
		HashesUnavailable: hashesUnavailable,
		ExpiresUnix:       file.ExpiresAt.Unix(),
		ExpiresIn:         expiresIn(file.ExpiresAt),
		NeverExpires:      neverExpiresAt(file.ExpiresAt),
		FileRetentionRule: s.retentionRule(retention),
		Views:             file.Views,
		LinkRequests:      file.Downloads,
		PageURL:           s.pageURL(file.ID),
		IsExpired:         expired,
	}
	status := http.StatusOK
	if expired {
		status = http.StatusGone
	}
	s.render(w, r, status, "file", view)
}

func (s *Server) handlePageDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	ip := s.clientIP(r)
	if allowed, retry := s.limiter.allow("download:"+ip, 120, 10*time.Minute); !allowed {
		w.Header().Set("Retry-After", retryString(retry))
		s.renderError(w, r, http.StatusTooManyRequests, "Slow down", "Too many downloads were requested from this address. Try again in a few minutes.")
		return
	}

	file, err := s.store.FileByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderError(w, r, http.StatusNotFound, "Not found", "That file does not exist.")
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, "Something broke", "Could not read the file details.")
		return
	}
	if file.DeletingAt != nil {
		s.renderError(w, r, http.StatusNotFound, "Not found", "That file does not exist.")
		return
	}
	if !file.ExpiresAt.After(s.now()) {
		s.renderError(w, r, http.StatusGone, "Expired", "This file has been permanently deleted.")
		return
	}
	file = s.retainOnDownload(r.Context(), file)

	url, _, err := s.downloadURL(r.Context(), file)
	if err != nil {
		s.logger.Error("create page download link", "file_id", s.logID(file.ID), "error", err)
		s.renderError(w, r, http.StatusBadGateway, "Download unavailable", "The storage provider did not return a download link. Please try again.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := s.store.IncrementFileDownloads(r.Context(), file.ID); err != nil {
		s.logger.Warn("increment file downloads", "file_id", s.logID(file.ID), "error", err)
	}
	http.Redirect(w, r, url, http.StatusSeeOther)
}

func (s *Server) handleAPIDocs(w http.ResponseWriter, r *http.Request) {
	page := s.basePage(r, "API", "api")
	page.Description = "interim API documentation, endpoints, auth, uploads, downloads, and OpenAPI specification."
	view := APIDocsView{
		PageData:         page,
		APIBase:          s.cfg.PublicBaseURL + "/api/v1",
		OpenAPIJSON:      s.cfg.PublicBaseURL + "/api/openapi.json",
		OpenAPIYAML:      s.cfg.PublicBaseURL + "/api/openapi.yaml",
		MaxFileSize:      units.FormatBytes(s.cfg.MaxFileSize),
		MaxStorage:       units.FormatBytes(s.cfg.MaxStorage),
		StorageUnlimited: s.cfg.MaxStorage == 0,
		PublicUploads:    s.cfg.PublicUploadsEnabled,
		MultipartEnabled: s.cfg.MultipartEnabled,
		DownloadTTL:      humanDuration(s.cfg.DownloadTTL),
		UploadURLTTL:     humanDuration(s.cfg.UploadURLTTL),
	}
	s.render(w, r, http.StatusOK, "api", view)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if allowed, retry := s.limiter.allow("health:"+s.clientIP(r), 60, time.Minute); !allowed {
		w.Header().Set("Retry-After", retryString(retry))
		s.writeJSON(w, http.StatusTooManyRequests, map[string]string{"status": "rate_limited"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	detail := !s.cfg.TrustProxy && s.loopbackRequest(r)
	if _, err := s.store.StorageUsage(ctx, s.now()); err != nil {
		body := map[string]string{"status": "error"}
		if detail {
			body["database"] = "unavailable"
		}
		s.writeJSON(w, http.StatusServiceUnavailable, body)
		return
	}
	if err := s.cachedStorageHealth(ctx); err != nil {
		body := map[string]string{"status": "error"}
		if detail {
			body["storage"] = "unavailable"
		}
		s.writeJSON(w, http.StatusServiceUnavailable, body)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) loopbackRequest(r *http.Request) bool {
	addr, err := netip.ParseAddr(remoteHost(r.RemoteAddr))
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

// cachedStorageHealth protects the public health endpoint from turning into an
// unbounded HeadBucket amplifier. The mutex is held across the probe so a burst
// arriving after the cache expires still results in one provider call.
func (s *Server) cachedStorageHealth(ctx context.Context) error {
	now := s.now()
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if !s.healthChecked.IsZero() && now.Sub(s.healthChecked) < 10*time.Second {
		return s.healthErr
	}

	err := s.objects.Health(ctx)
	s.healthChecked = now
	s.healthErr = err
	return err
}

func (s *Server) handleRobots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write([]byte("User-agent: *\nDisallow: /admin\nDisallow: /api/v1/keys\nDisallow: /f/\nAllow: /api\n"))
}

func isBrowserPageNavigation(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
}
