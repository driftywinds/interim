package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/driftywinds/interim/internal/store"
)

func TestSelfServiceKeyCapAndApprovalRecovery(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	env.server.cfg.MaxUnapprovedKeys = 2
	firstID, _ := env.createKey(t)
	_, _ = env.createKey(t)

	response, err := env.client.Post(env.http.URL+"/api/v1/keys", "application/json", strings.NewReader(`{"name":"over-cap"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), `"key_capacity_reached"`) {
		t.Fatalf("self-service create at cap = %d: %s", response.StatusCode, body)
	}
	total, err := env.store.CountAPIKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("total keys after cap rejection = %d, want 2", total)
	}

	env.setupAdmin(t)
	status, adminBody := getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin page = %d", status)
	}
	csrf := extractCSRF(t, adminBody)
	response, err = env.client.PostForm(env.http.URL+"/admin/keys/create", url.Values{
		"csrf_token": {csrf},
		"name":       {"approved-over-cap"},
	})
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin approved key create at self-service cap = %d", response.StatusCode)
	}
	total, err = env.store.CountAPIKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("total keys after approved create = %d, want 3", total)
	}

	if err := env.store.SetAPIKeyApproved(context.Background(), firstID, true); err != nil {
		t.Fatal(err)
	}
	env.createKey(t)
	total, err = env.store.CountAPIKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("total keys after approval freed a slot = %d, want 4", total)
	}
}

func TestUnapprovedKeyCapIsAtomic(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	const limit = 3
	start := make(chan struct{})
	var wg sync.WaitGroup
	var allowed atomic.Int64
	var unexpected atomic.Int64
	now := time.Now().UTC()
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			key := store.APIKey{
				ID:               fmt.Sprintf("racing-key-%02d", i),
				KeyHash:          tokenHash(fmt.Sprintf("interim_racing_%02d", i)),
				Prefix:           fmt.Sprintf("interim_racing_%02d", i),
				Name:             "race",
				CreatedAt:        now,
				MaxFileSize:      -1,
				RetentionSeconds: -1,
			}
			err := env.store.CreateAPIKeyWithUnapprovedLimit(context.Background(), key, limit)
			switch {
			case err == nil:
				allowed.Add(1)
			case errors.Is(err, store.ErrUnapprovedKeyLimit):
			default:
				unexpected.Add(1)
				t.Errorf("unexpected create error: %v", err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if unexpected.Load() != 0 {
		t.Fatalf("unexpected create errors: %d", unexpected.Load())
	}
	if allowed.Load() != limit {
		t.Fatalf("atomic cap allowed %d keys, want %d", allowed.Load(), limit)
	}
	total, err := env.store.CountAPIKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != limit {
		t.Fatalf("stored keys = %d, want %d", total, limit)
	}
}

func TestAdminKeyListingPaginates(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 51; i++ {
		prefix := fmt.Sprintf("listing-key-%02d", i)
		if err := env.store.CreateAPIKey(context.Background(), store.APIKey{
			ID:               fmt.Sprintf("listing-id-%02d", i),
			KeyHash:          tokenHash(prefix + "_secret"),
			Prefix:           prefix,
			Name:             "listing",
			CreatedAt:        base.Add(time.Duration(i) * time.Second),
			MaxFileSize:      -1,
			RetentionSeconds: -1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	env.setupAdmin(t)
	status, firstPage := getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin key page 1 = %d", status)
	}
	if got := strings.Count(firstPage, `class="key-limits"`); got != adminKeyPageSize {
		t.Fatalf("page 1 key rows = %d, want %d", got, adminKeyPageSize)
	}
	if !strings.Contains(firstPage, "User hashes (51)") || !strings.Contains(firstPage, "Page 1 of 2") || !strings.Contains(firstPage, "key_page=2") {
		t.Fatal("admin page 1 lacks key pagination/count")
	}
	if !strings.Contains(firstPage, "listing-key-50") || strings.Contains(firstPage, "listing-key-00") {
		t.Fatal("admin key page 1 is not the newest page")
	}

	status, secondPage := getBody(t, env.client, env.http.URL+"/admin?key_page=2")
	if status != http.StatusOK {
		t.Fatalf("admin key page 2 = %d", status)
	}
	if got := strings.Count(secondPage, `class="key-limits"`); got != 1 {
		t.Fatalf("page 2 key rows = %d, want 1", got)
	}
	if !strings.Contains(secondPage, "Page 2 of 2") || !strings.Contains(secondPage, "listing-key-00") || strings.Contains(secondPage, "listing-key-50") {
		t.Fatal("admin key page 2 is not the expected page")
	}
}
