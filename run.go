package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Config holds the command-line settings.
type Config struct {
	Input         string
	OutDir        string
	Email         string
	Workers       int
	HostDelay     time.Duration
	Timeout       time.Duration
	Limit         int
	UnpaywallBase string
	DOIBase       string
	IDConvBase    string
	PMCBase       string
}

// Article is the subset of articles.json fields used to find a PDF.
type Article struct {
	Title   string `json:"title"`
	Year    string `json:"year"`
	Authors string `json:"authors"`
	DOI     string `json:"doi"`
	URL     string `json:"url"`
}

// ID is a stable identifier used as the manifest key and filename suffix.
func (a Article) ID() string {
	switch {
	case strings.TrimSpace(a.DOI) != "":
		return "doi:" + strings.ToLower(strings.TrimSpace(a.DOI))
	case strings.TrimSpace(a.URL) != "":
		return "url:" + strings.TrimSpace(a.URL)
	default:
		return "title:" + strings.ToLower(strings.TrimSpace(a.Title))
	}
}

// FileName builds a readable, collision-resistant PDF name such as
// "2025-colic-phonological-working-memory-in-children-1a2b3c4d.pdf".
func (a Article) FileName() string {
	parts := []string{a.Year}
	if first, _, _ := strings.Cut(a.Authors, " and "); first != "" {
		surname, _, _ := strings.Cut(first, ",")
		parts = append(parts, surname)
	}
	words := strings.Fields(a.Title)
	if len(words) > 6 {
		words = words[:6]
	}
	parts = append(parts, words...)

	slug := slugify(strings.Join(parts, " "))
	if r := []rune(slug); len(r) > 80 {
		slug = strings.TrimRight(string(r[:80]), "-")
	}
	sum := sha1.Sum([]byte(a.ID()))
	if slug == "" {
		return hex.EncodeToString(sum[:4]) + ".pdf"
	}
	return slug + "-" + hex.EncodeToString(sum[:4]) + ".pdf"
}

func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// Entry records the outcome for one article.
type Entry struct {
	Title      string    `json:"title"`
	DOI        string    `json:"doi,omitempty"`
	LandingURL string    `json:"landing_url,omitempty"`
	Status     string    `json:"status"` // "downloaded" or "not_found"
	File       string    `json:"file,omitempty"`
	Source     string    `json:"source,omitempty"`
	Notes      []string  `json:"notes,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

const (
	statusDownloaded = "downloaded"
	statusNotFound   = "not_found"
)

func manifestPath(outDir string) string { return filepath.Join(outDir, "manifest.json") }

// Manifest is the resumable record of every processed article, keyed by Article.ID.
type Manifest struct {
	mu      sync.Mutex
	path    string
	entries map[string]*Entry
}

func loadManifest(path string) (*Manifest, error) {
	m := &Manifest{path: path, entries: map[string]*Entry{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &m.entries); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return m, nil
}

func (m *Manifest) get(id string) *Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[id]
}

// put stores an entry and rewrites the manifest so progress survives interruptions.
func (m *Manifest) put(id string, e *Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[id] = e
	data, err := json.MarshalIndent(m.entries, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(m.path, append(data, '\n'))
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Summary counts the outcomes of a run.
type Summary struct {
	Downloaded, Skipped, Failed, Pending int
}

// Run processes every article not yet downloaded and records the results.
func Run(ctx context.Context, cfg Config, out io.Writer) (Summary, error) {
	var summary Summary

	data, err := os.ReadFile(cfg.Input)
	if err != nil {
		return summary, err
	}
	var articles []Article
	if err := json.Unmarshal(data, &articles); err != nil {
		return summary, fmt.Errorf("reading %s: %w", cfg.Input, err)
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return summary, err
	}
	manifest, err := loadManifest(manifestPath(cfg.OutDir))
	if err != nil {
		return summary, err
	}

	seen := map[string]bool{}
	var queue []Article
	for _, a := range articles {
		id := a.ID()
		if seen[id] {
			continue
		}
		seen[id] = true
		if fileExists(filepath.Join(cfg.OutDir, a.FileName())) {
			if e := manifest.get(id); e == nil || e.Status != statusDownloaded {
				if err := manifest.put(id, &Entry{Title: a.Title, DOI: a.DOI, LandingURL: landingURL(a), Status: statusDownloaded, File: a.FileName(), UpdatedAt: time.Now().UTC()}); err != nil {
					return summary, err
				}
			}
			summary.Skipped++
			continue
		}
		queue = append(queue, a)
	}
	if cfg.Limit > 0 && len(queue) > cfg.Limit {
		queue = queue[:cfg.Limit]
	}
	fmt.Fprintf(out, "%d articles, %d already downloaded, %d to process.\n", len(seen), summary.Skipped, len(queue))

	fetcher := newFetcher(cfg)
	if err := fetcher.checkEmail(ctx, queue); err != nil {
		return summary, err
	}
	if err := fetcher.loadPMCIDs(ctx, queue); err != nil && ctx.Err() == nil {
		fmt.Fprintf(out, "PubMed Central ID lookup failed (%v); continuing without it.\n", err)
	}
	jobs := make(chan Article)
	var (
		mu      sync.Mutex
		done    int
		saveErr error
		wg      sync.WaitGroup
	)
	for range cfg.Workers {
		wg.Go(func() {
			for a := range jobs {
				name := a.FileName()
				res, err := fetcher.Fetch(ctx, a, filepath.Join(cfg.OutDir, name))
				if err != nil { // only context cancellation; leave it pending
					continue
				}
				entry := &Entry{
					Title:      a.Title,
					DOI:        a.DOI,
					LandingURL: landingURL(a),
					Status:     statusNotFound,
					Notes:      res.Notes,
					UpdatedAt:  time.Now().UTC(),
				}
				if res.Source != "" {
					entry.Status, entry.File, entry.Source = statusDownloaded, name, res.Source
				}
				err = manifest.put(a.ID(), entry)

				mu.Lock()
				done++
				if err != nil && saveErr == nil {
					saveErr = err
				}
				if entry.Status == statusDownloaded {
					summary.Downloaded++
					fmt.Fprintf(out, "[%d/%d] downloaded  %s\n", done, len(queue), name)
				} else {
					summary.Failed++
					fmt.Fprintf(out, "[%d/%d] not found   %s\n", done, len(queue), truncate(a.Title, 90))
				}
				mu.Unlock()
			}
		})
	}
feed:
	for _, a := range queue {
		select {
		case jobs <- a:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()

	summary.Pending = len(seen) - summary.Downloaded - summary.Skipped - summary.Failed
	if ctx.Err() != nil {
		fmt.Fprintln(out, "\nInterrupted; run the same command again to continue.")
	}
	return summary, saveErr
}

func landingURL(a Article) string {
	if u := strings.TrimSpace(a.URL); u != "" {
		return u
	}
	if d := strings.TrimSpace(a.DOI); d != "" {
		return "https://doi.org/" + d
	}
	return ""
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
