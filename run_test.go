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

	// Article F: Unpaywall's PDF is a supplement; the article page has the real one.
	mux.HandleFunc("/unpaywall/10.1/f", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"best_oa_location":{"url_for_pdf":%q,"url_for_landing_page":%q}}`, srv.URL+"/f-supplement.pdf", srv.URL+"/handle/f")
	})
	mux.HandleFunc("/f-supplement.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Write(supplementPDF)
	})
	mux.HandleFunc("/handle/f", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<meta name="citation_pdf_url" content="/f-article.pdf">`)
	})
	mux.HandleFunc("/f-article.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Write(articlePDF)
	})

	// Article G: the only PDF available does not contain the title.
	mux.HandleFunc("/unpaywall/10.1/g", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"best_oa_location":{"url_for_pdf":%q}}`, srv.URL+"/g-supplement.pdf")
	})
	mux.HandleFunc("/g-supplement.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Write(supplementPDF)
	})

	// Article H: free to read on a page without a PDF link; its article URL is
	// a Scopus record, which must not be requested.
	mux.HandleFunc("/unpaywall/10.1/h", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"best_oa_location":{"url_for_landing_page":%q}}`, srv.URL+"/read/h")
	})
	mux.HandleFunc("/read/h", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<p>Read online.</p>`)
	})

	dir := t.TempDir()
	articles := []Article{
		{Title: "Alpha study", Year: "2024", Authors: "Doe, Jane and Roe, Rick", DOI: "10.1/a"},
		{Title: "Beta study", Year: "2023", Authors: "Smith, Ann", DOI: "10.1/b", URL: srv.URL + "/article/b"},
		{Title: "Gamma study", Year: "2022", Authors: "Li, Wei", DOI: "10.1/c", URL: srv.URL + "/article/c"},
		{Title: "Delta study", Year: "2021", Authors: "Kim, Min", DOI: "10.1/d"},
		{Title: "Epsilon study", Year: "2020", Authors: "Silva, Ana", DOI: "10.1/e"},
		{Title: testArticleTitle, Year: "2019", Authors: "Nowak, Ewa", DOI: "10.1/f"},
		{Title: "Grammatical gender acquisition in bilingual preschoolers", Year: "2018", Authors: "Berg, Ola", DOI: "10.1/g"},
		{Title: "Eta study", Year: "2017", Authors: "Ruiz, Eva", DOI: "10.1/h", URL: "https://www.scopus.com/pages/publications/1"},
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
	if want := (Summary{Downloaded: 6, Failed: 2}); summary != want {
		t.Fatalf("first run summary = %+v, want %+v", summary, want)
	}

	manifest, err := loadManifest(manifestPath(cfg.OutDir))
	if err != nil {
		t.Fatal(err)
	}
	type want struct {
		source, check string
		body          []byte
	}
	wants := map[int]want{
		0: {srv.URL + "/a.pdf", checkUnverified, []byte(fakePDF)},
		1: {srv.URL + "/files/b.pdf", checkUnverified, []byte(fakePDF)},
		3: {srv.URL + "/s3/PMC123.2/PMC123.2.pdf", checkUnverified, []byte(fakePDF)},
		4: {srv.URL + "/bitstream/9/e/paper.pdf", checkUnverified, []byte(fakePDF)},
		5: {srv.URL + "/f-article.pdf", checkTitleFound, articlePDF},
		6: {srv.URL + "/g-supplement.pdf", checkTitleNotFound, supplementPDF},
	}
	for i, w := range wants {
		a := articles[i]
		e := manifest.entries[a.ID()]
		if e == nil || e.Status != statusDownloaded || e.Source != w.source || e.Check != w.check || e.File != a.FileName() {
			t.Fatalf("manifest entry for %s = %+v, want download from %s with check %s", a.DOI, e, w.source, w.check)
		}
		got, err := os.ReadFile(filepath.Join(cfg.OutDir, e.File))
		if err != nil || string(got) != string(w.body) {
			t.Fatalf("saved PDF for %s has unexpected content (%v)", a.DOI, err)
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
	h := manifest.entries[articles[7].ID()]
	if h == nil || h.Status != statusNotFound || h.FreeCopy != srv.URL+"/read/h" || h.LandingURL != "https://doi.org/10.1/h" {
		t.Fatalf("manifest entry for free-to-read article = %+v, want free_copy %s and a doi.org landing URL", h, srv.URL+"/read/h")
	}
	for _, n := range h.Notes {
		if strings.Contains(n, "scopus") {
			t.Fatalf("Scopus record was requested: %q", n)
		}
	}
	leftovers, _ := filepath.Glob(filepath.Join(cfg.OutDir, ".*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}

	// A second run skips finished downloads and, without -retry, earlier misses.
	mu.Lock()
	clear(hits)
	mu.Unlock()
	summary, err = Run(context.Background(), cfg, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Summary{Skipped: 6, NotRetried: 2}); summary != want {
		t.Fatalf("second run summary = %+v, want %+v", summary, want)
	}
	mu.Lock()
	if len(hits) != 0 {
		t.Fatalf("second run made requests: %v", hits)
	}
	clear(hits)
	mu.Unlock()

	// With -retry, only the earlier misses are tried again.
	cfg.Retry = true
	summary, err = Run(context.Background(), cfg, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Summary{Skipped: 6, Failed: 2}); summary != want {
		t.Fatalf("retry run summary = %+v, want %+v", summary, want)
	}
	mu.Lock()
	defer mu.Unlock()
	retried := map[string]bool{
		"/unpaywall/10.1/c": true, "/article/c": true, "/files/c.pdf": true, "/doi/10.1/c": true,
		"/unpaywall/10.1/h": true, "/read/h": true, "/doi/10.1/h": true, "/idconv/": true,
	}
	for path := range hits {
		if !retried[path] {
			t.Fatalf("retry run requested %s for an already downloaded article", path)
		}
	}
	if hits["/unpaywall/10.1/c"] == 0 || hits["/unpaywall/10.1/h"] == 0 {
		t.Fatal("retry run did not retry the articles that were not found")
	}
}

func TestCheckPDF(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	article, supplement, empty := write("a.pdf", articlePDF), write("s.pdf", supplementPDF), write("e.pdf", []byte(fakePDF))
	labelled := write("l.pdf", labelledSupplementPDF)
	// sameField shares the field's common words with the article ("children",
	// "developmental language disorder") but is a different paper.
	const sameField = "Narrative skills of bilingual children with developmental language disorder"
	cases := []struct {
		path string
		a    Article
		want string
	}{
		{article, Article{Title: testArticleTitle}, checkTitleFound},
		{article, Article{Title: sameField}, checkTitleNotFound},
		{article, Article{Title: sameField, DOI: testArticleDOI}, checkDOIFound},
		{supplement, Article{Title: testArticleTitle}, checkTitleNotFound},
		{labelled, Article{Title: testArticleTitle, DOI: testArticleDOI}, checkSupplement},
		{empty, Article{Title: testArticleTitle, DOI: testArticleDOI}, checkUnverified},
	}
	for _, c := range cases {
		if got := checkPDF(c.path, c.a); got != c.want {
			t.Errorf("checkPDF(%s, %+v) = %s, want %s", filepath.Base(c.path), c.a, got, c.want)
		}
	}
}

const (
	testArticleTitle = "Phonological working memory in children with developmental language disorder"
	testArticleDOI   = "10.5937/istrped2501039c"
)

var (
	// articlePDF has the title and DOI on its first page, with the missing
	// word breaks that real PDF text extraction often produces.
	articlePDF = textPDF(
		"Research in Pedagogy, Vol. 15, No. 1, 2025. DOI: 10.5937/ISTRPED2501039C",
		"PhonologicalWorkingMemory in Children with Developmental",
		"Language Disorder",
		strings.Repeat("Abstract text about repetition tasks and sentence recall in school-age participants. ", 12),
	)
	// supplementPDF is a supplementary table that never mentions the title.
	supplementPDF = textPDF(
		"Table S1. Logistic mixed effects model for pre- and post-test scores.",
		strings.Repeat("Random effects SD Participant Intercept Item Fixed effect b SE z p Posttest 0.73 0.20 3.56. ", 12),
	)
	// labelledSupplementPDF is supplementary material that prints the
	// article's title and DOI, as journals such as JSLHR do.
	labelledSupplementPDF = textPDF(
		"Supplemental Material S1, Colic, Phonological Working Memory in Children with",
		"Developmental Language Disorder, Research in Pedagogy, https://doi.org/10.5937/istrped2501039c",
		strings.Repeat("Nonword repetition test list A trial items and scoring rules for each syllable. ", 12),
	)
)

// textPDF builds a minimal one-page PDF that shows lines of text.
func textPDF(lines ...string) []byte {
	var content strings.Builder
	content.WriteString("BT /F1 10 Tf 40 760 Td 12 TL\n")
	for _, line := range lines {
		for len(line) > 0 {
			n := min(len(line), 90)
			chunk := strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`).Replace(line[:n])
			fmt.Fprintf(&content, "(%s) Tj T*\n", chunk)
			line = line[n:]
		}
	}
	content.WriteString("ET")

	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", content.Len(), content.String()),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
	}
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, obj := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return []byte(b.String())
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
