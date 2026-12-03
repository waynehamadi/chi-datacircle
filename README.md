# chi-datacircle

Find the best GTM APIs. We benchmark all the GTM APIs and we put the results on our website. GTM means go-to-market. GTM APIs are the APIs sales and marketing teams use.

Our website: https://datacircle.dev

This Go module is chi middleware for Datacircle's open API. The middleware gives each request a Datacircle client. The client calls the API at https://api.datacircle.dev/v1. You need no key and no account.

| Method | What the method gives | Call |
| --- | --- | --- |
| `ListAPIs(ctx)` | Every GTM API on Datacircle, with the API's slug, number of plans, number of providers and best plan | `GET /apis` |
| `BestPlans(ctx, slug, &BestPlansOptions{Limit})` | One API's plans, best score out of 100 first. Each plan comes with a rank and a price per 1,000 calls | `GET /apis/{slug}/best` |
| `SearchPlans(ctx, &SearchOptions{API, Query, Sort, Limit, Offset})` | Plans that match a provider or plan name, on all APIs or on one API. You can sort them by score, provider or price | `GET /plans` |
| `Provider(ctx, slug, &ProviderOptions{Plans})` | The APIs a provider sells, and the provider's rank on each API | `GET /providers/{slug}` |

`Router` gives a chi router for your app. The router answers `GET /apis`, `GET /apis/{slug}/best`, `GET /plans` and `GET /providers/{slug}` from your app's own address. The module works on chi v5, with Go 1.21 or later.

## Install

```bash
go get github.com/waynehamadi/chi-datacircle
```

## Add the middleware

```go
package main

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	datacircle "github.com/waynehamadi/chi-datacircle"
)

func main() {
	r := chi.NewRouter()
	r.Use(datacircle.Middleware(nil))

	r.Get("/best/{slug}", func(w http.ResponseWriter, r *http.Request) {
		best, err := datacircle.FromContext(r.Context()).BestPlans(r.Context(), chi.URLParam(r, "slug"),
			&datacircle.BestPlansOptions{Limit: 3})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(best)
	})

	http.ListenAndServe(":8080", r)
}
```

`GET /best/email-finder` answers with the three best plans to find a person's work email. Each plan has a rank, a provider, a score, a price per 1,000 emails and a page on datacircle.dev.

Pass `r.Context()` to each Datacircle method. The Datacircle call stops when the visitor leaves.

The middleware works wherever chi takes a middleware: `r.Use`, a group's `r.Use` or one route's `r.With`. The middleware is plain `net/http`. You can use the middleware without chi too.

## Add the routes

```go
r.Mount("/datacircle", datacircle.Router(nil))
```

| Path on your app | Datacircle API call |
| --- | --- |
| `GET /datacircle/apis` | `GET /apis` |
| `GET /datacircle/apis/{slug}/best?limit=3` | `GET /apis/{slug}/best` |
| `GET /datacircle/plans?api=&query=&sort=&limit=&offset=` | `GET /plans` |
| `GET /datacircle/providers/{slug}?plans=best` | `GET /providers/{slug}` |

The routes pass on the Datacircle API's JSON unchanged. The routes drop any query parameter unknown to the Datacircle API.

`Register` adds the same routes to an existing router, like the router of `r.Route` or `r.Group`:

```go
r.Route("/gtm", func(r chi.Router) {
	r.Use(middleware.NoCache)
	datacircle.Register(r, nil)
})
```

## Errors

A call that fails gives a `*datacircle.Error`. The routes answer with the error's status and the API's message. `GET /datacircle/apis/bright-data/best` answers with a 404 and the list of every API slug:

```json
{"error": "no API has the slug bright-data", "slugs": ["linkedin-profile", "people-enrichment", "..."]}
```

| Case | Status |
| --- | --- |
| The API refuses the call, like an unknown slug or a limit over 50 | The API's own 400 or 404 |
| More than 60 calls in a minute from your server | 429 with the API's `Retry-After`. The routes first wait the API's time and retry once |
| The API fails or can't be reached | 502 |
| No answer within `Timeout` | 504 |

In your own routes, read the error with `errors.As`:

```go
r.Get("/plans/{slug}", func(w http.ResponseWriter, r *http.Request) {
	best, err := datacircle.FromContext(r.Context()).BestPlans(r.Context(), chi.URLParam(r, "slug"), nil)
	if err != nil {
		var e *datacircle.Error
		if errors.As(err, &e) {
			http.Error(w, e.Message, e.Status)
		}
		return // any other error: the visitor left
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(best.Plans)
})
```

`e.APIStatus` is the API's status. `e.Body` is the API's answer. On a 429, `e.RetryAfter` holds the API's `Retry-After`. A visitor can leave before the answer comes. The routes then stop the call and answer 499. Under chi's `middleware.Timeout`, the routes stop the call at the deadline. The middleware then answers 504.

## Options

```go
client := datacircle.NewClient(&datacircle.Options{
	Timeout:    10 * time.Second,        // per call, the wait on a 429 too
	HTTPClient: &http.Client{},          // your own client, for a proxy or a test
	BaseURL:    "https://api.datacircle.dev/v1",
})
r.Use(datacircle.Middleware(client))
r.Mount("/datacircle", datacircle.Router(client))
```

Pass `nil` for the defaults: `http.DefaultClient` and no timeout. The client asks for gzip. Some responses are over 10 MB unzipped.

In a script or a background job, call the client directly. Skip the middleware:

```go
client := datacircle.NewClient(nil)
apis, err := client.ListAPIs(context.Background())
```

Each `Plan` has the plan's main keys as fields. `plan.Raw` holds the whole plan, unchanged from the API.

## Ask for less

`Provider(ctx, slug, nil)` gives every plan of the provider on each API. For a big provider, the answer is many megabytes. Pass `&datacircle.ProviderOptions{Plans: "best"}` to get the provider's best plan on each API. Pass `Plans: "none"` to get the ranks alone. Over HTTP, add `?plans=best` or `?plans=none` to the URL.

## Links

- Datacircle: https://datacircle.dev
- The API's spec: https://api.datacircle.dev/v1/openapi.json
- The meaning of each key in a plan: https://datacircle.dev/fields

## License

MIT
