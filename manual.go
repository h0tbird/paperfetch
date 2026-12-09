package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// importMargin is how far the best title match must lead the runner-up for
// a PDF without a recognizable DOI to be assigned to an article. With it, no
// PDF among the downloads of a full run was assigned to the wrong article.
const importMargin = 0.2

// missingArticles returns the articles that earlier runs could not
// download, with the page to open for each. Articles with a known free copy
// come first, since a person can usually save those right away.
//
// With hosts, only articles with a page on one of those sites are returned,
// and that page is the one to open. Each site is matched as a part of the
// provider name (see provider), so "sciencedirect" or "wiley" are enough.
func missingArticles(articles []Article, m *Manifest, outDir string, hosts []string) (missing []Article, links []string) {
	var later []Article
	var laterLinks []string
	for _, a := range articles {
		e := m.get(a.ID())
		if e == nil || e.Status != statusNotFound || fileExists(filepath.Join(outDir, a.FileName())) {
			continue
		}
		free, landing := pages(a, e)
		if len(hosts) > 0 {
			free, landing = matching(free, a, hosts), matching(landing, a, hosts)
		}
		if free != "" {
			missing = append(missing, a)
			links = append(links, free)
		} else if landing != "" {
			later = append(later, a)
			laterLinks = append(laterLinks, landing)
		}
	}
	return append(missing, later...), append(links, laterLinks...)
}

// pages returns the free copy and the article page of an article, either
// of which may be empty.
func pages(a Article, e *Entry) (free, landing string) {
	landing = e.LandingURL
	if landing == "" {
		landing = landingURL(a)
	}
	return e.FreeCopy, landing
}

// matching returns link if its provider matches one of hosts, else "".
func matching(link string, a Article, hosts []string) string {
	p := provider(link, a.DOI)
	for _, h := range hosts {
		if link != "" && strings.Contains(p, h) {
			return link
		}
	}
	return ""
}

// doiProviders maps the DOI prefix of the publishers most common in the
// article list to the site where doi.org sends the reader. The link of an
// article is often just doi.org, which says nothing about who serves it.
var doiProviders = map[string]string{
	"10.1002": "onlinelibrary.wiley.com",
	"10.1007": "link.springer.com",
	"10.1016": "sciencedirect.com",
	"10.1017": "cambridge.org",
	"10.1037": "psycnet.apa.org",
	"10.1044": "pubs.asha.org",
	"10.1075": "benjamins.com",
	"10.1080": "tandfonline.com",
	"10.1093": "academic.oup.com",
	"10.1097": "journals.lww.com",
	"10.1111": "onlinelibrary.wiley.com",
	"10.1177": "journals.sagepub.com",
	"10.3109": "tandfonline.com",
}

// provider returns the site that serves link, in lower case without "www.".
// For a doi.org link it is the publisher's site when the DOI prefix is
// known, and "doi.org" otherwise.
func provider(link, doi string) string {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return ""
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host == "doi.org" || host == "dx.doi.org" {
		d := strings.TrimPrefix(strings.TrimPrefix(u.Path, "/"), "doi:")
		if d == "" {
			d = doi
		}
		if p, ok := doiProviders[strings.ToLower(strings.SplitN(d, "/", 2)[0])]; ok {
			return p
		}
	}
	return host
}

