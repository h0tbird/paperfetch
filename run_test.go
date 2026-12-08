package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const fakePDF = "%PDF-1.4\n1 0 obj << >> endobj\ntrailer << >>\n%%EOF\n"

func TestRunDownloadsOpenAccessPDFsAndResumes(t *testing.T) {
	var (
		mu   sync.Mutex
		hits = map[string]int{}
	)
	mux := http.NewServeMux()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	// Article A: Unpaywall lists a direct PDF.
	mux.HandleFunc("/unpaywall/10.1/a", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("email") != "me@example.org" {
			http.Error(w, "missing email", http.StatusUnprocessableEntity)
			return
		}
		fmt.Fprintf(w, `{"best_oa_location":{"url_for_pdf":%q}}`, srv.URL+"/a.pdf")
	})
	mux.HandleFunc("/a.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		io.WriteString(w, fakePDF)
	})

	// Article B: not in Unpaywall, but its page advertises a relative PDF link.
	mux.HandleFunc("/unpaywall/10.1/b", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"best_oa_location":null,"oa_locations":[]}`)
	})
	mux.HandleFunc("/article/b", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<html><head><meta name="citation_pdf_url" content="/files/b.pdf"></head></html>`)
	})
	mux.HandleFunc("/files/b.pdf", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, fakePDF)
	})

	// Article C: unknown to Unpaywall; its "PDF" link returns a login page.
	mux.HandleFunc("/unpaywall/10.1/c", http.NotFound)
	mux.HandleFunc("/article/c", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<meta name="citation_pdf_url" content="/files/c.pdf">`)
	})
	mux.HandleFunc("/files/c.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		io.WriteString(w, `<html>Please sign in</html>`)
	})
	mux.HandleFunc("/doi/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/article/c", http.StatusFound)
	})

	// Article D: in PubMed Central; the latest Open Data version is used.
	mux.HandleFunc("/unpaywall/10.1/d", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"best_oa_location":null}`)
	})
	mux.HandleFunc("/idconv/", func(w http.ResponseWriter, r *http.Request) {
		var records []map[string]string
		for _, id := range strings.Split(r.URL.Query().Get("ids"), ",") {
			rec := map[string]string{"requested-id": id}
			if id == "10.1/d" {
				rec["pmcid"] = "PMC123"
			}
			records = append(records, rec)
		}
		json.NewEncoder(w).Encode(map[string]any{"records": records})
	})
	mux.HandleFunc("/s3/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/s3/PMC123.2/PMC123.2.pdf" {
			io.WriteString(w, fakePDF)
			return
		}
		if r.URL.Query().Get("prefix") != "PMC123." {
			io.WriteString(w, `<ListBucketResult></ListBucketResult>`)
			return
		}
		io.WriteString(w, `<ListBucketResult>
			<Contents><Key>PMC123.1/PMC123.1.pdf</Key></Contents>
			<Contents><Key>PMC123.2/fig1.jpg</Key></Contents>
			<Contents><Key>PMC123.2/PMC123.2.pdf</Key></Contents>
		</ListBucketResult>`)
	})

	// Article E: a repository page that links its PDF without a meta tag,
	// next to an unrelated PDF that must not be taken.
	mux.HandleFunc("/unpaywall/10.1/e", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"best_oa_location":{"url_for_landing_page":%q}}`, srv.URL+"/handle/e")
	})
	mux.HandleFunc("/handle/e", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<a href="/docs/policy.pdf">Policy</a> <a href="/bitstream/9/e/paper.pdf">Full text</a>`)
	})
	mux.HandleFunc("/docs/policy.pdf", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, fakePDF)
	})
	mux.HandleFunc("/bitstream/9/e/paper.pdf", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, fakePDF)
	})

	dir := t.TempDir()
	articles := []Article{
		{Title: "Alpha study", Year: "2024", Authors: "Doe, Jane and Roe, Rick", DOI: "10.1/a"},
		{Title: "Beta study", Year: "2023", Authors: "Smith, Ann", DOI: "10.1/b", URL: srv.URL + "/article/b"},
		{Title: "Gamma study", Year: "2022", Authors: "Li, Wei", DOI: "10.1/c", URL: srv.URL + "/article/c"},
		{Title: "Delta study", Year: "2021", Authors: "Kim, Min", DOI: "10.1/d"},
		{Title: "Epsilon study", Year: "2020", Authors: "Silva, Ana", DOI: "10.1/e"},
	}
	input := filepath.Join(dir, "articles.json")
	data, _ := json.Marshal(articles)
	if err := os.WriteFile(input, data, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Input:         input,
		OutDir:        filepath.Join(dir, "papers"),
		Email:         "me@example.org",
		Workers:       2,
		Timeout:       5 * time.Second,
		UnpaywallBase: srv.URL + "/unpaywall/",
		DOIBase:       srv.URL + "/doi/",
		IDConvBase:    srv.URL + "/idconv/",
		PMCBase:       srv.URL + "/s3/",
	}

	summary, err := Run(context.Background(), cfg, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Summary{Downloaded: 4, Failed: 1}); summary != want {
		t.Fatalf("first run summary = %+v, want %+v", summary, want)
	}

	manifest, err := loadManifest(manifestPath(cfg.OutDir))
	if err != nil {
		t.Fatal(err)
	}
	wantSources := map[int]string{
		0: srv.URL + "/a.pdf",
		1: srv.URL + "/files/b.pdf",
		3: srv.URL + "/s3/PMC123.2/PMC123.2.pdf",
		4: srv.URL + "/bitstream/9/e/paper.pdf",
	}
	for i, wantSource := range wantSources {
		a := articles[i]
		e := manifest.entries[a.ID()]
		if e == nil || e.Status != statusDownloaded || e.Source != wantSource || e.File != a.FileName() {
			t.Fatalf("manifest entry for %s = %+v, want download from %s", a.DOI, e, wantSource)
		}
		got, err := os.ReadFile(filepath.Join(cfg.OutDir, e.File))
		if err != nil || string(got) != fakePDF {
			t.Fatalf("saved PDF for %s = %q, %v", a.DOI, got, err)
		}
		if info, _ := os.Stat(filepath.Join(cfg.OutDir, e.File)); info.Mode().Perm() != 0o644 {
			t.Fatalf("saved PDF mode = %v, want 0644", info.Mode().Perm())
		}
	}
	if e := manifest.entries[articles[2].ID()]; e == nil || e.Status != statusNotFound || e.File != "" {
		t.Fatalf("manifest entry for login-page article = %+v, want not_found", e)
	}
	if _, err := os.Stat(filepath.Join(cfg.OutDir, articles[2].FileName())); !os.IsNotExist(err) {
		t.Fatalf("an HTML login page was saved as a PDF")
	}
	leftovers, _ := filepath.Glob(filepath.Join(cfg.OutDir, ".*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}

	// A second run skips finished downloads and only retries the missing one.
	mu.Lock()
	clear(hits)
	mu.Unlock()
	summary, err = Run(context.Background(), cfg, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Summary{Skipped: 4, Failed: 1}); summary != want {
		t.Fatalf("second run summary = %+v, want %+v", summary, want)
	}
	mu.Lock()
	defer mu.Unlock()
	retried := map[string]bool{"/unpaywall/10.1/c": true, "/article/c": true, "/files/c.pdf": true, "/doi/10.1/c": true, "/idconv/": true}
	for path := range hits {
		if !retried[path] {
			t.Fatalf("second run requested %s for an already downloaded article", path)
		}
	}
	if hits["/unpaywall/10.1/c"] == 0 {
		t.Fatal("second run did not retry the article that was not found")
	}
}

func TestRunStopsWhenUnpaywallRejectsEmail(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"error": true, "message": "Please use your own email address in API calls."}`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	input := filepath.Join(dir, "articles.json")
	if err := os.WriteFile(input, []byte(`[{"title":"A","doi":"10.1/a"},{"title":"B","doi":"10.1/b"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Run(context.Background(), Config{
		Input: input, OutDir: filepath.Join(dir, "papers"), Email: "x@example.com", Workers: 1,
		Timeout: 5 * time.Second, UnpaywallBase: srv.URL + "/", DOIBase: srv.URL + "/doi/",
	}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "Please use your own email") {
		t.Fatalf("Run error = %v, want Unpaywall's email rejection", err)
	}
	if requests != 1 {
		t.Fatalf("made %d requests after the email was rejected, want 1", requests)
	}
}

func TestPMCIDFromURLs(t *testing.T) {
	cases := map[string]string{
		"https://pmc.ncbi.nlm.nih.gov/articles/PMC11361784/pdf/JSLHR-66-4739.pdf": "PMC11361784",
		"https://www.ncbi.nlm.nih.gov/pmc/articles/pmc42/":                        "PMC42",
		"https://europepmc.org/articles/PMC7/":                                    "PMC7",
		"https://example.org/files/PMC99.pdf":                                     "",
	}
	for u, want := range cases {
		if got := pmcIDFromURLs([]string{u}); got != want {
			t.Errorf("pmcIDFromURLs(%q) = %q, want %q", u, got, want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	fallback := 2 * time.Second
	cases := map[string]time.Duration{
		"":        fallback,
		"5":       5 * time.Second,
		"9999":    maxRetryWait,
		"garbage": fallback,
	}
	for header, want := range cases {
		if got := retryAfter(header, fallback); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", header, got, want)
		}
	}
	date := time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat)
	if got := retryAfter(date, fallback); got <= 0 || got > 10*time.Second {
		t.Errorf("retryAfter(HTTP date) = %v, want about 10s", got)
	}
}
