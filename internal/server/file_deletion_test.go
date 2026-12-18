package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/driftywinds/interim/internal/store"
)

func TestUserDeleteClaimStaysHiddenAndJanitorRetries(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	result := env.upload(t, "", "claim-user.bin", []byte("delete me"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	file, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	env.fake.deleteErr = errors.New("storage unavailable")
	if code := env.deleteFile(t, result.ID, "", result.DeleteToken); code != http.StatusBadGateway {
		t.Fatalf("delete during storage failure = %d, want 502", code)
	}
	claimed, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.DeletingAt == nil {
		t.Fatal("failed delete did not leave a retryable deleting_at claim")
	}
	if !env.fake.exists(file.ObjectKey) {
		t.Fatal("storage object disappeared despite delete failure")
	}
	if status, _ := getBody(t, env.client, env.http.URL+"/api/v1/files/"+result.ID); status != http.StatusNotFound {
		t.Fatalf("metadata during delete claim = %d, want 404", status)
	}
	request, _ := http.NewRequest(http.MethodPost, env.http.URL+"/api/v1/files/"+result.ID+"/download", nil)
	response, err := env.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("download link during delete claim = %d, want 404", response.StatusCode)
	}
	if status, _ := getBody(t, env.client, env.http.URL+"/f/"+result.ID); status != http.StatusNotFound {
		t.Fatalf("file page during delete claim = %d, want 404", status)
	}

	env.fake.deleteErr = nil
	env.server.now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	env.server.MaintenanceOnce(context.Background())
	if _, err := env.store.FileByID(context.Background(), result.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("claimed file after janitor retry: %v", err)
	}
	if env.fake.exists(file.ObjectKey) {
		t.Fatal("janitor did not delete object for claimed file")
	}
}

func TestAdminBulkDeleteQueuesClaimsWithoutStorageCalls(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	env.setupAdmin(t)
	first := env.upload(t, "", "bulk-first.bin", []byte("first"))
	second := env.upload(t, "", "bulk-second.bin", []byte("second"))
	firstFile, err := env.store.FileByID(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	secondFile, err := env.store.FileByID(context.Background(), second.ID)
	if err != nil {
		t.Fatal(err)
	}
	env.fake.deleteErr = errors.New("admin request must not call storage")

	status, adminBody := getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin page = %d", status)
	}
	form := url.Values{"csrf_token": {extractCSRF(t, adminBody)}}
	form.Add("ids", first.ID)
	form.Add("ids", second.ID)
	form.Add("ids", first.ID)
	form.Add("ids", "missing-id")
	response, err := env.client.PostForm(env.http.URL+"/admin/files/delete", form)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin bulk queue status = %d, want 303", response.StatusCode)
	}
	for _, id := range []string{first.ID, second.ID} {
		file, err := env.store.FileByID(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if file.DeletingAt == nil {
			t.Fatalf("file %s was not marked for deletion", id)
		}
		if status, _ := getBody(t, env.client, env.http.URL+"/api/v1/files/"+id); status != http.StatusNotFound {
			t.Fatalf("claimed file metadata = %d, want 404", status)
		}
	}
	if !env.fake.exists(firstFile.ObjectKey) || !env.fake.exists(secondFile.ObjectKey) {
		t.Fatal("admin queue deleted a storage object during the request")
	}

	status, adminBody = getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK || bytes.Contains([]byte(adminBody), []byte("bulk-first.bin")) || bytes.Contains([]byte(adminBody), []byte("bulk-second.bin")) {
		t.Fatal("claimed files still shown as live in the admin table")
	}

	env.fake.deleteErr = nil
	env.server.now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	env.server.MaintenanceOnce(context.Background())
	if _, err := env.store.FileByID(context.Background(), first.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("first claimed file after janitor: %v", err)
	}
	if _, err := env.store.FileByID(context.Background(), second.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second claimed file after janitor: %v", err)
	}
	if env.fake.exists(firstFile.ObjectKey) || env.fake.exists(secondFile.ObjectKey) {
		t.Fatal("janitor did not delete queued admin objects")
	}
}

func TestResetForStartupPreservesFileDeletionClaims(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	result := env.upload(t, "", "restart-claim.bin", []byte("claim persists"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	if claimed, err := env.store.ClaimFileDeletion(context.Background(), result.ID, time.Now()); err != nil || !claimed {
		t.Fatalf("claim file deletion = %v, %v", claimed, err)
	}
	if err := env.store.ResetForStartup(context.Background()); err != nil {
		t.Fatal(err)
	}
	file, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if file.DeletingAt == nil {
		t.Fatal("ResetForStartup cleared an interrupted deletion claim")
	}
}

func TestExpiredFileDeletionStillWorks(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	result := env.upload(t, "", "expired-delete.bin", []byte("expire me"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	file, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	env.server.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	env.server.MaintenanceOnce(context.Background())
	if _, err := env.store.FileByID(context.Background(), result.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired file after cleanup: %v", err)
	}
	if env.fake.exists(file.ObjectKey) {
		t.Fatal("janitor did not delete expired object")
	}
}
