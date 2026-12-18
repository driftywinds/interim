package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestSlidingRetentionMaxLifetimeCapsExtensions(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	env.server.cfg.Retention = 2 * time.Hour
	env.server.cfg.ExtendRetentionOnDownload = true
	env.server.cfg.RetentionMaxLifetime = 5 * time.Hour
	result := env.upload(t, "", "capped.txt", []byte("keep me"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	original, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	created := original.CreatedAt.UTC()

	env.server.now = func() time.Time { return created.Add(90 * time.Minute) }
	response, err := env.client.Get(env.http.URL + "/f/" + result.ID + "/download")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("page download status = %d", response.StatusCode)
	}
	extended, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := created.Add(210 * time.Minute); !extended.ExpiresAt.Equal(want) {
		t.Fatalf("first extension = %v, want %v", extended.ExpiresAt, want)
	}

	env.server.now = func() time.Time { return created.Add(3 * time.Hour) }
	response, err = env.client.Post(env.http.URL+"/api/v1/files/"+result.ID+"/download", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("API download status = %d", response.StatusCode)
	}
	capped, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := created.Add(5 * time.Hour); !capped.ExpiresAt.Equal(want) {
		t.Fatalf("capped expiry = %v, want %v", capped.ExpiresAt, want)
	}

	env.server.now = func() time.Time { return created.Add(270 * time.Minute) }
	response, err = env.client.Post(env.http.URL+"/api/v1/files/"+result.ID+"/download", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("download at cap status = %d", response.StatusCode)
	}
	atCap, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !atCap.ExpiresAt.Equal(capped.ExpiresAt) {
		t.Fatalf("download beyond ceiling changed expiry from %v to %v", capped.ExpiresAt, atCap.ExpiresAt)
	}

	status, body := getBody(t, env.client, env.http.URL+"/api/v1/status")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	var payload struct {
		RetentionMaxLifetime int64 `json:"retention_max_lifetime_seconds"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RetentionMaxLifetime != int64((5*time.Hour)/time.Second) {
		t.Fatalf("status max lifetime = %d, want %d", payload.RetentionMaxLifetime, int64((5*time.Hour)/time.Second))
	}

	env.server.now = func() time.Time { return created.Add(5*time.Hour + time.Second) }
	status, _ = getBody(t, env.client, env.http.URL+"/api/v1/files/"+result.ID)
	if status != http.StatusGone {
		t.Fatalf("metadata after ceiling = %d, want 410", status)
	}
	env.server.MaintenanceOnce(context.Background())
	if _, err := env.store.FileByID(context.Background(), result.ID); err == nil {
		t.Fatal("file survived past the sliding-retention ceiling")
	}
}

func TestSlidingRetentionCeilingDoesNotShortenExistingExpiry(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	env.server.cfg.Retention = 10 * time.Hour
	env.server.cfg.ExtendRetentionOnDownload = true
	env.server.cfg.RetentionMaxLifetime = 5 * time.Hour
	result := env.upload(t, "", "already-longer.txt", []byte("keep me"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	before, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	env.server.now = func() time.Time { return before.CreatedAt.Add(9 * time.Hour) }
	response, err := env.client.Post(env.http.URL+"/api/v1/files/"+result.ID+"/download", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("download status = %d", response.StatusCode)
	}
	after, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ExpiresAt.Equal(before.ExpiresAt) {
		t.Fatalf("existing expiry was shortened from %v to %v", before.ExpiresAt, after.ExpiresAt)
	}
}
