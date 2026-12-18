package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func multipartIntentForOwner(t *testing.T, env *testEnv, userHash string) uploadIntentDTO {
	t.Helper()
	env.server.cfg.MultipartEnabled = true
	env.server.cfg.MultipartThreshold = 1
	env.server.cfg.MultipartPartSize = 3
	status, body, intent := env.createIntent(t, userHash, "owner-change.bin", 7, "application/octet-stream")
	if status != http.StatusCreated {
		t.Fatalf("create multipart intent = %d: %s", status, body)
	}
	return intent
}

func requestPartURLs(t *testing.T, env *testEnv, intent uploadIntentDTO) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, env.http.URL+"/api/v1/uploads/"+intent.UploadID+"/parts",
		strings.NewReader(`{"part_numbers":[1]}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Upload-Token", intent.UploadToken)
	response, err := env.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}

func assertUploadFailedAndRefunded(t *testing.T, env *testEnv, intent uploadIntentDTO) {
	t.Helper()
	stored, err := env.store.UploadIntentByID(context.Background(), intent.UploadID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != "failed" {
		t.Fatalf("intent state = %q, want failed", stored.State)
	}
	if env.fake.multipartIDFor(stagingKey(intent.UploadID)) != "" {
		t.Fatal("invalid upload's provider multipart upload was not aborted")
	}
	usage, err := env.store.StorageUsage(context.Background(), env.server.now())
	if err != nil {
		t.Fatal(err)
	}
	if usage.Reserved != 0 {
		t.Fatalf("reservation after owner denial = %+v, want refunded", usage)
	}
}

func TestRevokedKeyBlocksPartURLsAndRefunds(t *testing.T) {
	env := newTestEnv(t, 20<<20, 20)
	keyID, userHash := env.createKey(t)
	intent := multipartIntentForOwner(t, env, userHash)
	if err := env.store.SetAPIKeyDisabled(context.Background(), keyID, true); err != nil {
		t.Fatal(err)
	}
	status, body := requestPartURLs(t, env, intent)
	if status != http.StatusForbidden || !strings.Contains(body, `"upload_not_allowed"`) {
		t.Fatalf("part URLs for revoked key = %d: %s", status, body)
	}
	assertUploadFailedAndRefunded(t, env, intent)
}

func TestRevokedKeyBlocksPartReportAndRefunds(t *testing.T) {
	env := newTestEnv(t, 20<<20, 20)
	keyID, userHash := env.createKey(t)
	intent := multipartIntentForOwner(t, env, userHash)
	multipartID := env.fake.multipartIDFor(stagingKey(intent.UploadID))
	etag := env.fake.putPart(multipartID, 1, []byte("abc"))
	if etag == "" {
		t.Fatal("failed to stage part")
	}
	if err := env.store.SetAPIKeyDisabled(context.Background(), keyID, true); err != nil {
		t.Fatal(err)
	}
	if status := env.reportPart(t, intent, 1, etag, 3); status != http.StatusForbidden {
		t.Fatalf("part report for revoked key = %d, want 403", status)
	}
	assertUploadFailedAndRefunded(t, env, intent)
}

func TestUnapprovedKeyBlocksCompletionUnderRestrictedMode(t *testing.T) {
	env := newTestEnv(t, 20<<20, 20)
	keyID, userHash := env.createKey(t)
	if err := env.store.SetAPIKeyApproved(context.Background(), keyID, true); err != nil {
		t.Fatal(err)
	}
	env.server.cfg.PublicUploadsEnabled = false
	intent := multipartIntentForOwner(t, env, userHash)
	multipartID := env.fake.multipartIDFor(stagingKey(intent.UploadID))
	for number, data := range [][]byte{[]byte("abc"), []byte("def"), []byte("g")} {
		etag := env.fake.putPart(multipartID, number+1, data)
		if etag == "" || env.reportPart(t, intent, number+1, etag, len(data)) != http.StatusNoContent {
			t.Fatalf("failed to stage/report part %d", number+1)
		}
	}
	if err := env.store.SetAPIKeyApproved(context.Background(), keyID, false); err != nil {
		t.Fatal(err)
	}
	status, body := env.completeIntent(t, intent.UploadID, intent.UploadToken)
	if status != http.StatusForbidden || !strings.Contains(string(body), `"upload_not_allowed"`) {
		t.Fatalf("completion after unapproval = %d: %s", status, body)
	}
	assertUploadFailedAndRefunded(t, env, intent)
}

func TestRevokedKeyBlocksStatusButCommittedStatusRemainsAvailable(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	keyID, userHash := env.createKey(t)
	pendingStatus, pendingBody, pending := env.createIntent(t, userHash, "pending-status.bin", 4, "application/octet-stream")
	if pendingStatus != http.StatusCreated {
		t.Fatalf("create pending intent = %d: %s", pendingStatus, pendingBody)
	}
	if err := env.store.SetAPIKeyDisabled(context.Background(), keyID, true); err != nil {
		t.Fatal(err)
	}
	if status, _ := env.uploadStatus(t, pending); status != http.StatusForbidden {
		t.Fatalf("status for revoked pending key = %d, want 403", status)
	}

	env2 := newTestEnv(t, 20<<20, 5<<20)
	keyID2, userHash2 := env2.createKey(t)
	status, body, committed := env2.createIntent(t, userHash2, "committed-status.bin", 4, "application/octet-stream")
	if status != http.StatusCreated {
		t.Fatalf("create committed intent = %d: %s", status, body)
	}
	env2.fake.putObject(stagingKey(committed.UploadID), []byte("data"), env2.server.now())
	if status, body := env2.completeIntent(t, committed.UploadID, committed.UploadToken); status != http.StatusCreated {
		t.Fatalf("complete intent = %d: %s", status, body)
	}
	if err := env2.store.SetAPIKeyDisabled(context.Background(), keyID2, true); err != nil {
		t.Fatal(err)
	}
	if status, _ := env2.uploadStatus(t, committed); status != http.StatusOK {
		t.Fatalf("status for committed revoked key = %d, want 200", status)
	}
}

func TestAbortWithRevokedKeyStillUsesUploadToken(t *testing.T) {
	env := newTestEnv(t, 20<<20, 20)
	keyID, userHash := env.createKey(t)
	intent := multipartIntentForOwner(t, env, userHash)
	if err := env.store.SetAPIKeyDisabled(context.Background(), keyID, true); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodDelete, env.http.URL+"/api/v1/uploads/"+intent.UploadID, nil)
	request.Header.Set("X-Upload-Token", intent.UploadToken)
	response, err := env.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("abort with revoked key = %d, want 204", response.StatusCode)
	}
	stored, err := env.store.UploadIntentByID(context.Background(), intent.UploadID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != "aborted" {
		t.Fatalf("state after abort with revoked key = %q, want aborted", stored.State)
	}
	if env.fake.multipartIDFor(stagingKey(intent.UploadID)) != "" {
		t.Fatal("aborted upload provider multipart was not cleared")
	}
}

func TestMissingUploadKeyDoesNotFallBackToDefaults(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	missing := "deleted-key-id"
	if _, _, err := env.server.keyLimitsForID(context.Background(), &missing); !errors.Is(err, errUploadKeyUnavailable) {
		t.Fatalf("missing upload key error = %v, want errUploadKeyUnavailable", err)
	}
	if _, _, err := env.server.keyLimitsForID(context.Background(), nil); err != nil {
		t.Fatalf("anonymous upload key check = %v", err)
	}
}
