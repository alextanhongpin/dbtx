# dashboard

## Overview
An embeddable `http.Handler` that renders one experiment's results as HTML. It loads an `ab.Results` value, passes it to `ab.Interpret` and draws the rates and confidence interval as inline SVG. The template and stylesheet are compiled into the binary. See the [module README](../README.md#results-dashboard) for mounting advice and [cmd/ab](../cmd/ab/README.md) for a ready-made server.

## Interface
- `Reader` has one method, `Results(ctx, id) (ab.Results, error)`. Both `*ab.AB` and `*repository.Repository` provide it. `[dashboard.go:Reader]`
- `New(reader Reader) http.Handler` returns the dashboard handler. `[dashboard.go:New]`
- `GET /` accepts two query parameters: `experiment` (the ID) and `confidence` (`90`, `95` or `99`; empty or absent means 95). Without `experiment` it shows a start page. `[dashboard.go:New]`
- `GET /assets/` serves the embedded files. `[dashboard.go:New]`
- Page status codes: 400 for a blank ID or unsupported confidence, 404 when the reader's error matches `ab.ErrNotExist`, 500 for other reader errors or counts that `ab.Interpret` rejects, otherwise 200. `[dashboard.go:New]`

## Invariants
- A custom `Reader` must return an error that matches `ab.ErrNotExist` under `errors.Is` for an unknown experiment; anything else is shown as a 500. `[dashboard.go:New]`
- The reader is called from concurrent requests, so it must be safe for concurrent use. The handler never closes it. `[dashboard.go:New]`
- Reader error text must not reach the page. Only fixed messages are rendered, and the original error is not logged, so wrap the reader if you need to see failures. `[dashboard.go:New]`
- The reader is not called when the ID is blank or the confidence is invalid. A non-blank ID is passed on unchanged, including surrounding whitespace. `[dashboard.go:New]`
- Page output is buffered before the status is written, so a template failure gives a clean 500 instead of a partial page. `[dashboard.go:New]`
- The content security policy allows styles and images from the same origin only, with no scripts. Inline styles or scripts added to `page.html` will be blocked. `[dashboard.go:New]`
- The stylesheet link and form action are relative URLs. When the handler is mounted under a prefix, the page URL must end in a slash. `[page.html:link]`
- Rates and intervals must show as "Unavailable" when `ab.Interpret` leaves them nil or an arm has no subjects. `[page.html:.HasControl]`
- There is no authentication; the embedding application must add access control. `[dashboard.go:New]`

## Side Effects
- Calls `Reader.Results` once per valid page request that has an experiment ID, with the request's context. `[dashboard.go:New]`
- Sets `Cache-Control: no-store`, `X-Content-Type-Options: nosniff` and `Content-Security-Policy` on every response, except that Go's file server removes `Cache-Control` from errors under `/assets/`, such as a 404 for a missing file. `[dashboard.go:New]`

## Verification
Tests use a fake reader and need no external services. From the repository root:

- Run: `(cd postgres/ab && go test ./dashboard)`
