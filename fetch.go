package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

const (
	maxAttempts  = 3
	maxPDFBytes  = 300 << 20
	maxHTMLBytes = 5 << 20
	maxRetryWait = time.Minute
)

// Fetcher finds and downloads PDFs. It only follows links that are publicly
// advertised; it never tries to get around logins or paywalls.
type Fetcher struct {
	client        *http.Client
	limiter       *hostLimiter
	email         string
	unpaywallBase string
	doiBase       string
	idconvBase    string
	pmcBase       string
	pmcids        map[string]string // lowercase DOI -> PMC ID; filled before workers start
	userAgent     string
}

func newFetcher(cfg Config) *Fetcher {
	jar, _ := cookiejar.New(nil)
	return &Fetcher{
		client:        &http.Client{Timeout: cfg.Timeout, Jar: jar},
		limiter:       &hostLimiter{delay: cfg.HostDelay, next: map[string]time.Time{}},
		email:         cfg.Email,
		unpaywallBase: cfg.UnpaywallBase,
		doiBase:       cfg.DOIBase,
		idconvBase:    cfg.IDConvBase,
		pmcBase:       cfg.PMCBase,
		pmcids:        map[string]string{},
		userAgent:     "paperfetch/0.1 (mailto:" + cfg.Email + ")",
	}
}

// FetchResult describes where a PDF came from, or why none was found.
type FetchResult struct {
	Source string
	Notes  []string
}

type candidate struct {
	url        string
	followHTML bool // look inside HTML pages for an advertised PDF link
}

// Fetch tries every known location for the article and saves the first real
// PDF to dest. The returned error is non-nil only when ctx is cancelled.
func (f *Fetcher) Fetch(ctx context.Context, a Article, dest string) (FetchResult, error) {
	var res FetchResult
	var candidates []candidate
	doi := strings.TrimSpace(a.DOI)

	if doi != "" {
		pdfs, pages, err := f.unpaywall(ctx, doi)
		switch {
		case ctx.Err() != nil:
			return res, ctx.Err()
		case err != nil:
			res.Notes = append(res.Notes, "unpaywall: "+err.Error())
		case len(pdfs)+len(pages) == 0:
			res.Notes = append(res.Notes, "unpaywall: no open-access copy listed")
		}

		// PubMed Central blocks automated downloads from its website, so
		// PMC copies are fetched from NCBI's official Open Data bucket instead.
		pmcid := f.pmcids[strings.ToLower(doi)]
		if pmcid == "" {
			pmcid = pmcIDFromURLs(append(pdfs, pages...))
		}
		if pmcid != "" {
			u, err := f.pmcPDF(ctx, pmcid)
			switch {
			case ctx.Err() != nil:
				return res, ctx.Err()
			case err != nil:
				res.Notes = append(res.Notes, "pmc open data: "+err.Error())
			case u == "":
				res.Notes = append(res.Notes, "pmc open data: no PDF for "+pmcid)
			default:
				candidates = append(candidates, candidate{u, false})
			}
		}

		for _, u := range pdfs {
			candidates = append(candidates, candidate{u, true})
		}
		for _, u := range pages {
			candidates = append(candidates, candidate{u, true})
		}
	}
	if u := strings.TrimSpace(a.URL); u != "" {
		candidates = append(candidates, candidate{u, true})
	}
	if doi != "" {
		candidates = append(candidates, candidate{f.doiBase + doi, true})
	}
	if len(candidates) == 0 {
		res.Notes = append(res.Notes, "no DOI or URL to try")
		return res, nil
	}

	tried := map[string]bool{}
	for _, c := range candidates {
		source, notes, err := f.try(ctx, c, doi, dest, tried)
		res.Notes = append(res.Notes, notes...)
		if err != nil {
			return res, err
		}
		if source != "" {
			res.Source = source
			return res, nil
		}
	}
	return res, nil
}

