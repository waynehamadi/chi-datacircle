package datacircle

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// stand is a stand-in for the API: each call is recorded, and answer says what it gives.
type stand struct {
	mu     sync.Mutex
	calls  []*http.Request
	answer func(w http.ResponseWriter, r *http.Request, n int)
	srv    *httptest.Server
}

func newStand(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, n int)) *stand {
	s := &stand{answer: answer}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, r)
		n := len(s.calls)
		s.mu.Unlock()
		s.answer(w, r, n)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stand) last() *http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		return nil
	}
	return s.calls[len(s.calls)-1]
}

func (s *stand) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// gzipped writes body packed when the call asks for gzip, as the API does.
func gzipped(w http.ResponseWriter, r *http.Request, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(status)
		zw := gzip.NewWriter(w)
		zw.Write([]byte(body))
		zw.Close()
		return
	}
	w.WriteHeader(status)
	w.Write([]byte(body))
}

const (
	apisBody     = `[{"api":"Employee email","slug":"email-finder","plans":5473,"providers":300,"sheetPage":"https://datacircle.dev/email-finder-api-pricing","bestPage":"https://datacircle.dev/best-email-finder-api","best":{"provider":"GetProspect","plan":"Growth 50k","score":84.2,"perThousand":7.98}},{"api":"Domain WHOIS","slug":"domain-whois","plans":3,"providers":2,"sheetPage":null,"bestPage":null,"best":null}]`
	planJSON     = `{"provider":"GetProspect","api":"Employee email","plan":"Growth 50k","rank":1,"score":84.2,"perThousand":7.98,"notFoundPerThousand":0,"billing":"monthly","pay":399,"currency":"USD","website":"https://getprospect.com","pricingPage":"https://getprospect.com/pricing","page":"https://datacircle.dev/getprospect-growth-50k","latencyMs":812}`
	bestBody     = `{"api":"Employee email","slug":"email-finder","sheetPage":"https://datacircle.dev/email-finder-api-pricing","bestPage":"https://datacircle.dev/best-email-finder-api","total":5473,"plans":[` + planJSON + `]}`
	plansBody    = `{"total":326,"offset":5,"plans":[` + planJSON + `]}`
	providerBody = `{"provider":"Bright Data","slug":"bright-data","website":"https://brightdata.com","apis":[{"api":"Employee profile","slug":"linkedin-profile","rank":87,"sheetPage":"https://datacircle.dev/linkedin-profile-api-pricing","bestPage":null,"planCount":3,"plans":[` + planJSON + `]}]}`
	notFound     = `{"error": "no API has the slug nope", "slugs": ["email-finder", "domain-whois"]}`
)

// api answers as the API does on each path.
func api(w http.ResponseWriter, r *http.Request, _ int) {
	switch {
	case r.URL.Path == "/apis":
		gzipped(w, r, 200, apisBody)
	case r.URL.Path == "/apis/email-finder/best":
		gzipped(w, r, 200, bestBody)
	case strings.HasPrefix(r.URL.Path, "/apis/") && strings.HasSuffix(r.URL.Path, "/best"):
		gzipped(w, r, 404, notFound)
	case r.URL.Path == "/plans" && r.URL.Query().Get("limit") == "abc":
		gzipped(w, r, 400, `{"error": "limit must be a whole number"}`)
	case r.URL.Path == "/plans":
		gzipped(w, r, 200, plansBody)
	case r.URL.Path == "/providers/bright-data":
		gzipped(w, r, 200, providerBody)
	default:
		gzipped(w, r, 404, `{"error": "no provider has this slug"}`)
	}
}

