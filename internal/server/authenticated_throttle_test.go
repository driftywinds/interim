package server

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func authenticatedAPIGet(t *testing.T, env *testEnv, path, userHash string) (*http.Response, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, env.http.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+userHash)
	response, err := env.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, string(body)
}

func TestAuthenticatedAPIKeyBudgetRejectsBeforeLookup(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	keyID, rawHash := env.createKey(t)
	hash := tokenHash(rawHash)
	budgetKey := "api-key:" + base64.RawURLEncoding.EncodeToString(hash[:])
	for i := 0; i < apiKeyRateLimit; i++ {
		if allowed, retry := env.server.limiter.allow(budgetKey, apiKeyRateLimit, apiKeyRateWindow); !allowed {
			t.Fatalf("prefill request %d denied with retry %v", i, retry)
		}
	}

	response, body := authenticatedAPIGet(t, env, "/api/v1/keys/me", rawHash)
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("key-budget request = %d, want 429: %s", response.StatusCode, body)
	}
	if response.Header.Get("Retry-After") == "" || !strings.Contains(body, `"rate_limited"`) {
		t.Fatalf("key-budget response missing rate limit contract: header=%q body=%s", response.Header.Get("Retry-After"), body)
	}
	key, err := env.store.APIKeyByID(context.Background(), keyID)
	if err != nil {
		t.Fatal(err)
	}
	if key.LastUsedAt != nil {
		t.Fatalf("rate-limited request touched key last-used time: %v", *key.LastUsedAt)
	}
}

func TestAuthenticatedAPIIPBudgetRejectsBeforeLookup(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	keyID, rawHash := env.createKey(t)
	ip := clientIPFromURL(t, env.http.URL)
	for i := 0; i < apiKeyIPRateLimit; i++ {
		if allowed, retry := env.server.limiter.allow("api-key-ip:"+ip, apiKeyIPRateLimit, apiKeyRateWindow); !allowed {
			t.Fatalf("prefill request %d denied with retry %v", i, retry)
		}
	}

	response, body := authenticatedAPIGet(t, env, "/api/v1/keys/me", rawHash)
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("IP-budget request = %d, want 429: %s", response.StatusCode, body)
	}
	if response.Header.Get("Retry-After") == "" || !strings.Contains(body, `"rate_limited"`) {
		t.Fatalf("IP-budget response missing rate limit contract: header=%q body=%s", response.Header.Get("Retry-After"), body)
	}
	key, err := env.store.APIKeyByID(context.Background(), keyID)
	if err != nil {
		t.Fatal(err)
	}
	if key.LastUsedAt != nil {
		t.Fatalf("rate-limited request touched key last-used time: %v", *key.LastUsedAt)
	}
}

func TestAPIKeyLastUsedTouchIsThrottled(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	now := time.Now().UTC().Truncate(time.Second)
	env.server.now = func() time.Time { return now }
	keyID, rawHash := env.createKey(t)

	response, body := authenticatedAPIGet(t, env, "/api/v1/keys/me", rawHash)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("first key info = %d: %s", response.StatusCode, body)
	}
	key, err := env.store.APIKeyByID(context.Background(), keyID)
	if err != nil {
		t.Fatal(err)
	}
	if key.LastUsedAt == nil || !key.LastUsedAt.Equal(now) {
		t.Fatalf("first last-used = %v, want %v", key.LastUsedAt, now)
	}

	now = now.Add(apiKeyTouchInterval - time.Second)
	response, body = authenticatedAPIGet(t, env, "/api/v1/keys/me", rawHash)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("second key info = %d: %s", response.StatusCode, body)
	}
	key, err = env.store.APIKeyByID(context.Background(), keyID)
	if err != nil {
		t.Fatal(err)
	}
	if key.LastUsedAt == nil || !key.LastUsedAt.Equal(now.Add(-apiKeyTouchInterval+time.Second)) {
		t.Fatalf("last-used changed before cadence: %v", key.LastUsedAt)
	}

	now = now.Add(time.Second)
	response, body = authenticatedAPIGet(t, env, "/api/v1/keys/me", rawHash)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("third key info = %d: %s", response.StatusCode, body)
	}
	key, err = env.store.APIKeyByID(context.Background(), keyID)
	if err != nil {
		t.Fatal(err)
	}
	if key.LastUsedAt == nil || !key.LastUsedAt.Equal(now) {
		t.Fatalf("last-used after cadence = %v, want %v", key.LastUsedAt, now)
	}
}

func TestAdminSessionLastSeenTouchIsThrottled(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	now := time.Now().UTC().Truncate(time.Second)
	env.server.now = func() time.Time { return now }
	env.setupAdmin(t)

	parsed, err := url.Parse(env.http.URL)
	if err != nil {
		t.Fatal(err)
	}
	var cookieValue string
	for _, cookie := range env.client.Jar.Cookies(parsed) {
		if cookie.Name == env.server.cookieName(adminCookie) {
			cookieValue = cookie.Value
			break
		}
	}
	if cookieValue == "" {
		t.Fatal("admin session cookie not found")
	}
	sessionAt := func(at time.Time) time.Time {
		t.Helper()
		session, err := env.store.SessionByTokenHash(context.Background(), tokenHash(cookieValue), at)
		if err != nil {
			t.Fatal(err)
		}
		return session.LastSeenAt
	}
	if got := sessionAt(now); !got.Equal(now) {
		t.Fatalf("initial last-seen = %v, want %v", got, now)
	}
	firstTouch := now

	now = now.Add(adminSessionTouchGap - time.Second)
	status, _ := getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin page before touch cadence = %d", status)
	}
	if got := sessionAt(now); !got.Equal(firstTouch) {
		t.Fatalf("last-seen changed before cadence: %v, first touch %v", got, firstTouch)
	}

	now = now.Add(time.Second)
	status, _ = getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin page at touch cadence = %d", status)
	}
	if got := sessionAt(now); !got.Equal(now) {
		t.Fatalf("last-seen after cadence = %v, want %v", got, now)
	}
}
