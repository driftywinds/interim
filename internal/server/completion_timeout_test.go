package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/driftywinds/interim/internal/objects"
)

type blockingObjectStore struct {
	*fakeStore
	block   string
	started chan struct{}
	once    sync.Once
}

func (b *blockingObjectStore) wait(ctx context.Context, operation string) error {
	if b.block != operation {
		return nil
	}
	b.once.Do(func() {
		if b.started != nil {
			close(b.started)
		}
	})
	<-ctx.Done()
	return ctx.Err()
}

func (b *blockingObjectStore) Head(ctx context.Context, key string) (objects.ObjectInfo, error) {
	if err := b.wait(ctx, "head"); err != nil {
		return objects.ObjectInfo{}, err
	}
	return b.fakeStore.Head(ctx, key)
}

func (b *blockingObjectStore) ListParts(ctx context.Context, key, uploadID string) ([]objects.MultipartPartInfo, error) {
	if err := b.wait(ctx, "list_parts"); err != nil {
		return nil, err
	}
	return b.fakeStore.ListParts(ctx, key, uploadID)
}

func (b *blockingObjectStore) CompleteMultipart(ctx context.Context, key, uploadID string, parts []objects.MultipartPart) error {
	if err := b.wait(ctx, "complete_multipart"); err != nil {
		return err
	}
	return b.fakeStore.CompleteMultipart(ctx, key, uploadID, parts)
}

func (b *blockingObjectStore) Copy(ctx context.Context, srcKey, dstKey, contentType, contentDisposition, sourceETag string) error {
	if err := b.wait(ctx, "copy"); err != nil {
		return err
	}
	return b.fakeStore.Copy(ctx, srcKey, dstKey, contentType, contentDisposition, sourceETag)
}

func TestCompletionStorageCallsTimeoutAndRetry(t *testing.T) {
	for _, operation := range []string{"head", "copy", "list_parts", "complete_multipart"} {
		t.Run(operation, func(t *testing.T) {
			env := newTestEnv(t, 20<<20, 5<<20)
			oldTimeout := completionStorageCallTimeout
			completionStorageCallTimeout = 80 * time.Millisecond
			t.Cleanup(func() { completionStorageCallTimeout = oldTimeout })

			var intent uploadIntentDTO
			if operation == "list_parts" || operation == "complete_multipart" {
				env.server.cfg.MultipartEnabled = true
				env.server.cfg.MultipartThreshold = 1
				env.server.cfg.MultipartPartSize = 3
				status, body, created := env.createIntent(t, "", "slow-multipart.bin", 7, "application/octet-stream")
				if status != http.StatusCreated {
					t.Fatalf("create multipart intent = %d: %s", status, body)
				}
				intent = created
				multipartID := env.fake.multipartIDFor(stagingKey(intent.UploadID))
				for number, data := range [][]byte{[]byte("abc"), []byte("def"), []byte("g")} {
					etag := env.fake.putPart(multipartID, number+1, data)
					if etag == "" || env.reportPart(t, intent, number+1, etag, len(data)) != http.StatusNoContent {
						t.Fatalf("failed to stage/report part %d", number+1)
					}
				}
			} else {
				status, body, created := env.createIntent(t, "", "slow-single.bin", 4, "application/octet-stream")
				if status != http.StatusCreated {
					t.Fatalf("create single intent = %d: %s", status, body)
				}
				intent = created
				env.fake.putObject(stagingKey(intent.UploadID), []byte("data"), time.Now())
			}

			started := make(chan struct{})
			env.server.objects = &blockingObjectStore{fakeStore: env.fake, block: operation, started: started}
			status, body := env.completeIntent(t, intent.UploadID, intent.UploadToken)
			if status != http.StatusBadGateway || !strings.Contains(string(body), `"storage_error"`) {
				t.Fatalf("completion with blocked %s = %d: %s, want 502 storage_error", operation, status, body)
			}
			select {
			case <-started:
			default:
				t.Fatalf("completion did not reach blocked %s call", operation)
			}
			stored, err := env.store.UploadIntentByID(context.Background(), intent.UploadID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.State != "pending" || stored.Claim != "" {
				t.Fatalf("intent after %s timeout = state %q claim %q", operation, stored.State, stored.Claim)
			}

			env.server.objects = env.fake
			retryStatus, retryBody := env.completeIntent(t, intent.UploadID, intent.UploadToken)
			if retryStatus != http.StatusCreated {
				t.Fatalf("retry completion after %s timeout = %d: %s", operation, retryStatus, retryBody)
			}
		})
	}
}
