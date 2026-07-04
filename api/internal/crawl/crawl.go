// Package crawl fetches documentation pages and turns them into plain text
// for ingestion. Fetching is SSRF-hardened: only http/https, no private or
// loopback destinations (checked at dial time, after DNS resolution, on every
// redirect hop), bounded response sizes and timeouts.
package crawl

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	maxBodyBytes    = 2 << 20 // 2 MiB per page
	maxRedirects    = 5
	maxSitemapLinks = 25
	fetchTimeout    = 20 * time.Second
	userAgent       = "ragdesk-crawler/1.0 (+https://github.com/thefcan/ragdesk)"
)

// ErrBlockedHost marks destinations the crawler refuses to touch.
var ErrBlockedHost = errors.New("destination host is not allowed")

// blockedIP reports whether an IP must never be fetched (SSRF guard).
func blockedIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

// ValidateURL rejects anything but plain http(s) URLs up front; the dial-time
// IP check below is the authoritative gate (it sees post-DNS addresses).
func ValidateURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, errors.New("not a valid absolute URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("only http and https URLs can be crawled")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && blockedIP(ip) {
		return nil, ErrBlockedHost
	}
	return u, nil
}

// Fetcher downloads pages within the crawler's safety limits.
type Fetcher struct {
	client *http.Client
	// AllowPrivate disables the SSRF address checks — tests only, where the
	// fake site lives on localhost.
	AllowPrivate bool
}

// NewFetcher builds the hardened HTTP client.
func NewFetcher() *Fetcher {
	f := &Fetcher{}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// The control happens here, after DNS resolution, so a hostname
		// pointing at 169.254.169.254 (or any private range) is caught no
		// matter how it was spelled — and on every redirect hop, because
		// each hop dials through this same function.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if !f.AllowPrivate && blockedIP(ip) {
					return nil, fmt.Errorf("%w: %s resolves to %s", ErrBlockedHost, host, ip)
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
		},
	}
	f.client = &http.Client{
		Timeout:   fetchTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			if _, err := ValidateURL(req.URL.String()); err != nil && !f.AllowPrivate {
				return err
			}
			return nil
		},
	}
	return f
}

// Get fetches a page and returns its body (bounded) and content type.
func (f *Fetcher) Get(ctx context.Context, rawURL string) ([]byte, string, error) {
	if _, err := ValidateURL(rawURL); err != nil && !f.AllowPrivate {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html, application/xhtml+xml, application/xml, text/plain")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("fetch %s: status %d", rawURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, "", err
	}
	return body, resp.Header.Get("Content-Type"), nil
}

// skippedTags hold no prose worth indexing.
var skippedTags = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true,
	"svg": true, "head": true, "nav": true, "footer": true, "iframe": true,
}

// blockTags end a line when their element closes, so extracted text keeps
// paragraph-ish structure for the chunker.
var blockTags = map[string]bool{
	"p": true, "div": true, "section": true, "article": true, "li": true,
	"br": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true,
	"h6": true, "tr": true, "pre": true, "blockquote": true, "main": true,
}

// ExtractText parses HTML into readable plain text and the page title.
func ExtractText(body []byte) (title, text string) {
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return "", ""
	}
	var b strings.Builder
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, skip bool) {
		switch n.Type {
		case html.ElementNode:
			if n.Data == "title" && title == "" && n.FirstChild != nil {
				title = strings.TrimSpace(n.FirstChild.Data)
			}
			if skippedTags[n.Data] {
				skip = true
			}
		case html.TextNode:
			if !skip {
				if t := strings.TrimSpace(n.Data); t != "" {
					b.WriteString(t)
					b.WriteByte(' ')
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, skip)
		}
		if n.Type == html.ElementNode && blockTags[n.Data] {
			b.WriteByte('\n')
		}
	}
	walk(doc, false)

	// Collapse blank lines so the chunker sees tidy paragraphs.
	lines := make([]string, 0, 64)
	for _, line := range strings.Split(b.String(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return title, strings.Join(lines, "\n")
}

// sitemap is the subset of the protocol the crawler consumes.
type sitemap struct {
	URLs []struct {
		Loc string `xml:"loc"`
	} `xml:"url"`
}

// ParseSitemap extracts up to maxSitemapLinks page URLs from a sitemap.xml.
func ParseSitemap(body []byte) []string {
	var sm sitemap
	if err := xml.Unmarshal(body, &sm); err != nil {
		return nil
	}
	out := make([]string, 0, len(sm.URLs))
	for _, u := range sm.URLs {
		loc := strings.TrimSpace(u.Loc)
		if loc == "" {
			continue
		}
		out = append(out, loc)
		if len(out) == maxSitemapLinks {
			break
		}
	}
	return out
}

// LooksLikeSitemap reports whether a fetched resource is a sitemap rather
// than a page.
func LooksLikeSitemap(rawURL, contentType string, body []byte) bool {
	if strings.HasSuffix(strings.ToLower(strings.SplitN(rawURL, "?", 2)[0]), "sitemap.xml") {
		return true
	}
	if strings.Contains(contentType, "xml") && strings.Contains(string(body[:min(len(body), 512)]), "<urlset") {
		return true
	}
	return false
}