func TestClientCalls(t *testing.T) {
	s := newStand(t, api)
	c := NewClient(&Options{BaseURL: s.srv.URL + "/"})
	ctx := context.Background()

	apis, err := c.ListAPIs(ctx)
	if err != nil || len(apis) != 2 || apis[0].Slug != "email-finder" || apis[0].Best == nil || *apis[0].Best.Score != 84.2 ||
		apis[1].Best != nil || apis[1].SheetPage != "" {
		t.Fatalf("ListAPIs: %+v %v", apis, err)
	}
	r := s.last()
	if r.Header.Get("Accept-Encoding") != "gzip" || r.Header.Get("User-Agent") != "chi-datacircle/"+Version ||
		r.Header.Get("Accept") != "application/json" || r.URL.RawQuery != "" {
		t.Fatalf("ListAPIs asked %v %q", r.Header, r.URL.RawQuery)
	}

	best, err := c.BestPlans(ctx, "email-finder", &BestPlansOptions{Limit: 3})
	if err != nil || best.Total != 5473 || len(best.Plans) != 1 || *best.Plans[0].Rank != 1 || best.Plans[0].Billing != "monthly" ||
		*best.Plans[0].Pay != 399 || best.Plans[0].Page == "" {
		t.Fatalf("BestPlans: %+v %v", best, err)
	}
	if !bytes.Contains(best.Plans[0].Raw, []byte(`"latencyMs":812`)) {
		t.Fatalf("Raw lost a key: %s", best.Plans[0].Raw)
	}
	if q := s.last().URL.RawQuery; q != "limit=3" {
		t.Fatalf("BestPlans asked %q", q)
	}
	if _, err := c.BestPlans(ctx, "email-finder", nil); err != nil || s.last().URL.RawQuery != "" {
		t.Fatalf("BestPlans with no options asked %q: %v", s.last().URL.RawQuery, err)
	}

	found, err := c.SearchPlans(ctx, &SearchOptions{API: "Employee email", Query: "get prospect", Sort: "price", Limit: 5, Offset: 5})
	if err != nil || found.Total != 326 || found.Offset != 5 || len(found.Plans) != 1 {
		t.Fatalf("SearchPlans: %+v %v", found, err)
	}
	if q := s.last().URL.Query(); q.Get("api") != "Employee email" || q.Get("query") != "get prospect" || q.Get("sort") != "price" ||
		q.Get("limit") != "5" || q.Get("offset") != "5" || len(q) != 5 {
		t.Fatalf("SearchPlans asked %v", q)
	}
	if _, err := c.SearchPlans(ctx, nil); err != nil || s.last().URL.RawQuery != "" {
		t.Fatalf("SearchPlans with no options asked %q: %v", s.last().URL.RawQuery, err)
	}

	p, err := c.Provider(ctx, "bright-data", &ProviderOptions{Plans: "best"})
	if err != nil || p.Provider != "Bright Data" || len(p.APIs) != 1 || *p.APIs[0].Rank != 87 || p.APIs[0].PlanCount != 3 ||
		p.APIs[0].BestPage != "" || len(p.APIs[0].Plans) != 1 {
		t.Fatalf("Provider: %+v %v", p, err)
	}
	if q := s.last().URL.RawQuery; q != "plans=best" {
		t.Fatalf("Provider asked %q", q)
	}

	// A slug is one segment of the path, whatever it holds.
	_, err = c.BestPlans(ctx, "a b/c?d", nil)
	if got := s.last().URL.EscapedPath(); got != "/apis/a%20b%2Fc%3Fd/best" {
		t.Fatalf("slug sent as %q", got)
	}
	var e *Error
	if !errors.As(err, &e) || e.Status != 404 || e.APIStatus != 404 || e.Message != "no API has the slug nope" ||
		!bytes.Contains(e.Body, []byte(`"slugs"`)) {
		t.Fatalf("404: %#v", err)
	}
	_, err = c.SearchPlans(ctx, &SearchOptions{Query: "x", Limit: -1})
	if q := s.last().URL.Query().Get("limit"); q != "-1" {
		t.Fatalf("a limit out of range is the API's to refuse, sent %q", q)
	}
}

func TestClientGzipWithAnyTransport(t *testing.T) {
	// A transport that unpacks nothing itself still gets the answer packed, and the client unpacks it.
	s := newStand(t, api)
	c := NewClient(&Options{BaseURL: s.srv.URL, HTTPClient: &http.Client{Transport: &http.Transport{DisableCompression: true}}})
	apis, err := c.ListAPIs(context.Background())
	if err != nil || len(apis) != 2 {
		t.Fatalf("%v %v", apis, err)
	}
	// And an answer that comes unpacked is read as it is.
	plain := newStand(t, func(w http.ResponseWriter, r *http.Request, _ int) { w.Write([]byte(apisBody)) })
	if apis, err := NewClient(&Options{BaseURL: plain.srv.URL}).ListAPIs(context.Background()); err != nil || len(apis) != 2 {
		t.Fatalf("%v %v", apis, err)
	}
}

