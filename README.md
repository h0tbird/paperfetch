# paperfetch
A tool for automating the discovery and retrieval of scientific papers from academic sources.

It reads `articles.json` and downloads a PDF for every article that has a freely
available copy. For each article it:

1. Asks [Unpaywall](https://unpaywall.org/products/api) for open-access copies of the DOI.
2. If the article is in PubMed Central, downloads it from NCBI's official
   [PMC Open Data](https://pmc.ncbi.nlm.nih.gov/tools/pmcaws/) bucket (the PMC website
   blocks automated downloads).
3. Otherwise, opens the article page (`url`, then `https://doi.org/<doi>`) and follows
   the PDF link the page advertises (the `citation_pdf_url` tag, or a repository file link).
4. Keeps a file only if it is really a PDF, so login pages are never saved as papers.

It never tries to get around logins, paywalls or bot checks. Many publisher sites refuse
automated requests (HTTP 403), so expect some articles to need manual retrieval.

## Usage

Requires [Go](https://go.dev/dl/) 1.26 or newer. Unpaywall requires your real email
address; placeholder addresses are rejected.

```sh
go run . -email you@example.org
```

PDFs and `manifest.json` are written to `papers/` (ignored by git). The manifest records,
for every article, whether it was downloaded, where it came from, and why it wasn't
found. Stop at any time with Ctrl+C and run the same command again to continue:
finished downloads are skipped, and articles not found before are retried.

To list the articles that still need manual retrieval:

```sh
jq -r 'to_entries[] | select(.value.status == "not_found") | "\(.value.title)\t\(.value.landing_url)"' papers/manifest.json
```

### Options

| Flag | Default | Description |
|---|---|---|
| `-email` | `$UNPAYWALL_EMAIL` | Contact email for Unpaywall (required) |
| `-input` | `articles.json` | Article list |
| `-out` | `papers` | Directory for PDFs and the manifest |
| `-workers` | `4` | Articles processed in parallel |
| `-delay` | `1s` | Minimum time between requests to the same site |
| `-timeout` | `2m` | Timeout for a single request |
| `-limit` | `0` | Process at most this many articles (`0` = all); useful for a trial run |
