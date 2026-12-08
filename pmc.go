package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const idconvBatch = 100

var (
	pmcIDPattern  = regexp.MustCompile(`^PMC[0-9]+$`)
	pmcURLPattern = regexp.MustCompile(`(?i)(?:pmc\.ncbi\.nlm\.nih\.gov|ncbi\.nlm\.nih\.gov/pmc|europepmc\.org)/.*?\b(PMC[0-9]+)\b`)
)

// loadPMCIDs maps the queued DOIs to PubMed Central IDs with NCBI's ID
// converter, which accepts many DOIs per request.
func (f *Fetcher) loadPMCIDs(ctx context.Context, queue []Article) error {
	var dois []string
	for _, a := range queue {
		if doi := strings.TrimSpace(a.DOI); doi != "" {
			dois = append(dois, doi)
		}
	}
	for start := 0; start < len(dois); start += idconvBatch {
		batch := dois[start:min(start+idconvBatch, len(dois))]
		q := url.Values{
			"ids":    {strings.Join(batch, ",")},
			"format": {"json"},
			"tool":   {"paperfetch"},
			"email":  {f.email},
		}
		resp, err := f.get(ctx, f.idconvBase+"?"+q.Encode(), "application/json")
		if err != nil {
			return err
		}
		var r struct {
			Records []struct {
				RequestedID string `json:"requested-id"`
				PMCID       string `json:"pmcid"`
			} `json:"records"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, maxHTMLBytes)).Decode(&r)
		resp.Body.Close()
		if err != nil {
			return err
		}
		for _, rec := range r.Records {
			if pmcIDPattern.MatchString(rec.PMCID) {
				f.pmcids[strings.ToLower(rec.RequestedID)] = rec.PMCID
			}
		}
	}
	return nil
}

// pmcIDFromURLs finds a PMC ID in PubMed Central or Europe PMC links.
func pmcIDFromURLs(urls []string) string {
	for _, u := range urls {
		if m := pmcURLPattern.FindStringSubmatch(u); m != nil {
			return strings.ToUpper(m[1])
		}
	}
	return ""
}

// pmcPDF returns the PDF of the latest version of pmcid in the PMC Open Data
// bucket on AWS, or "" when the article has no PDF there.
func (f *Fetcher) pmcPDF(ctx context.Context, pmcid string) (string, error) {
	if !pmcIDPattern.MatchString(pmcid) {
		return "", nil
	}
	q := url.Values{"list-type": {"2"}, "prefix": {pmcid + "."}}
	resp, err := f.get(ctx, f.pmcBase+"?"+q.Encode(), "application/xml")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var listing struct {
		Keys []string `xml:"Contents>Key"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, maxHTMLBytes)).Decode(&listing); err != nil {
		return "", err
	}
	pdfKey := regexp.MustCompile(`^` + pmcid + `\.([0-9]+)/` + pmcid + `\.([0-9]+)\.pdf$`)
	best, bestVersion := "", -1
	for _, key := range listing.Keys {
		m := pdfKey.FindStringSubmatch(key)
		if m == nil || m[1] != m[2] {
			continue
		}
		if v, err := strconv.Atoi(m[1]); err == nil && v > bestVersion {
			best, bestVersion = key, v
		}
	}
	if best == "" {
		return "", nil
	}
	return f.pmcBase + best, nil
}
