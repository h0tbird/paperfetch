package main

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/ledongthuc/pdf"
	"golang.org/x/text/unicode/norm"
)

// Identity-check outcomes recorded in the manifest for downloaded PDFs.
const (
	checkDOIFound      = "doi_found"       // the article's DOI is printed on the first pages
	checkTitleFound    = "title_found"     // most distinctive title words are on the first pages
	checkTitleNotFound = "title_not_found" // the PDF may be another document, e.g. a supplement
	checkUnverified    = "unverified"      // no extractable text, e.g. a scanned PDF
	checkSupplement    = "supplement"      // supplementary material, never accepted as the article
)

const (
	checkPages    = 2    // the DOI and title are expected on the first pages
	minCheckChars = 500  // below this, extraction is too poor to judge
	minTitleShare = 0.75 // share of distinctive title words that must appear
	minDOIChars   = 10   // shorter folded DOIs could match by chance
)

// stopwords are common English words of four or more letters that say
// nothing about which article a PDF is.
var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`about across after also among based before being
		between both does each from have into less more most only onto other over such
		than that their there these this those through under upon using versus very what
		when where which while whose with within without`) {
		stopwords[w] = true
	}
}

// checkPDF reports whether the PDF at path is the article. The DOI printed
// by publishers is decisive; otherwise at least minTitleShare of the
// distinctive title words must appear. Text is compared without spaces,
// accents or case, so extraction quirks such as missing word breaks do not
// matter.
func checkPDF(path string, a Article) string {
	return checkPage(pageKey(path), a)
}

// pageKey is the folded, space-free text of the first pages of a PDF, the
// form checkPage compares against.
func pageKey(path string) string {
	text, _ := pdfText(path, checkPages)
	return strings.ReplaceAll(foldText(text), " ", "")
}

func checkPage(page string, a Article) string {
	if len(page) < minCheckChars {
		return checkUnverified
	}
	if isSupplement(page) {
		return checkSupplement
	}
	if doiOnPage(page, a.DOI) {
		return checkDOIFound
	}
	share, ok := titleShare(page, a.Title)
	switch {
	case !ok:
		return checkUnverified
	case share >= minTitleShare:
		return checkTitleFound
	default:
		return checkTitleNotFound
	}
}

func doiOnPage(page, doi string) bool {
	key := strings.ReplaceAll(foldText(doi), " ", "")
	return len(key) >= minDOIChars && strings.Contains(page, key)
}

// supplementMarkers head the first page of supplementary files. Those
// often print the article's title and DOI, so without this they would pass
// as the article. Among 377 article PDFs, none starts with one.
var supplementMarkers = []string{
	"supplementalmaterial", "supplementarymaterial", "supplementalfile", "supplementaryfile",
	"supplementaldata", "supplementarydata", "supplementalinformation", "supplementaryinformation",
	"onlinesupplement",
}

const supplementWindow = 400 // folded characters at the start of the first page

func isSupplement(page string) bool {
	head := page[:min(len(page), supplementWindow)]
	for _, m := range supplementMarkers {
		if strings.Contains(head, m) {
			return true
		}
	}
	return false
}

// titleShare is the share of distinctive title words found on page; ok is
// false when the title has no distinctive words.
func titleShare(page, title string) (share float64, ok bool) {
	seen := map[string]bool{}
	hits, total := 0, 0
	for _, w := range strings.Fields(foldText(title)) {
		if len([]rune(w)) < 4 || stopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		total++
		if strings.Contains(page, w) {
			hits++
		}
	}
	if total == 0 {
		return 0, false
	}
	return float64(hits) / float64(total), true
}

// titleRunShare is the longest run of consecutive title words found on page,
// as a share of all title letters. It separates an article's own title from
// titles that merely share its vocabulary.
func titleRunShare(page, title string) float64 {
	words := strings.Fields(foldText(title))
	total := 0
	for _, w := range words {
		total += len(w)
	}
	if total == 0 {
		return 0
	}
	best := 0
	for i := range words {
		run := ""
		for _, w := range words[i:] {
			if !strings.Contains(page, run+w) {
				break
			}
			run += w
		}
		best = max(best, len(run))
	}
	return float64(best) / float64(total)
}

// foldText lowercases s, strips accents and turns everything that is not a
// letter or digit into a space.
func foldText(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// pdfText extracts the plain text of the first pages of a PDF. The parser
// can panic on malformed files, which is reported as an error.
func pdfText(path string, pages int) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("reading PDF: %v", r)
		}
	}()
	f, r, err := pdf.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var b strings.Builder
	for i := 1; i <= min(pages, r.NumPage()); i++ {
		p := r.Page(i)
		if p.V.IsNull() {
			continue
		}
		t, err := p.GetPlainText(nil)
		if err != nil {
			return b.String(), err
		}
		b.WriteString(t)
		b.WriteByte(' ')
	}
	return b.String(), nil
}
