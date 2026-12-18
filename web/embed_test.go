package web

import (
	"bytes"
	"testing"
)

func TestAppScriptDerivesFileLinksFromIDsAndValidatesSessionURLs(t *testing.T) {
	script, err := FS.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		"link.href = item.pageURL",
		"open.href = file.page_url",
		"pageURL: file.page_url",
	} {
		if bytes.Contains(script, []byte(forbidden)) {
			t.Errorf("app script still trusts a stored or response page URL: %s", forbidden)
		}
	}
	for _, required := range []string{
		"function filePagePath(id)",
		`return "/f/" + encodeURIComponent(String(id || ""));`,
		`parsed.protocol === "http:" || parsed.protocol === "https:"`,
		`parsed.username === "" && parsed.password === ""`,
	} {
		if !bytes.Contains(script, []byte(required)) {
			t.Errorf("app script is missing URL-safety guard: %s", required)
		}
	}
}