// try downloads c.url. If it is a PDF it is saved; if it is an HTML page and
// c.followHTML is set, PDF links advertised in the page are tried in turn.
func (f *Fetcher) try(ctx context.Context, c candidate, doi, dest string, tried map[string]bool) (string, []string, error) {
	if tried[c.url] {
		return "", nil, nil
	}
	tried[c.url] = true

	resp, err := f.get(ctx, c.url, "application/pdf,text/html;q=0.9,*/*;q=0.8")
	if err != nil {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		return "", []string{c.url + ": " + err.Error()}, nil
	}
	defer resp.Body.Close()

	body := bufio.NewReaderSize(resp.Body, 4096)
	head, _ := body.Peek(1024)
	if bytes.Contains(head, []byte("%PDF-")) {
		if err := savePDF(body, dest); err != nil {
			if ctx.Err() != nil {
				return "", nil, ctx.Err()
			}
			return "", []string{c.url + ": " + err.Error()}, nil
		}
		return c.url, nil, nil
	}

	contentType := resp.Header.Get("Content-Type")
	if !c.followHTML || !strings.Contains(strings.ToLower(contentType), "html") {
		return "", []string{fmt.Sprintf("%s: not a PDF (%s)", c.url, orUnknown(contentType))}, nil
	}
	page, err := io.ReadAll(io.LimitReader(body, maxHTMLBytes))
	if err != nil {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		return "", []string{c.url + ": " + err.Error()}, nil
	}
	links := pdfLinks(page, resp.Request.URL, doi)
	if len(links) == 0 {
		return "", []string{c.url + ": page has no advertised PDF link"}, nil
	}

	var notes []string
	for _, link := range links {
		source, more, err := f.try(ctx, candidate{link, false}, doi, dest, tried)
		notes = append(notes, more...)
		if err != nil || source != "" {
			return source, notes, err
		}
	}
	return "", notes, nil
}

type unpaywallLocation struct {
	URLForPDF         string `json:"url_for_pdf"`
	URLForLandingPage string `json:"url_for_landing_page"`
}

type unpaywallResponse struct {
	Best      *unpaywallLocation  `json:"best_oa_location"`
	Locations []unpaywallLocation `json:"oa_locations"`
}

// unpaywall returns the open-access PDF links and landing pages known for doi,
// best location first.
func (f *Fetcher) unpaywall(ctx context.Context, doi string) (pdfs, pages []string, err error) {
	endpoint := f.unpaywallBase + (&url.URL{Path: doi}).EscapedPath() + "?email=" + url.QueryEscape(f.email)
	resp, err := f.get(ctx, endpoint, "application/json")
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	var r unpaywallResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxHTMLBytes)).Decode(&r); err != nil {
		return nil, nil, fmt.Errorf("invalid response: %w", err)
	}
	locations := r.Locations
	if r.Best != nil {
		locations = append([]unpaywallLocation{*r.Best}, locations...)
	}
	seen := map[string]bool{}
	add := func(list *[]string, u string) {
		if u = strings.TrimSpace(u); u != "" && !seen[u] {
			seen[u] = true
			*list = append(*list, u)
		}
	}
	for _, l := range locations {
		add(&pdfs, l.URLForPDF)
	}
	for _, l := range locations {
		add(&pages, l.URLForLandingPage)
	}
	return pdfs, pages, nil
}

// checkEmail makes one Unpaywall request up front, so a rejected email
// address stops the run instead of failing every lookup.
func (f *Fetcher) checkEmail(ctx context.Context, queue []Article) error {
	for _, a := range queue {
		if doi := strings.TrimSpace(a.DOI); doi != "" {
			_, _, err := f.unpaywall(ctx, doi)
			var httpErr *HTTPError
			if errors.As(err, &httpErr) && httpErr.Status == http.StatusUnprocessableEntity {
				return fmt.Errorf("Unpaywall rejected the email %q: %s", f.email, httpErr.Message)
			}
			return nil
		}
	}
	return nil
}

