package datacircle

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
)

// StatusClientClosedRequest is the status a route answers with when the visitor left before the API answered: the
// call is stopped and nothing of the API's is written.
const StatusClientClosedRequest = 499

type contextKey struct{}

var shared = NewClient(nil)

// Middleware gives a middleware that sets client in each request's context, read back by FromContext:
//
//	r.Use(datacircle.Middleware(client))
//
// It goes wherever chi takes a middleware: r.Use, a group's or a route's (r.With). It is plain net/http, so it works
// outside chi too. A nil client is one calling BaseURL with http.DefaultClient.
func Middleware(client *Client) func(http.Handler) http.Handler {
	if client == nil {
		client = shared
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), client)))
		})
	}
}

// NewContext gives a copy of ctx holding client, as Middleware sets it on each request.
func NewContext(ctx context.Context, client *Client) context.Context {
	return context.WithValue(ctx, contextKey{}, client)
}

// FromContext gives the Client Middleware set on the request, read from r.Context(), or one calling BaseURL with
// http.DefaultClient where none did. Pass each method r.Context() too: the call stops when the visitor leaves.
func FromContext(ctx context.Context) *Client {
	if client, ok := ctx.Value(contextKey{}).(*Client); ok && client != nil {
		return client
	}
	return shared
}

// Router gives a chi router answering the API's four calls with its JSON from the app's own address, to mount where
// you like:
//
//	r.Mount("/datacircle", datacircle.Router(client))
//
// It answers GET (and HEAD) /apis, /apis/{slug}/best, /plans and /providers/{slug}, as Register adds them.
func Router(client *Client) chi.Router {
	r := chi.NewRouter()
	Register(r, client)
	return r
}

// Register adds four routes to r, a router, a group or a r.Route's, each answering one call of the API with its JSON
// from the app's own address: GET (and HEAD) /apis, /apis/{slug}/best, /plans and /providers/{slug} under r's path.
//
//	r.Route("/datacircle", func(r chi.Router) { datacircle.Register(r, client) })
//
// Only the API's own query parameters are passed on. A call that fails answers in the API's status and words, as 404
// {"error": "no API has the slug ...", "slugs": [...]}, a 429 with its Retry-After, an API down 502, past the Timeout
// 504. A nil client is one calling BaseURL with http.DefaultClient.
func Register(r chi.Router, client *Client) {
	if client == nil {
		client = shared
	}
	for _, route := range []struct {
		path   string
		handle http.HandlerFunc
	}{
		{"/apis", handler(client, func(*http.Request) string { return "/apis" }, nil)},
		{"/apis/{slug}/best", handler(client, func(r *http.Request) string { return "/apis/" + slug(r) + "/best" },
			[]string{"limit"})},
		{"/plans", handler(client, func(*http.Request) string { return "/plans" },
			[]string{"api", "query", "sort", "limit", "offset"})},
		{"/providers/{slug}", handler(client, func(r *http.Request) string { return "/providers/" + slug(r) },
			[]string{"plans"})},
	} {
		r.Get(route.path, route.handle)
		r.Head(route.path, route.handle)
	}
}

// slug is the route's {slug}, escaped as one segment of the API's path. chi matches on the escaped path when the
// request has one (a %2F in it), and then gives the parameter escaped.
func slug(r *http.Request) string {
	s := chi.URLParam(r, "slug")
	if r.URL.RawPath != "" {
		if unescaped, err := url.PathUnescape(s); err == nil {
			s = unescaped
		}
	}
	return url.PathEscape(s)
}

func handler(client *Client, path func(*http.Request) string, keys []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		asked := r.URL.Query()
		q := url.Values{}
		for _, key := range keys {
			set(q, key, asked.Get(key))
		}
		body, err := client.get(r.Context(), path(r), q)
		if cause := r.Context().Err(); cause != nil {
			// The visitor left: a provider's answer can be many megabytes, and no one reads it. A deadline on the
			// request is its middleware's to answer, as chi's Timeout does with a 504.
			if errors.Is(cause, context.Canceled) {
				w.WriteHeader(StatusClientClosedRequest)
			}
			return
		}
		if err == nil {
			write(w, http.StatusOK, body)
			return
		}
		var e *Error
		if !errors.As(err, &e) {
			write(w, http.StatusBadGateway, words(err.Error()))
			return
		}
		if e.RetryAfter != "" {
			w.Header().Set("Retry-After", e.RetryAfter)
		}
		if e.Body != nil && isObject(e.Body) {
			write(w, e.Status, e.Body)
			return
		}
		write(w, e.Status, words(e.Message))
	}
}

func write(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func words(message string) []byte {
	b, _ := json.Marshal(map[string]string{"error": message})
	return b
}

// isObject says whether b is a JSON object, as the API's refusals are.
func isObject(b []byte) bool {
	for _, ch := range b {
		switch ch {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return ch == '{'
	}
	return false
}