// splitHosts parses a comma-separated list of providers.
func splitHosts(list string) []string {
	var hosts []string
	for _, h := range strings.Split(list, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// ListHosts prints how many articles not downloaded yet have a page on each
// provider, to choose what to pass to -host.
func ListHosts(cfg Config, out io.Writer) error {
	articles, err := readArticles(cfg.Input)
	if err != nil {
		return err
	}
	m, err := loadManifest(manifestPath(cfg.OutDir))
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for _, a := range articles {
		e := m.get(a.ID())
		if e == nil || e.Status != statusNotFound || fileExists(filepath.Join(cfg.OutDir, a.FileName())) {
			continue
		}
		free, landing := pages(a, e)
		seen := map[string]bool{}
		for _, link := range []string{free, landing} {
			if p := provider(link, a.DOI); p != "" && !seen[p] {
				seen[p] = true
				counts[p]++
			}
		}
	}
	if len(counts) == 0 {
		fmt.Fprintln(out, "No articles left to open: every article is downloaded or has not been tried yet.")
		return nil
	}
	names := make([]string, 0, len(counts))
	for p := range counts {
		names = append(names, p)
	}
	sort.Slice(names, func(i, j int) bool {
		if counts[names[i]] != counts[names[j]] {
			return counts[names[i]] > counts[names[j]]
		}
		return names[i] < names[j]
	})
	fmt.Fprintln(out, "Articles not downloaded yet, by site (an article counts for each site it has a page on):")
	for _, p := range names {
		fmt.Fprintf(out, "%5d  %s\n", counts[p], p)
	}
	fmt.Fprintln(out, "\nOpen the pages of some of them with, for example:\n  go run . -open -host "+names[0])
	return nil
}

// OpenMissing opens the page of every article not downloaded yet in the
// browser, batch pages at a time, so a person can save the PDFs that
// automated requests cannot reach. It waits for Enter between batches.
func OpenMissing(cfg Config, in io.Reader, out io.Writer, open func(string) error) error {
	articles, err := readArticles(cfg.Input)
	if err != nil {
		return err
	}
	m, err := loadManifest(manifestPath(cfg.OutDir))
	if err != nil {
		return err
	}
	missing, links := missingArticles(articles, m, cfg.OutDir, splitHosts(cfg.Hosts))
	if cfg.Limit > 0 && len(missing) > cfg.Limit {
		missing, links = missing[:cfg.Limit], links[:cfg.Limit]
	}
	if len(missing) == 0 {
		if cfg.Hosts != "" {
			fmt.Fprintln(out, "No articles not downloaded yet have a page on those sites; -hosts lists the sites.")
		} else {
			fmt.Fprintln(out, "No articles left to open: every article is downloaded or has not been tried yet.")
		}
		return nil
	}
	batch := max(1, cfg.Batch)
	fmt.Fprintf(out, "Opening the pages of %d articles, %d at a time; those with a free copy come first.\nSave each PDF to your downloads folder, then run with -import.\n", len(missing), batch)

	input := bufio.NewScanner(in)
	for start := 0; start < len(missing); start += batch {
		end := min(start+batch, len(missing))
		fmt.Fprintln(out)
		for i := start; i < end; i++ {
			fmt.Fprintf(out, "[%d/%d] %s\n        %s\n", i+1, len(missing), truncate(missing[i].Title, 90), links[i])
			if err := open(links[i]); err != nil {
				fmt.Fprintf(out, "        could not open the browser: %v\n", err)
			}
		}
		if end == len(missing) {
			break
		}
		fmt.Fprintf(out, "\nPress Enter to open the next %d, or type q and Enter to stop: ", min(batch, len(missing)-end))
		if !input.Scan() || strings.EqualFold(strings.TrimSpace(input.Text()), "q") {
			fmt.Fprintln(out)
			break
		}
	}
	fmt.Fprintf(out, "\nWhen you have saved the PDFs, file them with:\n  go run . -import %s\n", defaultDownloads())
	return nil
}

// openBrowser opens u in the default browser.
func openBrowser(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	default:
		return exec.Command("xdg-open", u).Start()
	}
}

func defaultDownloads() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Downloads")
	}
	return "~/Downloads"
}

// ImportSummary counts the outcomes of an import.
type ImportSummary struct {
	Imported, Duplicates, Unmatched int
}