func TestClientFailures(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		answer     func(w http.ResponseWriter, r *http.Request, n int)
		status     int
		apiStatus  int
		message    string
		retryAfter string
		calls      int
	}{
		{"429 once is waited for", func(w http.ResponseWriter, r *http.Request, n int) {
			if n == 1 {
				w.Header().Set("Retry-After", "1")
				gzipped(w, r, 429, `{"error": "more than 60 calls in a minute"}`)
				return
			}
			gzipped(w, r, 200, apisBody)
		}, 0, 0, "", "", 2},
		{"429 twice", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Retry-After", "1")
			gzipped(w, r, 429, `{"error": "more than 60 calls in a minute"}`)
		}, 429, 429, "more than 60 calls in a minute", "1", 2},
		{"400 in its words", func(w http.ResponseWriter, r *http.Request, n int) {
			gzipped(w, r, 400, `{"error": "limit must be a whole number"}`)
		}, 400, 400, "limit must be a whole number", "", 1},
		{"4xx with no words", func(w http.ResponseWriter, r *http.Request, n int) {
			w.WriteHeader(403)
			w.Write([]byte("<html>no</html>"))
		}, 403, 403, "403 Forbidden", "", 1},
		{"500", func(w http.ResponseWriter, r *http.Request, n int) {
			gzipped(w, r, 500, `{"error": "boom"}`)
		}, 502, 500, "datacircle: 500 Internal Server Error", "", 1},
		{"HTML on 200", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Write([]byte("<html>maintenance</html>"))
		}, 502, 200, "datacircle: 200 OK", "", 1},
		{"JSON of another shape", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Write([]byte(`{"apis": 1}`))
		}, 502, 200, "datacircle: json: cannot unmarshal object into Go value of type []datacircle.API", "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStand(t, tc.answer)
			start := time.Now()
			apis, err := NewClient(&Options{BaseURL: s.srv.URL}).ListAPIs(ctx)
			if s.count() != tc.calls {
				t.Fatalf("%d calls, want %d", s.count(), tc.calls)
			}
			if tc.calls == 2 && time.Since(start) < time.Second {
				t.Fatalf("Retry-After not waited")
			}
			if tc.status == 0 {
				if err != nil || len(apis) != 2 {
					t.Fatalf("%v %v", apis, err)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || e.Status != tc.status || e.APIStatus != tc.apiStatus || e.Message != tc.message ||
				e.RetryAfter != tc.retryAfter {
				t.Fatalf("got %#v", err)
			}
		})
	}
}

func TestClientNoAnswer(t *testing.T) {
	hang := newStand(t, func(w http.ResponseWriter, r *http.Request, n int) { <-r.Context().Done() })
	start := time.Now()
	_, err := NewClient(&Options{BaseURL: hang.srv.URL, Timeout: 300 * time.Millisecond}).ListAPIs(context.Background())
	var e *Error
	if !errors.As(err, &e) || e.Status != 504 || e.APIStatus != 0 || e.Message != "datacircle: no answer in 300ms" ||
		time.Since(start) > 2*time.Second {
		t.Fatalf("timeout: %#v", err)
	}

	// The timeout bounds a 429's wait too.
	slow := newStand(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Retry-After", "30")
		gzipped(w, r, 429, `{"error": "more than 60 calls in a minute"}`)
	})
	start = time.Now()
	_, err = NewClient(&Options{BaseURL: slow.srv.URL, Timeout: 500 * time.Millisecond}).ListAPIs(context.Background())
	if !errors.As(err, &e) || e.Status != 504 || time.Since(start) > 2*time.Second {
		t.Fatalf("timeout on a 429's wait: %#v", err)
	}

	// The caller's context ends the call with its own error.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = NewClient(&Options{BaseURL: hang.srv.URL, Timeout: time.Minute}).ListAPIs(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &e) {
		t.Fatalf("caller's context: %#v", err)
	}

	// A port nothing listens on.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	_, err = NewClient(&Options{BaseURL: "http://" + addr}).ListAPIs(context.Background())
	if !errors.As(err, &e) || e.Status != 502 || !strings.Contains(e.Message, "connection refused") || e.Unwrap() == nil {
		t.Fatalf("refused: %#v", err)
	}
}
