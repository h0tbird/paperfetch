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
5. Checks that the PDF is the article: its DOI or most of the distinctive words of its
   title must appear on the first pages, so a supplementary file is not mistaken for the
   article. A PDF that fails is kept only when nothing better is found, and is flagged
   (`"check": "title_not_found"`). PDFs without extractable text are marked `unverified`.

It never tries to get around logins, paywalls or bot checks. Many publisher sites refuse
automated requests (HTTP 403), so expect a large share of articles to need manual
retrieval; in a full run on this list, about 43% downloaded automatically.

## Usage

Requires [Go](https://go.dev/dl/) 1.26 or newer. Unpaywall requires your real email
address; placeholder addresses are rejected.

```sh
go run . -email you@example.org
```

PDFs and `manifest.json` are written to `papers/` (ignored by git). The manifest records,
for every article, whether it was downloaded, where it came from, the title check, and
why it wasn't found. Stop at any time with Ctrl+C and run the same command again to
continue: finished downloads and articles not found before are skipped. Add `-retry`
to try the articles not found before again (free copies appear over time).

To list the articles that still need manual retrieval, with a free-to-read link where
one is known (for example on PubMed Central) and otherwise the article page:

```sh
jq -r 'to_entries[] | select(.value.status == "not_found") | "\(.value.title)\t\(.value.free_copy // .value.landing_url)"' papers/manifest.json
```

To list downloads that could not be confirmed as the article:

```sh
jq -r 'to_entries[] | select(.value.check == "title_not_found") | .value.file' papers/manifest.json
```

### Getting the rest by hand

Many pages that refuse automated requests open fine in a browser, especially the free
copies on PubMed Central and university repositories. paperfetch can open them for you
and then file what you save:

```sh
go run . -open                    # opens 10 pages at a time; press Enter for more, q to stop
go run . -import ~/Downloads      # files the PDFs you saved into papers/
```

`-open` opens the pages of articles not downloaded yet, free copies first. On each page,
save the PDF (through your library's login if the article is paywalled).

To work through one publisher at a time, list the sites the missing articles are on and
open only some of them. A site is matched as part of its name, so `sciencedirect` or
`wiley` are enough, and several can be given separated by commas:

```sh
go run . -hosts                          # how many missing articles each site has
go run . -open -host sciencedirect       # only pages on ScienceDirect
go run . -open -host wiley,asha          # Wiley and ASHA
```

An article with a `doi.org` link is assigned to its publisher's site when the DOI prefix
is a well-known one (Elsevier, Wiley, ASHA, Taylor & Francis, SAGE, Springer, Cambridge,
...), so `-host sciencedirect` also opens Elsevier articles whose free copy is elsewhere,
through their DOI.

`-import` reads each PDF in the folder and recognizes its article by the DOI printed on
it or, failing that, by a clear title match. The PDF is then moved into `papers/` under
the article's name and recorded in the manifest (`"source": "manual: <file name>"`).
PDFs that don't clearly match an article, and copies of articles you already have, stay
where they are. It also works for PDFs from Zotero, your library or authors' emails.

Repeat both steps as needed; each run continues with the articles still missing.

### Options

| Flag | Default | Description |
|---|---|---|
| `-email` | `$UNPAYWALL_EMAIL` | Contact email for Unpaywall (required for downloading) |
| `-input` | `articles.json` | Article list |
| `-out` | `papers` | Directory for PDFs and the manifest |
| `-workers` | `4` | Articles processed in parallel |
| `-delay` | `1s` | Minimum time between requests to the same site |
| `-timeout` | `2m` | Timeout for a single request |
| `-limit` | `0` | Process (or with `-open`, open) at most this many articles (`0` = all) |
| `-retry` | `false` | Also retry articles that earlier runs did not find |
| `-open` | `false` | Open the pages of articles not downloaded yet in the browser |
| `-batch` | `10` | With `-open`, number of pages opened at a time |
| `-host` | | With `-open`, only open pages on these sites (comma-separated parts of a site name) |
| `-hosts` | `false` | List the sites of the articles not downloaded yet, with how many each has |
| `-import` | | File the PDFs saved by hand in this folder into `-out` |