// ImportPDFs files the PDFs in dir that belong to articles in the list:
// each is matched by its DOI or, failing that, clearly by its title, then
// moved into the output directory under the article's name and recorded in
// the manifest. Other files are left untouched.
func ImportPDFs(cfg Config, dir string, out io.Writer) (ImportSummary, error) {
	var summary ImportSummary
	if same, err := sameDir(dir, cfg.OutDir); err != nil {
		return summary, err
	} else if same {
		return summary, errors.New("the import folder must not be the output folder")
	}
	articles, err := readArticles(cfg.Input)
	if err != nil {
		return summary, err
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return summary, err
	}
	m, err := loadManifest(manifestPath(cfg.OutDir))
	if err != nil {
		return summary, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return summary, err
	}

	var unmatched []string
	for _, de := range entries {
		if !de.Type().IsRegular() || !strings.EqualFold(filepath.Ext(de.Name()), ".pdf") {
			continue
		}
		path := filepath.Join(dir, de.Name())
		if !isPDF(path) {
			unmatched = append(unmatched, de.Name()+" (not a PDF)")
			continue
		}
		page := pageKey(path)
		if len(page) < minCheckChars {
			unmatched = append(unmatched, de.Name()+" (no readable text)")
			continue
		}
		if isSupplement(page) {
			unmatched = append(unmatched, de.Name()+" (supplementary material, not an article)")
			continue
		}
		i, check := matchPage(page, articles)
		if i < 0 {
			unmatched = append(unmatched, de.Name())
			continue
		}
		a := articles[i]
		name := a.FileName()
		dest := filepath.Join(cfg.OutDir, name)
		if fileExists(dest) {
			summary.Duplicates++
			fmt.Fprintf(out, "already have  %s (same article as %s)\n", de.Name(), name)
			continue
		}
		if err := moveFile(path, dest); err != nil {
			return summary, fmt.Errorf("moving %s: %w", de.Name(), err)
		}
		entry := &Entry{
			Title:      a.Title,
			DOI:        a.DOI,
			LandingURL: landingURL(a),
			Status:     statusDownloaded,
			File:       name,
			Source:     "manual: " + de.Name(),
			Check:      check,
			UpdatedAt:  time.Now().UTC(),
		}
		if prev := m.get(a.ID()); prev != nil {
			entry.FreeCopy = prev.FreeCopy
		}
		if err := m.put(a.ID(), entry); err != nil {
			return summary, err
		}
		summary.Imported++
		fmt.Fprintf(out, "imported      %s -> %s (%s)\n", de.Name(), name, check)
	}

	summary.Unmatched = len(unmatched)
	if len(unmatched) > 0 {
		fmt.Fprintf(out, "\n%d PDFs did not clearly match an article and were left in place:\n", len(unmatched))
		for _, n := range unmatched {
			fmt.Fprintln(out, "  "+n)
		}
	}
	return summary, nil
}

// matchPage returns the index of the article that page belongs to, and how
// it was recognized, or -1. A DOI found on the page is decisive when it is
// the only one from the list. Otherwise the best title match must contain
// most distinctive title words and lead the runner-up by importMargin on a
// score that also rewards the title appearing as one consecutive run.
func matchPage(page string, articles []Article) (int, string) {
	byDOI := -1
	for i, a := range articles {
		if doiOnPage(page, a.DOI) {
			if byDOI >= 0 {
				byDOI = -1
				break
			}
			byDOI = i
		}
	}
	if byDOI >= 0 {
		return byDOI, checkDOIFound
	}

	best, bestScore, bestShare, second := -1, 0.0, 0.0, 0.0
	for i, a := range articles {
		share, ok := titleShare(page, a.Title)
		if !ok {
			continue
		}
		score := share + titleRunShare(page, a.Title)
		if score > bestScore {
			best, bestScore, bestShare, second = i, score, share, bestScore
		} else if score > second {
			second = score
		}
	}
	if best >= 0 && bestShare >= minTitleShare && bestScore-second >= importMargin {
		return best, checkTitleFound
	}
	return -1, ""
}

// readArticles loads the article list, dropping duplicates of the same article.
func readArticles(path string) ([]Article, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var all []Article
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	seen := map[string]bool{}
	var articles []Article
	for _, a := range all {
		if id := a.ID(); !seen[id] {
			seen[id] = true
			articles = append(articles, a)
		}
	}
	return articles, nil
}

func isPDF(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 1024)
	n, _ := io.ReadFull(f, head)
	return bytes.Contains(head[:n], []byte("%PDF-"))
}

// moveFile renames src to dest, copying when they are on different disks.
func moveFile(src, dest string) error {
	if err := os.Rename(src, dest); err == nil {
		return os.Chmod(dest, 0o644)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	path, err := savePDF(in, filepath.Dir(dest))
	if err != nil {
		return err
	}
	if err := os.Rename(path, dest); err != nil {
		os.Remove(path)
		return err
	}
	return os.Remove(src)
}

func sameDir(a, b string) (bool, error) {
	ia, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	ib, err := os.Stat(b)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(ia, ib), nil
}
