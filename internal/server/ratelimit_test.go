package server

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRateLimiterTokenBucketRefillsContinuously(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	limiter := newRateLimiter()
	limiter.now = func() time.Time { return now }

	for i := 0; i < 2; i++ {
		if allowed, retry := limiter.allow("key", 2, time.Minute); !allowed {
			t.Fatalf("initial request %d denied with retry %v", i, retry)
		}
	}
	allowed, retry := limiter.allow("key", 2, time.Minute)
	if allowed {
		t.Fatal("request beyond capacity was allowed")
	}
	if got := retrySeconds(retry); got != 30 {
		t.Fatalf("retry after = %ds, want 30s for a 2/minute bucket", got)
	}

	now = now.Add(29 * time.Second)
	if allowed, _ := limiter.allow("key", 2, time.Minute); allowed {
		t.Fatal("request was allowed before a token had fully refilled")
	}
	now = now.Add(time.Second)
	if allowed, retry := limiter.allow("key", 2, time.Minute); !allowed {
		t.Fatalf("request after full token refill was denied with retry %v", retry)
	}
}

func TestRateLimiterTokenBucketRejectsFixedWindowBoundaryBurst(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	limiter := newRateLimiter()
	limiter.now = func() time.Time { return now }

	if allowed, retry := limiter.allow("key", 1, time.Minute); !allowed {
		t.Fatalf("first request denied with retry %v", retry)
	}
	now = now.Add(time.Second)
	allowed, retry := limiter.allow("key", 1, time.Minute)
	if allowed {
		t.Fatal("a new fixed window would allow this boundary burst, but the token bucket must not")
	}
	if got := retrySeconds(retry); got != 59 {
		t.Fatalf("retry after = %ds, want 59s", got)
	}
	now = now.Add(59 * time.Second)
	if allowed, retry := limiter.allow("key", 1, time.Minute); !allowed {
		t.Fatalf("request after full refill denied with retry %v", retry)
	}
}

func TestRateLimiterResetAndBoundedShards(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	limiter := newRateLimiter()
	limiter.now = func() time.Time { return now }

	if allowed, _ := limiter.allow("reset-key", 1, time.Minute); !allowed {
		t.Fatal("first reset-key request denied")
	}
	if allowed, _ := limiter.allow("reset-key", 1, time.Minute); allowed {
		t.Fatal("second reset-key request allowed before reset")
	}
	limiter.reset("reset-key")
	if allowed, _ := limiter.allow("reset-key", 1, time.Minute); !allowed {
		t.Fatal("reset-key request denied after reset")
	}

	for i := 0; i < maxRateLimitBuckets+5_000; i++ {
		if allowed, _ := limiter.allow("flood-"+strconv.Itoa(i), 1, time.Hour); !allowed {
			t.Fatalf("new flood key %d was denied", i)
		}
	}
	total := 0
	for i := range limiter.shards {
		shard := &limiter.shards[i]
		shard.mu.Lock()
		size := len(shard.buckets)
		listSize := shard.lru.Len()
		shard.mu.Unlock()
		if size > rateLimitShardCapacity {
			t.Fatalf("shard %d has %d buckets, cap is %d", i, size, rateLimitShardCapacity)
		}
		if listSize != size {
			t.Fatalf("shard %d has %d buckets but %d LRU entries", i, size, listSize)
		}
		total += size
	}
	if total > maxRateLimitBuckets {
		t.Fatalf("limiter has %d buckets, cap is %d", total, maxRateLimitBuckets)
	}
	if allowed, _ := limiter.allow("fresh-after-flood", 1, time.Hour); !allowed {
		t.Fatal("a new key was denied after bounded eviction")
	}
}

