// Package datacircle is chi middleware for Datacircle's open API: find the best GTM APIs.
//
// Middleware gives each request a Client making the API's four calls, and Router answers them from the app's own
// address. The API needs no key: https://api.datacircle.dev/v1 (its spec: https://api.datacircle.dev/v1/openapi.json).
// More at https://datacircle.dev
package datacircle

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// BaseURL is the API's address.
const BaseURL = "https://api.datacircle.dev/v1"

// Version is this module's version, sent in each call's User-Agent.
const Version = "0.1.0"

// Options set where a Client calls. Its zero value, or nil, calls BaseURL with http.DefaultClient and no timeout.
type Options struct {
	// BaseURL is the API's address, BaseURL when empty.
	BaseURL string
	// HTTPClient makes the calls, http.DefaultClient when nil.
	HTTPClient *http.Client
	// Timeout bounds each call, a 429's wait included: past it the call fails with a 504 Error. None when 0.
	Timeout time.Duration
}

// Error is a call that failed. Status is the API's own for its refusals (4xx), as 404 "no API has the slug ...", with
// its words in Message and its JSON answer in Body. An API that fails or can't be reached is a 502, one that doesn't
// answer within the Timeout a 504.
type Error struct {
	// Status is the status to answer with: the API's 4xx, or 502 or 504.
	Status int
	// APIStatus is the API's status, 0 when it didn't answer.
	APIStatus int
	// Message is the API's words for a 4xx, else what went wrong.
	Message string
	// Body is the API's JSON answer to a 4xx, like {"error": ..., "slugs": [...]} for an unknown API.
	Body json.RawMessage
	// RetryAfter is the API's Retry-After on a 429, in seconds, "" otherwise.
	RetryAfter string
	// Err is the cause, when the API didn't answer.
	Err error
}

func (e *Error) Error() string { return e.Message }

func (e *Error) Unwrap() error { return e.Err }

// Client makes the four calls of Datacircle's open API. No key. Its methods are safe to call from many goroutines.
type Client struct {
	base    string
	http    *http.Client
	timeout time.Duration
}

// NewClient gives a Client calling where opts say: nil calls BaseURL with http.DefaultClient.
func NewClient(opts *Options) *Client {
	c := &Client{base: BaseURL, http: http.DefaultClient}
	if opts != nil {
		if opts.BaseURL != "" {
			c.base = strings.TrimRight(opts.BaseURL, "/")
		}
		if opts.HTTPClient != nil {
			c.http = opts.HTTPClient
		}
		c.timeout = opts.Timeout
	}
	return c
}

// API is one API on the sheet.
type API struct {
	API       string   `json:"api"`
	Slug      string   `json:"slug"`
	Plans     int      `json:"plans"`
	Providers int      `json:"providers"`
	SheetPage string   `json:"sheetPage"`
	BestPage  string   `json:"bestPage"`
	Best      *TopPlan `json:"best"`
}

// TopPlan is the plan an API's sheet ranks first.
type TopPlan struct {
	Provider    string   `json:"provider"`
	Plan        string   `json:"plan"`
	Score       *float64 `json:"score"`
	PerThousand *float64 `json:"perThousand"`
}

// Plan is one plan, with the keys that choose a plan. Raw holds it as the API gave it, with every other key.
type Plan struct {
	Provider string `json:"provider"`
	API      string `json:"api"`
	Plan     string `json:"plan"`
	// Rank is the plan's place among its API's scored plans, 1 the best. Nil on a plan with no score.
	Rank *int `json:"rank"`
	// Score is its score out of 100 on Datacircle's benchmark. Nil until its call is benchmarked.
	Score *float64 `json:"score"`
	// PerThousand is what 1,000 items cost on it, in dollars. Nil with no public price.
	PerThousand *float64 `json:"perThousand"`
	// NotFoundPerThousand is what 1,000 items it has no answer for cost, in dollars.
	NotFoundPerThousand *float64 `json:"notFoundPerThousand"`
	// Billing is how you pay: free, on-demand, one-time, contact, monthly...
	Billing string `json:"billing"`
	// Pay is the plan's price, in Currency.
	Pay         *float64 `json:"pay"`
	Currency    string   `json:"currency"`
	Website     string   `json:"website"`
	PricingPage string   `json:"pricingPage"`
	// Page is the plan's own page on datacircle.dev.
	Page string `json:"page"`
	// Raw is the plan as the API gave it.
	Raw json.RawMessage `json:"-"`
}

