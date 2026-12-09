package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestImportPDFsFilesMatchingDownloads(t *testing.T) {
	dir := t.TempDir()
	downloads := filepath.Join(dir, "Downloads")
	if err := os.Mkdir(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	byDOI := Article{Title: "A completely different title in the article list", Year: "2025", Authors: "Colic, Gordana", DOI: testArticleDOI}
	byTitle := Article{Title: "Logistic mixed effects model for pre- and post-test scores", Year: "2024", Authors: "Hiebert, Lisa"}
	other := Article{Title: "Narrative skills of bilingual children", Year: "2020", Authors: "Ruiz, Eva", DOI: "10.1234/other-article"}
	cfg := Config{Input: writeArticles(t, dir, byDOI, byTitle, other), OutDir: filepath.Join(dir, "papers")}

	files := map[string][]byte{
		"article_SuppS1.pdf": labelledSupplementPDF, // byDOI's supplement: has its DOI and title
		"download.pdf":       articlePDF,            // carries byDOI's DOI
		"download (1).pdf":   articlePDF,            // the same article saved twice
		"supplement-s1.PDF":  supplementPDF,         // byTitle's title, no DOI
		"invoice.pdf":        textPDF(strings.Repeat("Invoice number 42 for hosting services, total amount due in euros. ", 12)),
		"notes.txt":          []byte("not a PDF"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(downloads, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	summary, err := ImportPDFs(cfg, downloads, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ImportSummary{Imported: 2, Duplicates: 1, Unmatched: 2}); summary != want {
		t.Fatalf("summary = %+v, want %+v", summary, want)
	}

	m, err := loadManifest(manifestPath(cfg.OutDir))
	if err != nil {
		t.Fatal(err)
	}
	for a, check := range map[Article]string{byDOI: checkDOIFound, byTitle: checkTitleFound} {
		e := m.entries[a.ID()]
		if e == nil || e.Status != statusDownloaded || e.Check != check || !strings.HasPrefix(e.Source, "manual: ") {
			t.Fatalf("manifest entry for %q = %+v, want downloaded by hand with check %s", a.Title, e, check)
		}
		info, err := os.Stat(filepath.Join(cfg.OutDir, a.FileName()))
		if err != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("imported file for %q: %v, %v", a.Title, info, err)
		}
	}
	if m.entries[other.ID()] != nil {
		t.Fatal("an article was recorded without a matching PDF")
	}
	left, _ := os.ReadDir(downloads)
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	joined := strings.Join(names, ",")
	if len(names) != 4 || !strings.Contains(joined, "article_SuppS1.pdf") || !strings.Contains(joined, "invoice.pdf") || !strings.Contains(joined, "notes.txt") {
		t.Fatalf("files left in the download folder = %v, want the supplement, the duplicate, the invoice and the notes", names)
	}

	if _, err := ImportPDFs(cfg, cfg.OutDir, io.Discard); err == nil {
		t.Fatal("importing from the output folder should be refused")
	}
}

func TestMatchPageNeedsAClearTitleLead(t *testing.T) {
	page := pageKeyOf(t, articlePDF)
	same := Article{Title: testArticleTitle}
	// Two list entries with the same title cannot be told apart.
	if i, _ := matchPage(page, []Article{same, {Title: testArticleTitle + "."}}); i != -1 {
		t.Fatalf("matchPage picked %d for two indistinguishable titles", i)
	}
	if i, check := matchPage(page, []Article{{Title: "Narrative skills of bilingual children"}, same}); i != 1 || check != checkTitleFound {
		t.Fatalf("matchPage = %d, %s; want 1, %s", i, check, checkTitleFound)
	}
}

func TestOpenMissingOpensPagesInBatches(t *testing.T) {
	dir := t.TempDir()
	arts := []Article{
		{Title: "Downloaded", DOI: "10.1/done"},
		{Title: "Free on PMC", DOI: "10.1/pmc"},
		{Title: "Paywalled", DOI: "10.1/pay", URL: "https://publisher.example/pay"},
		{Title: "Not tried yet", DOI: "10.1/new"},
		{Title: "Repository copy", DOI: "10.1/repo"},
	}
	cfg := Config{Input: writeArticles(t, dir, arts...), OutDir: filepath.Join(dir, "papers"), Batch: 2}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	m, _ := loadManifest(manifestPath(cfg.OutDir))
	now := time.Now()
	for _, e := range []struct {
		a     Article
		entry Entry
	}{
		{arts[0], Entry{Status: statusDownloaded, File: arts[0].FileName()}},
		{arts[1], Entry{Status: statusNotFound, FreeCopy: "https://pmc.ncbi.nlm.nih.gov/articles/PMC1/"}},
		{arts[2], Entry{Status: statusNotFound, LandingURL: "https://publisher.example/pay"}},
		{arts[4], Entry{Status: statusNotFound, FreeCopy: "https://repo.example/1"}},
	} {
		e.entry.Title, e.entry.UpdatedAt = e.a.Title, now
		if err := m.put(e.a.ID(), &e.entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfg.OutDir, arts[0].FileName()), articlePDF, 0o644); err != nil {
		t.Fatal(err)
	}

	var opened []string
	open := func(u string) error { opened = append(opened, u); return nil }
	if err := OpenMissing(cfg, strings.NewReader("q\n"), io.Discard, open); err != nil {
		t.Fatal(err)
	}
	if want := []string{"https://pmc.ncbi.nlm.nih.gov/articles/PMC1/", "https://repo.example/1"}; strings.Join(opened, " ") != strings.Join(want, " ") {
		t.Fatalf("after stopping at the first prompt, opened %v, want the free copies first: %v", opened, want)
	}

	opened = nil
	if err := OpenMissing(cfg, strings.NewReader("\n"), io.Discard, open); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 3 || opened[2] != "https://publisher.example/pay" {
		t.Fatalf("after Enter, opened %v, want all three missing articles", opened)
	}
}

func TestOpenMissingFiltersByHost(t *testing.T) {
	dir := t.TempDir()
	elsevier := Article{Title: "Elsevier with repository copy", DOI: "10.1016/j.x.1"}
	wiley := Article{Title: "Wiley", DOI: "10.1111/y.2"}
	other := Article{Title: "Unknown publisher", DOI: "10.9999/z.3"}
	cfg := Config{Input: writeArticles(t, dir, elsevier, wiley, other), OutDir: filepath.Join(dir, "papers"), Batch: 10}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	m, _ := loadManifest(manifestPath(cfg.OutDir))
	for _, a := range []Article{elsevier, wiley, other} {
		e := Entry{Title: a.Title, Status: statusNotFound, LandingURL: "https://doi.org/" + a.DOI, UpdatedAt: time.Now()}
		if a == elsevier {
			e.FreeCopy = "https://repo.example/elsevier.pdf"
		}
		if err := m.put(a.ID(), &e); err != nil {
			t.Fatal(err)
		}
	}

	run := func(hosts string) string {
		var opened []string
		cfg.Hosts = hosts
		err := OpenMissing(cfg, strings.NewReader(""), io.Discard, func(u string) error { opened = append(opened, u); return nil })
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(opened, " ")
	}
	// The repository copy is not on ScienceDirect, so the DOI page is opened.
	if got, want := run("sciencedirect"), "https://doi.org/10.1016/j.x.1"; got != want {
		t.Fatalf("-host sciencedirect opened %q, want %q", got, want)
	}
	if got, want := run("repo.example, WILEY"), "https://repo.example/elsevier.pdf https://doi.org/10.1111/y.2"; got != want {
		t.Fatalf("-host repo.example,WILEY opened %q, want %q", got, want)
	}
	if got := run("nowhere.example"); got != "" {
		t.Fatalf("-host nowhere.example opened %q, want nothing", got)
	}
	if got := run(""); strings.Count(got, "http") != 3 {
		t.Fatalf("without -host opened %q, want all three", got)
	}

	var out strings.Builder
	if err := ListHosts(cfg, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1  doi.org", "1  sciencedirect.com", "1  repo.example", "-host doi.org"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("ListHosts output lacks %q:\n%s", want, out.String())
		}
	}
}

func writeArticles(t *testing.T, dir string, articles ...Article) string {
	t.Helper()
	path := filepath.Join(dir, "articles.json")
	data, err := json.Marshal(articles)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func pageKeyOf(t *testing.T, pdf []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "p.pdf")
	if err := os.WriteFile(path, pdf, 0o644); err != nil {
		t.Fatal(err)
	}
	return pageKey(path)
}
