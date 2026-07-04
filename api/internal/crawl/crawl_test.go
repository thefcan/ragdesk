package crawl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateURL(t *testing.T) {
	for _, ok := range []string{"https://docs.acme.com/guide", "http://example.com/sitemap.xml"} {
		if _, err := ValidateURL(ok); err != nil {
			t.Fatalf("ValidateURL(%q) = %v, want ok", ok, err)
		}
	}
	for _, bad := range []string{
		"ftp://files.acme.com", "not a url", "javascript:alert(1)",
		"http://127.0.0.1/admin", "http://10.0.0.8/", "http://169.254.169.254/latest/meta-data/",
		"http://[::1]/", "http://0.0.0.0/",
	} {
		if _, err := ValidateURL(bad); err == nil {
			t.Fatalf("ValidateURL(%q) accepted, want rejection", bad)
		}
	}
}

func TestFetcherBlocksPrivateHosts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()

	f := NewFetcher() // AllowPrivate is false: localhost must be unreachable
	if _, _, err := f.Get(context.Background(), srv.URL); !errors.Is(err, ErrBlockedHost) {
		t.Fatalf("localhost fetch err = %v, want ErrBlockedHost", err)
	}

	f.AllowPrivate = true
	body, _, err := f.Get(context.Background(), srv.URL)
	if err != nil || string(body) != "secret" {
		t.Fatalf("AllowPrivate fetch = %q, %v", body, err)
	}
}

func TestExtractText(t *testing.T) {
	page := `<html><head><title>Install Guide</title><style>.x{}</style></head>
	<body><nav>Home | Docs</nav>
	<h1>Install</h1><p>Run <code>npm install</code> now.</p>
	<script>alert("nope")</script>
	<div>Then run init.</div><footer>© Acme</footer></body></html>`

	title, text := ExtractText([]byte(page))
	if title != "Install Guide" {
		t.Fatalf("title = %q", title)
	}
	for _, want := range []string{"Install", "Run npm install now.", "Then run init."} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
	}
	for _, banned := range []string{"alert", ".x{}", "Home | Docs", "© Acme"} {
		if strings.Contains(text, banned) {
			t.Fatalf("text leaked %q:\n%s", banned, text)
		}
	}
}

func TestParseSitemapAndDetection(t *testing.T) {
	sm := `<?xml version="1.0" encoding="UTF-8"?>
	<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
	  <url><loc>https://acme.com/a</loc></url>
	  <url><loc> https://acme.com/b </loc></url>
	  <url><loc></loc></url>
	</urlset>`
	locs := ParseSitemap([]byte(sm))
	if len(locs) != 2 || locs[0] != "https://acme.com/a" || locs[1] != "https://acme.com/b" {
		t.Fatalf("locs = %v", locs)
	}
	if !LooksLikeSitemap("https://acme.com/sitemap.xml", "text/xml", []byte(sm)) {
		t.Fatal("sitemap.xml URL not detected")
	}
	if !LooksLikeSitemap("https://acme.com/anything", "application/xml", []byte(sm)) {
		t.Fatal("xml urlset body not detected")
	}
	if LooksLikeSitemap("https://acme.com/page", "text/html", []byte("<html></html>")) {
		t.Fatal("plain page misdetected as sitemap")
	}
}