// UnmarshalJSON reads a plan and keeps it whole in Raw.
func (p *Plan) UnmarshalJSON(b []byte) error {
	type plan Plan
	if err := json.Unmarshal(b, (*plan)(p)); err != nil {
		return err
	}
	p.Raw = append(json.RawMessage(nil), b...)
	return nil
}

// BestPlans is an API's plans, best first.
type BestPlans struct {
	API       string `json:"api"`
	Slug      string `json:"slug"`
	SheetPage string `json:"sheetPage"`
	BestPage  string `json:"bestPage"`
	// Total is how many plans the API has.
	Total int    `json:"total"`
	Plans []Plan `json:"plans"`
}

// PlanSearch is the plans a search found.
type PlanSearch struct {
	// Total is how many plans were found, Offset how many were skipped first.
	Total  int `json:"total"`
	Offset int `json:"offset"`
	// SheetPage and BestPage are the API's pages, when the search is one API's.
	SheetPage string `json:"sheetPage"`
	BestPage  string `json:"bestPage"`
	Plans     []Plan `json:"plans"`
}

// Provider is one provider on each API it sells.
type Provider struct {
	Provider string        `json:"provider"`
	Slug     string        `json:"slug"`
	Website  string        `json:"website"`
	APIs     []ProviderAPI `json:"apis"`
}

// ProviderAPI is one API a provider sells, and its rank there.
type ProviderAPI struct {
	API  string `json:"api"`
	Slug string `json:"slug"`
	// Rank is the provider's place among the API's providers, 1 the best. Nil where none of its plans has a rank.
	Rank      *int   `json:"rank"`
	SheetPage string `json:"sheetPage"`
	BestPage  string `json:"bestPage"`
	// PlanCount is how many plans it has on the API, Plans those ProviderOptions.Plans asks for.
	PlanCount int    `json:"planCount"`
	Plans     []Plan `json:"plans"`
}

// BestPlansOptions are BestPlans' parameters.
type BestPlansOptions struct {
	// Limit is how many plans to give, 1 to 50. 10 when 0.
	Limit int
}

// SearchOptions are SearchPlans' parameters.
type SearchOptions struct {
	// API is an API's name or slug: only its plans. Every API when empty.
	API string
	// Query is words that must all appear in the provider's or plan's name.
	Query string
	// Sort is score (best first, the default), provider (A to Z) or price ($ per 1,000, lowest first).
	Sort string
	// Limit is how many plans to give, 1 to 50. 10 when 0.
	Limit int
	// Offset is how many found plans to skip first.
	Offset int
}

// ProviderOptions are Provider's parameters.
type ProviderOptions struct {
	// Plans is which of its plans each API gives: all (the default), best (its best plan alone) or none.
	Plans string
}

// ListAPIs calls GET /apis: every API on the sheet, in its order, with its slug, its counts and its best plan.
func (c *Client) ListAPIs(ctx context.Context) ([]API, error) {
	var out []API
	return out, c.decode(ctx, "/apis", nil, &out)
}

// BestPlans calls GET /apis/{slug}/best: the API's plans, best first by score, each with its rank.
func (c *Client) BestPlans(ctx context.Context, slug string, opts *BestPlansOptions) (*BestPlans, error) {
	q := url.Values{}
	if opts != nil && opts.Limit != 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	out := new(BestPlans)
	return out, c.decode(ctx, "/apis/"+url.PathEscape(slug)+"/best", q, out)
}

