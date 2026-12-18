package server

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func getBrowserPage(t *testing.T, client *http.Client, target string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Sec-Fetch-Mode", "navigate")
	request.Header.Set("Sec-Fetch-Dest", "document")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}

func TestFilePagesOptOutOfIndexingAndIgnoreNonNavigationViews(t *testing.T) {
	env := newTestEnv(t, 20<<20, 5<<20)
	result := env.upload(t, "", "unlisted.txt", []byte("do not index"))
	if result.Status != http.StatusCreated {
		t.Fatalf("upload status = %d: %s", result.Status, result.Body)
	}

	response, err := env.client.Get(env.http.URL + "/f/" + result.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("file page status = %d", response.StatusCode)
	}
	if got := response.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("X-Robots-Tag = %q, want noindex, nofollow", got)
	}
	if !strings.Contains(string(body), `<meta name="robots" content="noindex,nofollow">`) {
		t.Fatal("file page lacks robots meta tag")
	}
	file, err := env.store.FileByID(t.Context(), result.ID)
	if err != nil {
		t.Fatal(err)
	}
	if file.Views != 0 {
		t.Fatalf("crawler-style GET incremented views to %d", file.Views)
	}

	response, err = env.client.Get(env.http.URL + "/f/" + result.ID + "/download")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("page download status = %d", response.StatusCode)
	}
	if got := response.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("download X-Robots-Tag = %q, want noindex, nofollow", got)
	}

	status, robots := getBody(t, env.client, env.http.URL+"/robots.txt")
	if status != http.StatusOK || !strings.Contains(robots, "Disallow: /f/") {
		t.Fatalf("robots.txt status=%d body=%q, want Disallow: /f/", status, robots)
	}
}
