package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSelfServiceHashInheritsLiveInstanceLimits(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	env.server.cfg.MaxFileSize = 100
	env.server.cfg.Retention = 2 * time.Hour

	response, err := env.client.Post(env.http.URL+"/api/v1/keys", "application/json", bytes.NewBufferString(`{"name":"inherits"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var created struct {
		ID               string `json:"id"`
		UserHash         string `json:"user_hash"`
		MaxFileSizeBytes int64  `json:"max_file_size_bytes"`
		RetentionSeconds int64  `json:"retention_seconds"`
	}
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create self-service hash = %d", response.StatusCode)
	}
	if created.MaxFileSizeBytes != 100 || created.RetentionSeconds != 7200 {
		t.Fatalf("creation response limits = %d / %d, want effective 100 / 7200", created.MaxFileSizeBytes, created.RetentionSeconds)
	}
	key, err := env.store.APIKeyByID(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if key.MaxFileSize != -1 || key.RetentionSeconds != -1 {
		t.Fatalf("stored self-service limits = %d / %d, want inherit markers -1 / -1", key.MaxFileSize, key.RetentionSeconds)
	}

	first := env.upload(t, created.UserHash, "first.bin", make([]byte, 80))
	if first.Status != http.StatusCreated {
		t.Fatalf("upload under initial limits = %d: %s", first.Status, first.Body)
	}
	firstFile, err := env.store.FileByID(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if firstFile.RetentionSeconds == nil || *firstFile.RetentionSeconds != 7200 {
		t.Fatalf("first file retention snapshot = %v, want 7200", firstFile.RetentionSeconds)
	}

	env.server.cfg.MaxFileSize = 50
	env.server.cfg.Retention = time.Hour
	over := env.upload(t, created.UserHash, "over.bin", make([]byte, 60))
	if over.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("upload above tightened instance limit = %d: %s", over.Status, over.Body)
	}
	under := env.upload(t, created.UserHash, "under.bin", make([]byte, 40))
	if under.Status != http.StatusCreated {
		t.Fatalf("upload under tightened instance limit = %d: %s", under.Status, under.Body)
	}
	underFile, err := env.store.FileByID(context.Background(), under.ID)
	if err != nil {
		t.Fatal(err)
	}
	if underFile.RetentionSeconds == nil || *underFile.RetentionSeconds != 3600 {
		t.Fatalf("second file retention snapshot = %v, want 3600", underFile.RetentionSeconds)
	}

	keyResponse, keyBody := authenticatedAPIGet(t, env, "/api/v1/keys/me", created.UserHash)
	if keyResponse.StatusCode != http.StatusOK {
		t.Fatalf("key info = %d: %s", keyResponse.StatusCode, keyBody)
	}
	var info struct {
		MaxFileSizeBytes int64 `json:"max_file_size_bytes"`
		RetentionSeconds int64 `json:"retention_seconds"`
	}
	if err := json.Unmarshal([]byte(keyBody), &info); err != nil {
		t.Fatal(err)
	}
	if info.MaxFileSizeBytes != 50 || info.RetentionSeconds != 3600 {
		t.Fatalf("effective key info limits = %d / %d, want 50 / 3600", info.MaxFileSizeBytes, info.RetentionSeconds)
	}
}

func TestAdminCreatedHashInheritsUnlessExplicitlyPinned(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	env.server.cfg.MaxFileSize = 100
	env.server.cfg.Retention = 2 * time.Hour
	env.setupAdmin(t)

	status, adminBody := getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin page = %d", status)
	}
	csrf := extractCSRF(t, adminBody)
	response, err := env.client.PostForm(env.http.URL+"/admin/keys/create", url.Values{
		"csrf_token": {csrf},
		"name":       {"inherits"},
	})
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("create inheriting admin hash = %d", response.StatusCode)
	}
	status, adminBody = getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin page after inheriting create = %d", status)
	}
	match := newKeyPattern.FindStringSubmatch(adminBody)
	if match == nil {
		t.Fatal("inheriting admin hash was not revealed")
	}
	inheritedHash := match[1]
	inheritedKey, err := env.store.APIKeyByHash(context.Background(), tokenHash(inheritedHash))
	if err != nil {
		t.Fatal(err)
	}
	if inheritedKey.MaxFileSize != -1 || inheritedKey.RetentionSeconds != -1 {
		t.Fatalf("blank admin create stored %d / %d, want inherit markers", inheritedKey.MaxFileSize, inheritedKey.RetentionSeconds)
	}
	if !strings.Contains(adminBody, `placeholder="inherit (100 B)"`) || !strings.Contains(adminBody, `placeholder="inherit (2h)"`) {
		t.Fatal("admin form does not advertise inherited limits")
	}

	csrf = extractCSRF(t, adminBody)
	response, err = env.client.PostForm(env.http.URL+"/admin/keys/create", url.Values{
		"csrf_token":    {csrf},
		"name":          {"pinned"},
		"max_file_size": {"20"},
		"retention":     {"1h"},
	})
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("create pinned admin hash = %d", response.StatusCode)
	}
	status, adminBody = getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin page after pinned create = %d", status)
	}
	match = newKeyPattern.FindStringSubmatch(adminBody)
	if match == nil {
		t.Fatal("pinned admin hash was not revealed")
	}
	pinnedHash := match[1]
	pinnedKey, err := env.store.APIKeyByHash(context.Background(), tokenHash(pinnedHash))
	if err != nil {
		t.Fatal(err)
	}
	if pinnedKey.MaxFileSize != 20 || pinnedKey.RetentionSeconds != 3600 {
		t.Fatalf("explicit admin limits = %d / %d, want 20 / 3600", pinnedKey.MaxFileSize, pinnedKey.RetentionSeconds)
	}

	env.server.cfg.MaxFileSize = 200
	env.server.cfg.Retention = 3 * time.Hour
	decodeKeyLimits := func(hash string) (int64, int64) {
		t.Helper()
		keyResponse, keyBody := authenticatedAPIGet(t, env, "/api/v1/keys/me", hash)
		if keyResponse.StatusCode != http.StatusOK {
			t.Fatalf("key info = %d: %s", keyResponse.StatusCode, keyBody)
		}
		var info struct {
			MaxFileSizeBytes int64 `json:"max_file_size_bytes"`
			RetentionSeconds int64 `json:"retention_seconds"`
		}
		if err := json.Unmarshal([]byte(keyBody), &info); err != nil {
			t.Fatal(err)
		}
		return info.MaxFileSizeBytes, info.RetentionSeconds
	}
	if maxSize, retention := decodeKeyLimits(inheritedHash); maxSize != 200 || retention != 10800 {
		t.Fatalf("inherited key after instance change = %d / %d, want 200 / 10800", maxSize, retention)
	}
	if maxSize, retention := decodeKeyLimits(pinnedHash); maxSize != 20 || retention != 3600 {
		t.Fatalf("pinned key after instance change = %d / %d, want 20 / 3600", maxSize, retention)
	}
}

func TestFileLimitOverrideRoundTrip(t *testing.T) {
	for _, limit := range []int64{-1, 0, 1025, 1500 << 20, 1 << 30} {
		input := fileLimitOverrideInput(limit)
		got, err := parseLimitFileSize(input, -1)
		if err != nil || got != limit {
			t.Errorf("limit %d rendered as %q parsed as %d, err=%v", limit, input, got, err)
		}
	}
}

func TestLimitOverrideInputsKeepInheritanceBlank(t *testing.T) {
	if got := fileLimitOverrideInput(-1); got != "" {
		t.Fatalf("inherited file size input = %q, want empty", got)
	}
	if got := fileLimitOverrideInput(0); got != "0" {
		t.Fatalf("unlimited file size input = %q, want 0", got)
	}
	if got := retentionSecondsOverrideInput(-1); got != "" {
		t.Fatalf("inherited retention input = %q, want empty", got)
	}
	if got := retentionSecondsOverrideInput(0); got != "0" {
		t.Fatalf("unlimited retention input = %q, want 0", got)
	}
	if got := retentionSecondsOverrideInput(3600); got != "1h" {
		t.Fatalf("explicit retention input = %q, want 1h", got)
	}
}
