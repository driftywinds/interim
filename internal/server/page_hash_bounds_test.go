package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

type blockingOpenObjectStore struct {
	*fakeStore
	started chan struct{}
	once    sync.Once
}

func (b *blockingOpenObjectStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	b.once.Do(func() {
		if b.started != nil {
			close(b.started)
		}
	})
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestFilePageSkipsChecksumReadForLargeObject(t *testing.T) {
	oldMax := pageHashMaxBytes
	pageHashMaxBytes = 3
	t.Cleanup(func() { pageHashMaxBytes = oldMax })

	env := newTestEnv(t, 20<<20, 5<<20)
	env.server.cfg.FileHashingEnabled = true
	result := env.upload(t, "", "too-large-for-lazy-hash.bin", []byte("four"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	status, body := getBody(t, env.client, env.http.URL+"/f/"+result.ID)
	if status != http.StatusOK {
		t.Fatalf("large file page status = %d", status)
	}
	if !bytes.Contains([]byte(body), []byte("Download File")) ||
		!bytes.Contains([]byte(body), []byte("File hashes are not available for this file")) {
		t.Fatal("large file page did not render its download with unavailable hashes")
	}
	if got := env.fake.openCallCount(); got != 0 {
		t.Fatalf("large file page opened the stored object %d times, want 0", got)
	}
	file, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if file.MD5 != "" || file.SHA256 != "" {
		t.Fatalf("large file page cached hashes despite skipping: %q / %q", file.MD5, file.SHA256)
	}
}

func TestFilePageChecksumReadIsTimeBounded(t *testing.T) {
	oldTimeout := pageHashTimeout
	pageHashTimeout = 80 * time.Millisecond
	t.Cleanup(func() { pageHashTimeout = oldTimeout })

	env := newTestEnv(t, 20<<20, 5<<20)
	env.server.cfg.FileHashingEnabled = true
	data := []byte("bounded")
	result := env.upload(t, "", "slow-hash.bin", data)
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	started := make(chan struct{})
	env.server.objects = &blockingOpenObjectStore{fakeStore: env.fake, started: started}
	status, body := getBody(t, env.client, env.http.URL+"/f/"+result.ID)
	if status != http.StatusOK {
		t.Fatalf("slow-hash file page status = %d", status)
	}
	select {
	case <-started:
	default:
		t.Fatal("page did not start the bounded checksum read")
	}
	if !bytes.Contains([]byte(body), []byte("Download File")) ||
		!bytes.Contains([]byte(body), []byte("File hashes are not available for this file")) {
		t.Fatal("slow-hash page did not render its download with unavailable hashes")
	}
	file, err := env.store.FileByID(context.Background(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if file.MD5 != "" || file.SHA256 != "" {
		t.Fatalf("timed-out hash read stored values: %q / %q", file.MD5, file.SHA256)
	}

	env.server.objects = env.fake
	status, retryBody := getBody(t, env.client, env.http.URL+"/f/"+result.ID)
	if status != http.StatusOK || !bytes.Contains([]byte(retryBody), []byte("File hashes")) {
		t.Fatalf("retry after hash timeout = %d, did not render hashes", status)
	}
}