// pdfLinks returns PDF URLs advertised by an article page through the
// citation_pdf_url meta tag (used by Google Scholar) or a PDF alternate link.
// Without those, it falls back to ordinary links to .pdf files that are
// clearly this article's: repository files (DSpace "/bitstream/") or links
// containing the DOI. Other PDFs on the page, such as policies, are ignored.
func pdfLinks(page []byte, base *url.URL, doi string) []string {
	var links, anchors []string
	seen := map[string]bool{}
	resolve := func(ref string) string {
		u, err := base.Parse(strings.TrimSpace(ref))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || seen[u.String()] {
			return ""
		}
		seen[u.String()] = true
		return u.String()
	}
	add := func(ref string) {
		if u := resolve(ref); u != "" {
			links = append(links, u)
		}
	}

	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			if len(links) == 0 {
				return anchors
			}
			return links
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			attrs := map[string]string{}
			for _, a := range t.Attr {
				attrs[strings.ToLower(a.Key)] = a.Val
			}
			switch t.Data {
			case "meta":
				if strings.EqualFold(attrs["name"], "citation_pdf_url") && attrs["content"] != "" {
					add(attrs["content"])
				}
			case "link":
				if strings.EqualFold(attrs["type"], "application/pdf") && attrs["href"] != "" {
					add(attrs["href"])
				}
			case "a":
				if href := attrs["href"]; href != "" && isArticlePDFLink(base, href, doi) {
					if u := resolve(href); u != "" {
						anchors = append(anchors, u)
					}
				}
			}
		}
	}
}

func isArticlePDFLink(base *url.URL, href, doi string) bool {
	u, err := base.Parse(strings.TrimSpace(href))
	if err != nil {
		return false
	}
	path, err := url.PathUnescape(u.EscapedPath())
	if err != nil {
		path = u.Path
	}
	path = strings.ToLower(path)
	if !strings.HasSuffix(path, ".pdf") {
		return false
	}
	if strings.Contains(path, "/bitstream/") {
		return true
	}
	doi = strings.ToLower(doi)
	return doi != "" && (strings.Contains(path, doi) || strings.Contains(path, strings.ReplaceAll(doi, "/", "_")))
}

// savePDF streams r into dest through a temporary file, so a partial
// download never looks like a finished one.
func savePDF(r io.Reader, dest string) error {
	tmp, err := os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".part-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	n, err := io.Copy(tmp, io.LimitReader(r, maxPDFBytes+1))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if n > maxPDFBytes {
		return fmt.Errorf("PDF larger than %d MB", maxPDFBytes>>20)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}

// get performs a GET request, waiting for the per-host delay and retrying
// rate-limited, server and network errors with backoff.
func (f *Fetcher) get(ctx context.Context, rawURL, accept string) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("unsupported URL")
	}
	for attempt := 1; ; attempt++ {
		if err := f.limiter.wait(ctx, u.Host); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", f.userAgent)
		req.Header.Set("Accept", accept)

		resp, err := f.client.Do(req)
		backoff := time.Duration(1<<attempt) * time.Second
		if err != nil {
			if ctx.Err() != nil || attempt == maxAttempts {
				return nil, err
			}
			if err := sleep(ctx, backoff); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()

		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if !retryable || attempt == maxAttempts {
			return nil, newHTTPError(resp.StatusCode, errBody)
		}
		if err := sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), backoff)); err != nil {
			return nil, err
		}
	}
}

// HTTPError is a non-2xx response, with the server's explanation when it
// sends one as a JSON "message" field (as Unpaywall does).
type HTTPError struct {
	Status  int
	Message string
}

func newHTTPError(status int, body []byte) *HTTPError {
	var payload struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &payload)
	return &HTTPError{Status: status, Message: strings.TrimSpace(payload.Message)}
}

func (e *HTTPError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
}

// retryAfter parses a Retry-After header (seconds or HTTP date), capped at maxRetryWait.
func retryAfter(value string, fallback time.Duration) time.Duration {
	wait := fallback
	if secs, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && secs >= 0 {
		wait = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(value); err == nil {
		wait = time.Until(t)
	}
	return max(0, min(wait, maxRetryWait))
}

// hostLimiter spaces out requests to the same host by at least delay.
type hostLimiter struct {
	mu    sync.Mutex
	delay time.Duration
	next  map[string]time.Time
}

func (l *hostLimiter) wait(ctx context.Context, host string) error {
	if l.delay <= 0 {
		return ctx.Err()
	}
	l.mu.Lock()
	now := time.Now()
	slot := l.next[host]
	if slot.Before(now) {
		slot = now
	}
	l.next[host] = slot.Add(l.delay)
	l.mu.Unlock()
	return sleep(ctx, time.Until(slot))
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown content type"
	}
	return s
}
