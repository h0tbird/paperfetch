// Command paperfetch downloads freely available PDFs for the articles listed
// in a JSON file. It looks up open-access copies through Unpaywall, then
// falls back to PDF links advertised by the article's landing page. For the
// rest, -open opens the article pages in a browser and -import files the PDFs
// saved by hand.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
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
	open := flag.Bool("open", false, "open the pages of articles not downloaded yet in the browser, to save the PDFs by hand")
	flag.IntVar(&cfg.Batch, "batch", 10, "with -open, number of pages opened at a time")
	flag.StringVar(&cfg.Hosts, "host", "", "with -open, only open pages on these sites, comma-separated (e.g. sciencedirect,wiley)")
	hosts := flag.Bool("hosts", false, "list the sites of the articles not downloaded yet, with how many each has")
	importDir := flag.String("import", "", "file the PDFs saved by hand in this folder (e.g. ~/Downloads) into -out")
	flag.Parse()

	switch {
	case *open && *importDir != "":
		fmt.Fprintln(os.Stderr, "paperfetch: use -open and -import in separate runs")
		os.Exit(2)
	case cfg.Hosts != "" && !*open:
		fmt.Fprintln(os.Stderr, "paperfetch: -host only works together with -open")
		os.Exit(2)
	case *hosts:
		if err := ListHosts(cfg, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "paperfetch:", err)
			os.Exit(1)
		}
		return
	case *open:
		if err := OpenMissing(cfg, os.Stdin, os.Stdout, openBrowser); err != nil {
			fmt.Fprintln(os.Stderr, "paperfetch:", err)
			os.Exit(1)
		}
		return
	case *importDir != "":
		dir := *importDir
		if rest, ok := strings.CutPrefix(dir, "~/"); ok {
			if home, err := os.UserHomeDir(); err == nil {
				dir = filepath.Join(home, rest)
			}
		}
		summary, err := ImportPDFs(cfg, dir, os.Stdout)
		if err != nil {
			fmt.Fprintln(os.Stderr, "paperfetch:", err)
			os.Exit(1)
		}
		fmt.Printf("\nDone: %d imported, %d already downloaded, %d left in %s.\n", summary.Imported, summary.Duplicates, summary.Unmatched, dir)
		return
	}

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
