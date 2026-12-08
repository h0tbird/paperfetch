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
	text, _ := pdfText(path, checkPages)
	page := strings.ReplaceAll(foldText(text), " ", "")
	if len(page) < minCheckChars {
		return checkUnverified
	}
	if doi := strings.ReplaceAll(foldText(a.DOI), " ", ""); len(doi) >= minDOIChars && strings.Contains(page, doi) {
		return checkDOIFound
	}

	seen := map[string]bool{}
	hits, total := 0, 0
	for _, w := range strings.Fields(foldText(a.Title)) {
		if len([]rune(w)) < 4 || stopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		total++
		if strings.Contains(page, w) {
			hits++
		}
	}
	switch {
	case total == 0:
		return checkUnverified
	case float64(hits) >= minTitleShare*float64(total):
		return checkTitleFound
	default:
		return checkTitleNotFound
	}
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