func TestRateLimiterConcurrentTokenBucket(t *testing.T) {
	limiter := newRateLimiter()
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if ok, _ := limiter.allow("shared-key", 17, time.Hour); ok {
					allowed.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != 17 {
		t.Fatalf("concurrent allowed requests = %d, want capacity 17", got)
	}
}

func freezeRateLimiterClock(env *testEnv) {
	now := time.Unix(1_700_000_000, 0).UTC()
	env.server.limiter.now = func() time.Time { return now }
}

func rateLimitTestIP(t *testing.T, env *testEnv) string {
	t.Helper()
	parsed, err := url.Parse(env.http.URL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Hostname()
}

func rateLimitRequest(t *testing.T, client *http.Client, method, target string) (int, http.Header, string) {
	t.Helper()
	request, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, string(body)
}

func TestPublicFileReadBudgetIsShared(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	result := env.upload(t, "", "read-limited.txt", []byte("read limit"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	freezeRateLimiterClock(env)

	for i := 0; i < 120; i++ {
		status, body := getBody(t, env.client, env.http.URL+"/f/"+result.ID)
		if status != http.StatusOK {
			t.Fatalf("page request %d status = %d: %s", i, status, body)
		}
	}
	status, headers, body := rateLimitRequest(t, env.client, http.MethodGet, env.http.URL+"/api/v1/files/"+result.ID)
	if status != http.StatusTooManyRequests {
		t.Fatalf("metadata request after shared page budget = %d: %s", status, body)
	}
	if headers.Get("Retry-After") == "" {
		t.Fatal("rate-limited metadata response has no Retry-After")
	}
	if !bytes.Contains([]byte(body), []byte(`"rate_limited"`)) {
		t.Fatalf("rate-limited metadata response = %s", body)
	}
}

func TestPublicFileReadBudgetCountsMissingFiles(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	result := env.upload(t, "", "missing-read-limit.txt", []byte("read limit"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}
	freezeRateLimiterClock(env)

	for i := 0; i < 120; i++ {
		status, body := getBody(t, env.client, env.http.URL+"/api/v1/files/missing-"+strconv.Itoa(i))
		if status != http.StatusNotFound {
			t.Fatalf("missing metadata request %d status = %d: %s", i, status, body)
		}
	}
	status, headers, body := rateLimitRequest(t, env.client, http.MethodGet, env.http.URL+"/api/v1/files/"+result.ID)
	if status != http.StatusTooManyRequests {
		t.Fatalf("valid metadata request after missing-ID budget = %d: %s", status, body)
	}
	if headers.Get("Retry-After") == "" {
		t.Fatal("rate-limited metadata response has no Retry-After")
	}
}

func TestDeleteRateLimitIsPerIPNotPerFile(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	freezeRateLimiterClock(env)

	for i := 0; i < 30; i++ {
		status, _, body := rateLimitRequest(t, env.client, http.MethodDelete, env.http.URL+"/api/v1/files/missing-"+strconv.Itoa(i))
		if status != http.StatusNotFound {
			t.Fatalf("delete attempt %d status = %d: %s", i, status, body)
		}
	}
	status, headers, body := rateLimitRequest(t, env.client, http.MethodDelete, env.http.URL+"/api/v1/files/missing-other")
	if status != http.StatusTooManyRequests {
		t.Fatalf("delete attempt with another ID = %d: %s", status, body)
	}
	if headers.Get("Retry-After") == "" {
		t.Fatal("rate-limited delete response has no Retry-After")
	}
	if !bytes.Contains([]byte(body), []byte(`"rate_limited"`)) {
		t.Fatalf("rate-limited delete response = %s", body)
	}
}

func TestExistingStatusBudgetIsUnchanged(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	freezeRateLimiterClock(env)
	for i := 0; i < 60; i++ {
		status, body := getBody(t, env.client, env.http.URL+"/api/v1/status")
		if status != http.StatusOK {
			t.Fatalf("status request %d = %d: %s", i, status, body)
		}
	}
	status, _, body := rateLimitRequest(t, env.client, http.MethodGet, env.http.URL+"/api/v1/status")
	if status != http.StatusTooManyRequests {
		t.Fatalf("status request beyond unchanged budget = %d: %s", status, body)
	}
}

func TestUploadControlOuterLimitRunsBeforeAuthentication(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	freezeRateLimiterClock(env)
	ip := rateLimitTestIP(t, env)
	for i := 0; i < 600; i++ {
		if allowed, _ := env.server.limiter.allow("uploadcontrol:"+ip, 600, time.Minute); !allowed {
			t.Fatalf("prefill request %d denied", i)
		}
	}
	for _, route := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/uploads/missing"},
		{http.MethodPost, "/api/v1/uploads/missing/complete"},
		{http.MethodDelete, "/api/v1/uploads/missing"},
	} {
		status, headers, body := rateLimitRequest(t, env.client, route.method, env.http.URL+route.path)
		if status != http.StatusTooManyRequests {
			t.Fatalf("%s %s without a token = %d: %s", route.method, route.path, status, body)
		}
		if headers.Get("Retry-After") == "" || !bytes.Contains([]byte(body), []byte(`"rate_limited"`)) {
			t.Fatalf("upload-control 429 for %s %s missing rate limit details", route.method, route.path)
		}
	}
}

func TestMultipartIPGuardsRunBeforeAuthentication(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	freezeRateLimiterClock(env)
	ip := rateLimitTestIP(t, env)
	for i := 0; i < 3000; i++ {
		if allowed, _ := env.server.limiter.allow("uploadparturl-ip:"+ip, 3000, time.Minute); !allowed {
			t.Fatalf("part URL prefill request %d denied", i)
		}
	}
	status, _, body := rateLimitRequest(t, env.client, http.MethodPost, env.http.URL+"/api/v1/uploads/missing/parts")
	if status != http.StatusTooManyRequests {
		t.Fatalf("part URL request beyond outer budget = %d: %s", status, body)
	}

	for i := 0; i < 3000; i++ {
		if allowed, _ := env.server.limiter.allow("uploadpartreport-ip:"+ip, 3000, time.Minute); !allowed {
			t.Fatalf("part report prefill request %d denied", i)
		}
	}
	status, _, body = rateLimitRequest(t, env.client, http.MethodPut, env.http.URL+"/api/v1/uploads/missing/parts/1")
	if status != http.StatusTooManyRequests {
		t.Fatalf("part report request beyond outer budget = %d: %s", status, body)
	}
}
