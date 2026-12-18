package server

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAuthFailureBackoffSchedule(t *testing.T) {
	tracker := newAuthFailureTracker()
	now := time.Unix(1_700_000_000, 0).UTC()
	key := "client"

	for i := 1; i <= 4; i++ {
		if delay := tracker.fail(key, now); delay != 0 {
			t.Fatalf("failure %d delay = %v, want 0", i, delay)
		}
		if retry := tracker.retry(key, now); retry != 0 {
			t.Fatalf("failure %d unexpectedly blocked: %v", i, retry)
		}
	}
	for i, want := range []time.Duration{
		30 * time.Second,
		time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		15 * time.Minute,
		15 * time.Minute,
	} {
		if got := tracker.fail(key, now); got != want {
			t.Fatalf("backoff %d = %v, want %v", i+5, got, want)
		}
		if got := tracker.retry(key, now); got != want {
			t.Fatalf("retry after failure %d = %v, want %v", i+5, got, want)
		}
		now = now.Add(want)
		if got := tracker.retry(key, now); got != 0 {
			t.Fatalf("retry after cooldown %d = %v, want 0", i+5, got)
		}
	}

	tracker.succeed(key)
	if got := tracker.retry(key, now); got != 0 {
		t.Fatalf("retry after success = %v, want 0", got)
	}

	for i := 0; i < authFailureThreshold; i++ {
		tracker.fail("quiet", now)
	}
	if got := tracker.retry("quiet", now.Add(authFailureResetAfter+time.Second)); got != 0 {
		t.Fatalf("retry after quiet period = %v, want 0", got)
	}
	if got := tracker.fail("quiet", now.Add(authFailureResetAfter+time.Second)); got != 0 {
		t.Fatalf("delay after quiet period = %v, want 0", got)
	}
}

func TestAuthFailureTrackerIsBounded(t *testing.T) {
	tracker := newAuthFailureTracker()
	now := time.Unix(1_700_000_000, 0).UTC()
	for i := 0; i < maxAuthFailureEntries+1000; i++ {
		tracker.fail("flood-"+strconv.Itoa(i), now)
	}
	total := 0
	for i := range tracker.shards {
		shard := &tracker.shards[i]
		shard.mu.Lock()
		size := len(shard.entries)
		listSize := shard.lru.Len()
		shard.mu.Unlock()
		if size > authFailureShardCapacity {
			t.Fatalf("shard %d has %d entries, cap is %d", i, size, authFailureShardCapacity)
		}
		if listSize != size {
			t.Fatalf("shard %d has %d entries but %d LRU nodes", i, size, listSize)
		}
		total += size
	}
	if total > maxAuthFailureEntries {
		t.Fatalf("tracker has %d entries, cap is %d", total, maxAuthFailureEntries)
	}
}

func TestLoginFailureObserverWarnsOncePerWindow(t *testing.T) {
	observer := &loginFailureObserver{}
	start := time.Unix(1_700_000_000, 0).UTC()
	for i := 1; i < loginFailureAlertThreshold; i++ {
		warn, count := observer.observe(start.Add(time.Duration(i) * time.Second))
		if warn || count != i {
			t.Fatalf("failure %d: warn=%v count=%d", i, warn, count)
		}
	}
	at := start.Add(time.Duration(loginFailureAlertThreshold) * time.Second)
	if warn, count := observer.observe(at); !warn || count != loginFailureAlertThreshold {
		t.Fatalf("threshold warning = %v at count %d", warn, count)
	}
	if warn, _ := observer.observe(at.Add(time.Second)); warn {
		t.Fatal("observer warned twice in one window")
	}
	if warn, count := observer.observe(at.Add(loginFailureAlertWindow)); warn || count != 1 {
		t.Fatalf("new window = warn %v count %d, want false/1", warn, count)
	}
}

func newAuthTestClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func postAuthForm(t *testing.T, client *http.Client, target string, values url.Values, forwardedFor string) (*http.Response, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if forwardedFor != "" {
		request.Header.Set("X-Forwarded-For", forwardedFor)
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
	return response, string(body)
}

func loginFormValues(csrf, password string) url.Values {
	return url.Values{
		"csrf_token": {csrf},
		"username":   {"admin"},
		"password":   {password},
	}
}

func TestLoginFailureBackoffIsPerIPAndClearsOnSuccess(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	now := time.Now().UTC().Truncate(time.Second)
	env.server.now = func() time.Time { return now }
	env.setupAdmin(t)
	client := newAuthTestClient()
	status, body := getBody(t, client, env.http.URL+"/admin/login")
	if status != http.StatusOK {
		t.Fatalf("login page = %d", status)
	}
	csrf := extractCSRF(t, body)

	for i := 0; i < authFailureThreshold; i++ {
		response, body := postAuthForm(t, client, env.http.URL+"/admin/login", loginFormValues(csrf, "wrong-password"), "")
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("failed login %d = %d: %s", i, response.StatusCode, body)
		}
	}
	response, body := postAuthForm(t, client, env.http.URL+"/admin/login", loginFormValues(csrf, "correct-horse-battery"), "")
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("login during failure cooldown = %d: %s", response.StatusCode, body)
	}
	if got := response.Header.Get("Retry-After"); got != "30" {
		t.Fatalf("login cooldown Retry-After = %q, want 30", got)
	}
	if !strings.Contains(body, "Too many failed login attempts") {
		t.Fatal("login cooldown response lacks the failed-attempt message")
	}

	now = now.Add(30 * time.Second)
	response, body = postAuthForm(t, client, env.http.URL+"/admin/login", loginFormValues(csrf, "correct-horse-battery"), "")
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/admin" {
		t.Fatalf("login after cooldown = %d location=%q body=%s", response.StatusCode, response.Header.Get("Location"), body)
	}
	clientIP := clientIPFromURL(t, env.http.URL)
	if retry := env.server.loginFailures.retry(clientIP, now); retry != 0 {
		t.Fatalf("success did not clear login failure streak: %v", retry)
	}
}