// SearchPlans calls GET /plans: every plan, or an API's, or those whose provider or plan name holds every word of
// Query.
func (c *Client) SearchPlans(ctx context.Context, opts *SearchOptions) (*PlanSearch, error) {
	q := url.Values{}
	if opts != nil {
		set(q, "api", opts.API)
		set(q, "query", opts.Query)
		set(q, "sort", opts.Sort)
		if opts.Limit != 0 {
			q.Set("limit", strconv.Itoa(opts.Limit))
		}
		if opts.Offset != 0 {
			q.Set("offset", strconv.Itoa(opts.Offset))
		}
	}
	out := new(PlanSearch)
	return out, c.decode(ctx, "/plans", q, out)
}

// Provider calls GET /providers/{slug}: one provider on each API it sells, with its rank there. Its slug is its name
// in lowercase letters and digits, the rest a hyphen, as Bright Data's bright-data.
func (c *Client) Provider(ctx context.Context, slug string, opts *ProviderOptions) (*Provider, error) {
	q := url.Values{}
	if opts != nil {
		set(q, "plans", opts.Plans)
	}
	out := new(Provider)
	return out, c.decode(ctx, "/providers/"+url.PathEscape(slug), q, out)
}

func set(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}

func (c *Client) decode(ctx context.Context, path string, q url.Values, out any) error {
	body, err := c.get(ctx, path, q)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &Error{Status: http.StatusBadGateway, APIStatus: http.StatusOK, Message: "datacircle: " + err.Error(), Err: err}
	}
	return nil
}

var errTimeout = errors.New("no answer in time")

// get calls one path and gives its JSON as it came. A 429 is waited for once, a minute at most.
func (c *Client) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, c.timeout, errTimeout)
		defer cancel()
	}
	for try := 0; ; try++ {
		status, header, body, err := c.do(ctx, u)
		if err != nil {
			return nil, c.failed(ctx, err)
		}
		if status == http.StatusTooManyRequests && try == 0 {
			wait, _ := strconv.Atoi(header.Get("Retry-After"))
			if wait < 1 || wait > 60 {
				wait = 60
			}
			timer := time.NewTimer(time.Duration(wait) * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, c.failed(ctx, ctx.Err())
			case <-timer.C:
			}
			continue
		}
		if status >= 400 && status < 500 {
			e := &Error{Status: status, APIStatus: status, Message: strconv.Itoa(status) + " " + http.StatusText(status)}
			var words struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &words) == nil {
				e.Body = body
				if words.Error != "" {
					e.Message = words.Error
				}
			}
			if status == http.StatusTooManyRequests {
				e.RetryAfter = header.Get("Retry-After")
			}
			return nil, e
		}
		if status != http.StatusOK || !json.Valid(body) {
			return nil, &Error{Status: http.StatusBadGateway, APIStatus: status,
				Message: fmt.Sprintf("datacircle: %d %s", status, http.StatusText(status))}
		}
		return body, nil
	}
}

// do makes one call. It asks for gzip itself, so the answer comes packed whatever the HTTP client's transport: some
// are over 10 MB whole.
func (c *Client) do(ctx context.Context, u string) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("User-Agent", "chi-datacircle/"+Version)
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	var r io.Reader = res.Body
	if strings.EqualFold(res.Header.Get("Content-Encoding"), "gzip") && !res.Uncompressed {
		zr, err := gzip.NewReader(res.Body)
		if err != nil {
			return 0, nil, nil, err
		}
		defer zr.Close()
		r = zr
	}
	body, err := io.ReadAll(r)
	if err != nil {
		return 0, nil, nil, err
	}
	return res.StatusCode, res.Header, body, nil
}

// failed is a call that got no answer: the caller's context's error as it is, else a 504 past the Timeout, else a
// 502.
func (c *Client) failed(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errTimeout) {
		return &Error{Status: http.StatusGatewayTimeout, Message: fmt.Sprintf("datacircle: no answer in %s", c.timeout),
			Err: err}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &Error{Status: http.StatusBadGateway, Message: "datacircle: " + err.Error(), Err: err}
}
