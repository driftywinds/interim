package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/driftywinds/interim/internal/objects"
	"github.com/driftywinds/interim/internal/store"
)

func TestUnsignedMultipartAuditAbortsOversizedProviderPart(t *testing.T) {
	env := newTestEnv(t, 20<<20, 20)
	env.server.cfg.MultipartEnabled = true
	env.server.cfg.MultipartThreshold = 1
	env.server.cfg.MultipartPartSize = 3
	env.server.cfg.MultipartSignPartLength = false
	status, body, intent := env.createIntent(t, "", "oversized.bin", 7, "application/octet-stream")
	if status != http.StatusCreated {
		t.Fatalf("create multipart intent = %d: %s", status, body)
	}
	multipartID := env.fake.multipartIDFor(stagingKey(intent.UploadID))
	if multipartID == "" || env.fake.putPart(multipartID, 1, []byte("abcdef")) == "" {
		t.Fatal("failed to stage oversized provider part")
	}

	env.server.MaintenanceOnce(context.Background())
	if env.fake.multipartIDFor(stagingKey(intent.UploadID)) != "" {
		t.Fatal("unsigned multipart audit did not abort oversized provider upload")
	}
	stored, err := env.store.UploadIntentByID(context.Background(), intent.UploadID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != "failed" {
		t.Fatalf("intent state after audit = %q, want failed", stored.State)
	}
	usage, err := env.store.StorageUsage(context.Background(), env.server.now())
	if err != nil {
		t.Fatal(err)
	}
	if usage.Reserved != 0 {
		t.Fatalf("reservation after audit = %d, want refunded", usage.Reserved)
	}
}

func TestUnsignedMultipartAuditKeepsWithinBounds(t *testing.T) {
	env := newTestEnv(t, 20<<20, 20)
	env.server.cfg.MultipartEnabled = true
	env.server.cfg.MultipartThreshold = 1
	env.server.cfg.MultipartPartSize = 3
	env.server.cfg.MultipartSignPartLength = false
	status, body, intent := env.createIntent(t, "", "valid.bin", 7, "application/octet-stream")
	if status != http.StatusCreated {
		t.Fatalf("create multipart intent = %d: %s", status, body)
	}
	multipartID := env.fake.multipartIDFor(stagingKey(intent.UploadID))
	var etag string
	if multipartID != "" {
		etag = env.fake.putPart(multipartID, 1, []byte("abc"))
	}
	if multipartID == "" || etag == "" {
		t.Fatal("failed to stage valid provider part")
	}

	env.server.MaintenanceOnce(context.Background())
	if env.fake.multipartIDFor(stagingKey(intent.UploadID)) != multipartID {
		t.Fatal("unsigned multipart audit aborted a within-bounds part")
	}
	stored, err := env.store.UploadIntentByID(context.Background(), intent.UploadID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != "pending" || stored.Claim != "" {
		t.Fatalf("intent after in-bounds audit = state %q claim %q", stored.State, stored.Claim)
	}
	if code := env.reportPart(t, intent, 1, etag, 3); code != http.StatusNoContent {
		t.Fatalf("report part after audit = %d", code)
	}
}

func TestProviderPartsWithinDeclaredBounds(t *testing.T) {
	intent := uploadIntentForBoundsTest()
	cases := []struct {
		name  string
		parts []objects.MultipartPartInfo
		want  bool
	}{
		{name: "empty", parts: nil, want: true},
		{name: "partial within bound", parts: []objects.MultipartPartInfo{{PartNumber: 1, Size: 3}}, want: true},
		{name: "final within bound", parts: []objects.MultipartPartInfo{{PartNumber: 3, Size: 1}}, want: true},
		{name: "non-final over", parts: []objects.MultipartPartInfo{{PartNumber: 1, Size: 4}}, want: false},
		{name: "final over", parts: []objects.MultipartPartInfo{{PartNumber: 3, Size: 2}}, want: false},
		{name: "zero size", parts: []objects.MultipartPartInfo{{PartNumber: 1, Size: 0}}, want: false},
		{name: "unknown part number", parts: []objects.MultipartPartInfo{{PartNumber: 4, Size: 1}}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := providerPartsWithinDeclaredBounds(intent, tc.parts); got != tc.want {
				t.Fatalf("providerPartsWithinDeclaredBounds() = %v, want %v", got, tc.want)
			}
		})
	}
}

func uploadIntentForBoundsTest() store.UploadIntent {
	return store.UploadIntent{DeclaredSize: 7, PartSize: 3, PartCount: 3}
}