func clientIPFromURL(t *testing.T, rawURL string) string {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Hostname()
}

func TestLoginFailuresDoNotCreateAGlobalLockout(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	env.server.cfg.TrustProxy = true
	env.server.cfg.TrustedProxyCIDRs = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	env.setupAdmin(t)
	client := newAuthTestClient()
	status, body := getBody(t, client, env.http.URL+"/admin/login")
	if status != http.StatusOK {
		t.Fatalf("login page = %d", status)
	}
	csrf := extractCSRF(t, body)

	for i := 1; i <= loginFailureAlertThreshold; i++ {
		forwarded := "198.51.100." + strconv.Itoa(i)
		response, body := postAuthForm(t, client, env.http.URL+"/admin/login", loginFormValues(csrf, "wrong-password"), forwarded)
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("distributed failure %d = %d: %s", i, response.StatusCode, body)
		}
	}
	observer := env.server.loginFailureObserver
	observer.mu.Lock()
	warned := observer.warned
	failures := observer.failures
	observer.mu.Unlock()
	if !warned || failures != loginFailureAlertThreshold {
		t.Fatalf("observer warned=%v failures=%d", warned, failures)
	}

	response, body := postAuthForm(t, client, env.http.URL+"/admin/login", loginFormValues(csrf, "correct-horse-battery"), "203.0.113.50")
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/admin" {
		t.Fatalf("login after distributed failures = %d location=%q body=%s", response.StatusCode, response.Header.Get("Location"), body)
	}
}

func passwordChangeValues(csrf, current, next string) url.Values {
	return url.Values{
		"csrf_token":       {csrf},
		"current_password": {current},
		"password":         {next},
		"password_confirm": {next},
	}
}

func TestPasswordChangeBackoffIsPerSession(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	now := time.Now().UTC().Truncate(time.Second)
	env.server.now = func() time.Time { return now }
	env.setupAdmin(t)
	status, body := getBody(t, env.client, env.http.URL+"/admin")
	if status != http.StatusOK {
		t.Fatalf("admin page = %d", status)
	}
	csrf := extractCSRF(t, body)
	const oldPassword = "correct-horse-battery"
	const newPassword = "new-correct-horse-battery"

	for i := 0; i < authFailureThreshold; i++ {
		response, body := postAuthForm(t, env.client, env.http.URL+"/admin/password", passwordChangeValues(csrf, "wrong-password", newPassword), "")
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("wrong current password %d = %d: %s", i, response.StatusCode, body)
		}
	}
	response, body := postAuthForm(t, env.client, env.http.URL+"/admin/password", passwordChangeValues(csrf, oldPassword, newPassword), "")
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("password change during cooldown = %d: %s", response.StatusCode, body)
	}
	if got := response.Header.Get("Retry-After"); got != "30" {
		t.Fatalf("password cooldown Retry-After = %q, want 30", got)
	}
	if !strings.Contains(body, "Too many failed password-change attempts") {
		t.Fatal("password cooldown response lacks the failed-attempt message")
	}

	now = now.Add(30 * time.Second)
	response, body = postAuthForm(t, env.client, env.http.URL+"/admin/password", passwordChangeValues(csrf, oldPassword, newPassword), "")
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/admin/login" {
		t.Fatalf("password change after cooldown = %d location=%q body=%s", response.StatusCode, response.Header.Get("Location"), body)
	}
}

func TestPasswordChangeIPBudgetRunsBeforeSessionLookup(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	client := newAuthTestClient()
	for i := 0; i < loginRateLimit; i++ {
		response, _ := postAuthForm(t, client, env.http.URL+"/admin/password", url.Values{}, "")
		if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/admin/login" {
			t.Fatalf("unauthenticated password-change request %d = %d location=%q", i, response.StatusCode, response.Header.Get("Location"))
		}
	}
	response, _ := postAuthForm(t, client, env.http.URL+"/admin/password", url.Values{}, "")
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("password-change request beyond IP budget = %d", response.StatusCode)
	}
	if response.Header.Get("Retry-After") == "" {
		t.Fatal("password-change rate limit response has no Retry-After")
	}
}
