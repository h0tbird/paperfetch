// Command paperfetch downloads freely available PDFs for the articles listed
// in a JSON file. It looks up open-access copies through Unpaywall, then
// falls back to PDF links advertised by the article's landing page.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const (
	defaultUnpaywallBase = "https://api.unpaywall.org/v2/"
	defaultDOIBase       = "https://doi.org/"
	defaultIDConvBase    = "https://pmc.ncbi.nlm.nih.gov/tools/idconv/api/v1/articles/"
	defaultPMCBase       = "https://pmc-oa-opendata.s3.amazonaws.com/"
)

func main() {
	cfg := Config{
		UnpaywallBase: defaultUnpaywallBase,
		DOIBase:       defaultDOIBase,
		IDConvBase:    defaultIDConvBase,
		PMCBase:       defaultPMCBase,
	}
	flag.StringVar(&cfg.Input, "input", "articles.json", "JSON file with the article list")
	flag.StringVar(&cfg.OutDir, "out", "papers", "directory for PDFs and the manifest")
	flag.StringVar(&cfg.Email, "email", os.Getenv("UNPAYWALL_EMAIL"), "contact email for Unpaywall (or set UNPAYWALL_EMAIL)")
	flag.IntVar(&cfg.Workers, "workers", 4, "number of articles processed in parallel")
	flag.DurationVar(&cfg.HostDelay, "delay", time.Second, "minimum time between requests to the same host")
	flag.DurationVar(&cfg.Timeout, "timeout", 2*time.Minute, "timeout for a single HTTP request")
	flag.IntVar(&cfg.Limit, "limit", 0, "process at most this many pending articles (0 = all)")
	flag.BoolVar(&cfg.Retry, "retry", false, "also retry articles that earlier runs did not find")
	flag.Parse()

	if strings.TrimSpace(cfg.Email) == "" {
		fmt.Fprintln(os.Stderr, "paperfetch: an email is required by Unpaywall; use -email or set UNPAYWALL_EMAIL")
		os.Exit(2)
	}
	if cfg.Workers < 1 {
		fmt.Fprintln(os.Stderr, "paperfetch: -workers must be at least 1")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	summary, err := Run(ctx, cfg, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "paperfetch:", err)
		os.Exit(1)
	}
	fmt.Printf("\nDone: %d downloaded now, %d already downloaded, %d not found",
		summary.Downloaded, summary.Skipped, summary.Failed+summary.NotRetried)
	if summary.NotRetried > 0 {
		fmt.Printf(" (%d not retried; use -retry)", summary.NotRetried)
	}
	fmt.Printf(", %d left for a later run.\n", summary.Pending)
	fmt.Printf("Manifest: %s\n", manifestPath(cfg.OutDir))
}
