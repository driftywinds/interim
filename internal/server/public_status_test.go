package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestPublicStatusExposesAcceptanceWithoutStorageDetail(t *testing.T) {
	env := newTestEnv(t, 100, 100)
	result := env.upload(t, "", "fills.txt", make([]byte, 100))
	if result.Status != http.StatusCreated {
		t.Fatalf("fill upload = %d: %s", result.Status, result.Body)
	}

	status, body := getBody(t, env.client, env.http.URL+"/api/v1/status")
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["accepting_uploads"] != false {
		t.Fatalf("accepting_uploads = %v, want false when full", payload["accepting_uploads"])
	}
	for _, forbidden := range []string{
		"storage", "files", "used_bytes", "reserved_bytes", "limit_bytes",
		"available_bytes", "used_percent", "unlimited",
	} {
		if _, ok := payload[forbidden]; ok {
			t.Errorf("public status still exposes %q: %s", forbidden, body)
		}
	}

	status, home := getBody(t, env.client, env.http.URL+"/")
	if status != http.StatusOK {
		t.Fatalf("home status = %d", status)
	}
	for _, forbidden := range []string{
		"storage-used", "storage-limit", "storage-percent", "storage-progress",
		"storage-available", "storage-reserved", "storage-detail",
	} {
		if strings.Contains(home, forbidden) {
			t.Errorf("home page still exposes public storage detail %q", forbidden)
		}
	}
	if !strings.Contains(home, "Storage maxed out") {
		t.Error("home page lost its accepting-uploads warning")
	}
}
