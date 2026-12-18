package server

import (
	"bytes"
	"context"
	"net/http"
	"testing"
)

func TestFilePageHashesAreDisabledByDefault(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	data := []byte("default-off checksums")
	result := env.upload(t, "", "no-default-hashes.bin", data)
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	status, body := getBody(t, env.client, env.http.URL+"/f/"+result.ID)
	if status != http.StatusOK {
		t.Fatalf("file page status = %d", status)
	}
	if bytes.Contains([]byte(body), []byte("File hashes")) ||
		bytes.Contains([]byte(body), []byte("not available for this file")) {
		t.Fatal("default-off file page rendered a checksum feature notice")
	}
	if got := env.fake.openCallCount(); got != 0 {
		t.Fatalf("default-off file page opened the object %d times, want 0", got)
	}
	file, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if file.MD5 != "" || file.SHA256 != "" {
		t.Fatalf("default-off page computed hashes: %q / %q", file.MD5, file.SHA256)
	}

	// Cached values remain dormant while the feature is disabled.
	if err := env.store.SetFileHashes(context.Background(), result.ID, "cached-md5", "cached-sha256"); err != nil {
		t.Fatal(err)
	}
	status, body = getBody(t, env.client, env.http.URL+"/f/"+result.ID)
	if status != http.StatusOK || bytes.Contains([]byte(body), []byte("cached-md5")) ||
		bytes.Contains([]byte(body), []byte("File hashes")) {
		t.Fatal("default-off file page displayed cached checksums")
	}

	env.server.cfg.FileHashingEnabled = true
	status, body = getBody(t, env.client, env.http.URL+"/f/"+result.ID)
	if status != http.StatusOK || !bytes.Contains([]byte(body), []byte("cached-md5")) ||
		!bytes.Contains([]byte(body), []byte("File hashes")) {
		t.Fatal("enabled file page did not display cached checksums")
	}
	if got := env.fake.openCallCount(); got != 0 {
		t.Fatalf("cached checksums under enabled flag opened the object %d times, want 0", got)
	}
}
