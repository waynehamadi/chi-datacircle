package datacircle

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// own answers the first of an API's best plans, through the middleware's client, as an app's route would.
func own(w http.ResponseWriter, r *http.Request) {
	best, err := FromContext(r.Context()).BestPlans(r.Context(), r.URL.Query().Get("slug"), &BestPlansOptions{Limit: 1})
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			writeJSON(w, e.Status, map[string]string{"error": e.Message})
			return
		}
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"first": best.Plans[0].Provider, "of": best.Total})
}

// grouped counts the plans a search finds, in a group with the middleware of its own.
func grouped(w http.ResponseWriter, r *http.Request) {
	found, err := FromContext(r.Context()).SearchPlans(r.Context(), &SearchOptions{Query: r.URL.Query().Get("q"), Limit: 1})
	if err != nil {
		status := 500
		var e *Error
		if errors.As(err, &e) {
			status = e.Status
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"total": found.Total})
}

// app is a chi app with the middleware, the app's own routes and the routes mounted under /datacircle.
func app(client *Client) http.Handler {
	r := chi.NewRouter()
	r.Use(Middleware(client))
	r.Get("/own", own)
	r.Route("/v1", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(Middleware(client))
			r.Get("/grouped", grouped)
		})
	})
	r.Mount("/datacircle", Router(client))
	return r
}

type answer struct {
	status int
	header http.Header
	body   string
}

func get(t *testing.T, method, url string) answer {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return answer{res.StatusCode, res.Header, string(b)}
}

func TestRoutes(t *testing.T) {
	s := newStand(t, api)
	srv := httptest.NewServer(app(NewClient(&Options{BaseURL: s.srv.URL})))
	defer srv.Close()

	cases := []struct {
		path, status, body, asked string
	}{
		{"/datacircle/apis?limit=3&x=1", "200", apisBody, "/apis?"},
		{"/datacircle/apis/email-finder/best?limit=2&sort=price", "200", bestBody, "/apis/email-finder/best?limit=2"},
		{"/datacircle/plans?api=email-finder&query=get+prospect&sort=price&limit=5&offset=5&plans=all&key=s",
			"200", plansBody, "/plans?api=email-finder&limit=5&offset=5&query=get+prospect&sort=price"},
		{"/datacircle/plans?limit=2&limit=3&query=", "200", plansBody, "/plans?limit=2"},
		{"/datacircle/providers/bright-data?plans=best&limit=4", "200", providerBody, "/providers/bright-data?plans=best"},
		{"/datacircle/apis/nope/best", "404", notFound, "/apis/nope/best?"},
		{"/datacircle/apis/a%20b/best", "404", notFound, "/apis/a%20b/best?"},
		{"/datacircle/apis/v1.2/best", "404", notFound, "/apis/v1.2/best?"},
		{"/datacircle/apis/50%25/best", "404", notFound, "/apis/50%25/best?"},
		// chi matches on the escaped path when there is one: %2F stays in the slug, sent on as one segment.
		{"/datacircle/apis/a%2Fb/best", "404", notFound, "/apis/a%2Fb/best?"},
		{"/datacircle/apis/a%2Fb%25c%20d/best", "404", notFound, "/apis/a%2Fb%25c%20d/best?"},
		{"/datacircle/providers/a%2F..%2Fapis", "404", `{"error": "no provider has this slug"}`, "/providers/a%2F..%2Fapis?"},
		{"/datacircle/plans?limit=abc", "400", `{"error": "limit must be a whole number"}`, "/plans?limit=abc"},
		{"/datacircle/providers/nobody", "404", `{"error": "no provider has this slug"}`, "/providers/nobody?"},
	}
	for _, tc := range cases {
		a := get(t, "GET", srv.URL+tc.path)
		if strconv.Itoa(a.status) != tc.status || a.body != tc.body || a.header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("%s: %d %q %v", tc.path, a.status, a.body, a.header)
		}
		r := s.last()
		if asked := r.URL.EscapedPath() + "?" + r.URL.RawQuery; asked != tc.asked {
			t.Fatalf("%s asked %q, want %q", tc.path, asked, tc.asked)
		}
	}

	// HEAD answers as GET does, with no body.
	if a := get(t, "HEAD", srv.URL+"/datacircle/apis"); a.status != 200 || a.body != "" ||
		a.header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("HEAD: %+v", a)
	}
	// Other paths and methods aren't the routes': chi answers 404, or 405 on a route's path.
	before := s.count()
	for _, m := range []string{"GET /datacircle/apis/email-finder 404", "POST /datacircle/apis 405", "GET /datacircle/providers 404",
		"DELETE /datacircle/plans 405", "GET /datacircle 404"} {
		parts := strings.SplitN(m, " ", 3)
		if a := get(t, parts[0], srv.URL+parts[1]); strconv.Itoa(a.status) != parts[2] {
			t.Fatalf("%s: %+v", m, a)
		}
	}
	if s.count() != before {
		t.Fatalf("other paths called the API")
	}
	// The app's own routes, through the middleware's client.
	if a := get(t, "GET", srv.URL+"/own?slug=email-finder"); a.status != 200 || strings.TrimSpace(a.body) != `{"first":"GetProspect","of":5473}` {
		t.Fatalf("own route: %+v", a)
	}
	if a := get(t, "GET", srv.URL+"/own?slug=nope"); a.status != 404 || strings.TrimSpace(a.body) != `{"error":"no API has the slug nope"}` {
		t.Fatalf("own route 404: %+v", a)
	}
	if a := get(t, "GET", srv.URL+"/v1/grouped?q=get+prospect"); a.status != 200 || strings.TrimSpace(a.body) != `{"total":326}` ||
		s.last().URL.RawQuery != "limit=1&query=get+prospect" {
		t.Fatalf("group: %+v %q", a, s.last().URL.RawQuery)
	}
}

func TestRecorder(t *testing.T) {
	// The routes as an app's own tests reach them, through httptest.NewRecorder and no server.
	s := newStand(t, api)
	h := app(NewClient(&Options{BaseURL: s.srv.URL}))
	for _, tc := range []struct{ path, body string }{
		{"/datacircle/apis/email-finder/best?limit=1", bestBody},
		{"/datacircle/plans?query=get%20prospect", plansBody},
		{"/datacircle/providers/bright-data", providerBody},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != 200 || w.Body.String() != tc.body {
			t.Fatalf("%s: %d %q", tc.path, w.Code, w.Body.String())
		}
	}
	if r := s.last(); r.URL.Path != "/providers/bright-data" || r.URL.RawQuery != "" {
		t.Fatalf("asked %s?%s", r.URL.Path, r.URL.RawQuery)
	}
}

func TestPlaces(t *testing.T) {
	s := newStand(t, api)
	client := NewClient(&Options{BaseURL: s.srv.URL})
	r := chi.NewRouter()
	// The routes on the router itself, in a r.Route, in a group, in a r.With's r.Route, mounted in a mounted router; the
	// middleware in a r.Route and on a route by r.With.
	Register(r, client)
	r.Route("/v1", func(r chi.Router) {
		r.Use(Middleware(client))
		r.Get("/own", own)
		r.Get("/ping", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("pong")) })
		r.Route("/dc", func(r chi.Router) { Register(r, client) })
	})
	r.Route("/g", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(middleware.SetHeader("X-Group", "1"))
			Register(r, client)
		})
		Register(r.With(middleware.SetHeader("X-With", "1")).Route("/w", func(chi.Router) {}), client)
	})
	nested := chi.NewRouter()
	nested.Mount("/dc", Router(client))
	r.Mount("/nested", nested)
	r.With(Middleware(client)).Get("/with", own)
	srv := httptest.NewServer(r)
	defer srv.Close()
	for _, tc := range []struct{ path, body, asked string }{
		{"/apis", apisBody, "/apis?"},
		{"/apis/email-finder/best?limit=1", bestBody, "/apis/email-finder/best?limit=1"},
		{"/plans?sort=price", plansBody, "/plans?sort=price"},
		{"/providers/bright-data?plans=none", providerBody, "/providers/bright-data?plans=none"},
		{"/v1/dc/apis/email-finder/best", bestBody, "/apis/email-finder/best?"},
		{"/v1/dc/plans?api=email-finder", plansBody, "/plans?api=email-finder"},
		{"/nested/dc/providers/bright-data", providerBody, "/providers/bright-data?"},
		{"/nested/dc/apis/a%2Fb/best", notFound, "/apis/a%2Fb/best?"},
		{"/g/plans?limit=1", plansBody, "/plans?limit=1"},
		{"/g/w/apis/email-finder/best", bestBody, "/apis/email-finder/best?"},
	} {
		a := get(t, "GET", srv.URL+tc.path)
		got := s.last()
		if a.body != tc.body || got.URL.EscapedPath()+"?"+got.URL.RawQuery != tc.asked {
			t.Fatalf("%s: %+v asked %s?%s", tc.path, a, got.URL.EscapedPath(), got.URL.RawQuery)
		}
		// The group's and r.With's own middleware ran on its routes alone.
		if g, w := a.header.Get("X-Group"), a.header.Get("X-With"); (g == "1") != strings.HasPrefix(tc.path, "/g/plans") ||
			(w == "1") != strings.HasPrefix(tc.path, "/g/w/") {
			t.Fatalf("%s: X-Group %q, X-With %q", tc.path, g, w)
		}
	}
	if a := get(t, "HEAD", srv.URL+"/v1/dc/apis"); a.status != 200 || a.body != "" {
		t.Fatalf("HEAD: %+v", a)
	}
	if a := get(t, "GET", srv.URL+"/apis/nope/best"); a.status != 404 || a.body != notFound {
		t.Fatalf("404: %+v", a)
	}
	for _, p := range []string{"/v1/own?slug=email-finder", "/with?slug=email-finder"} {
		if a := get(t, "GET", srv.URL+p); a.status != 200 || strings.TrimSpace(a.body) != `{"first":"GetProspect","of":5473}` {
			t.Fatalf("%s: %+v", p, a)
		}
		if s.last().URL.Path != "/apis/email-finder/best" {
			t.Fatalf("%s called %s, not the stand-in", p, s.last().URL)
		}
	}
	if a := get(t, "GET", srv.URL+"/v1/ping"); a.status != 200 || a.body != "pong" {
		t.Fatalf("the app's other routes: %+v", a)
	}
}

func TestRouteFailures(t *testing.T) {
	cases := []struct {
		name       string
		answer     func(w http.ResponseWriter, r *http.Request, n int)
		timeout    time.Duration
		status     int
		body       string
		retryAfter string
	}{
		{"429 twice", func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Retry-After", "1")
			gzipped(w, r, 429, `{"error": "more than 60 calls in a minute"}`)
		}, 0, 429, `{"error": "more than 60 calls in a minute"}`, "1"},
		{"500", func(w http.ResponseWriter, r *http.Request, n int) { gzipped(w, r, 500, `{"error": "boom"}`) }, 0,
			502, `{"error":"datacircle: 500 Internal Server Error"}`, ""},
		{"HTML", func(w http.ResponseWriter, r *http.Request, n int) { w.Write([]byte("<html>")) }, 0,
			502, `{"error":"datacircle: 200 OK"}`, ""},
		{"4xx with no words", func(w http.ResponseWriter, r *http.Request, n int) {
			w.WriteHeader(403)
			w.Write([]byte("<html>no</html>"))
		}, 0, 403, `{"error":"403 Forbidden"}`, ""},
		{"no answer", func(w http.ResponseWriter, r *http.Request, n int) { <-r.Context().Done() }, 300 * time.Millisecond,
			504, `{"error":"datacircle: no answer in 300ms"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStand(t, tc.answer)
			srv := httptest.NewServer(Router(NewClient(&Options{BaseURL: s.srv.URL, Timeout: tc.timeout})))
			defer srv.Close()
			got := get(t, "GET", srv.URL+"/apis")
			if got.status != tc.status || got.body != tc.body || got.header.Get("Retry-After") != tc.retryAfter ||
				got.header.Get("Content-Type") != "application/json; charset=utf-8" {
				t.Fatalf("%+v", got)
			}
		})
	}

	// The API unreachable.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	srv := httptest.NewServer(app(NewClient(&Options{BaseURL: "http://" + addr})))
	defer srv.Close()
	if a := get(t, "GET", srv.URL+"/datacircle/plans"); a.status != 502 || !strings.Contains(a.body, "connection refused") {
		t.Fatalf("refused: %+v", a)
	}
}

// statusSeen records the status a handler writes, as an access log would.
type statusSeen struct {
	http.ResponseWriter
	mu     *sync.Mutex
	status *int
}

func (w statusSeen) WriteHeader(code int) {
	w.mu.Lock()
	*w.status = code
	w.mu.Unlock()
	w.ResponseWriter.WriteHeader(code)
}

// hanging is a stand-in that answers nothing, and closes stopped when the call to it ends.
func hanging(t *testing.T) (*stand, chan struct{}) {
	stopped := make(chan struct{})
	s := newStand(t, func(w http.ResponseWriter, r *http.Request, n int) {
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(10 * time.Second):
		}
	})
	return s, stopped
}

func TestVisitorGoneStopsTheCall(t *testing.T) {
	s, stopped := hanging(t)
	r := chi.NewRouter()
	r.Mount("/datacircle", Router(NewClient(&Options{BaseURL: s.srv.URL})))
	var mu sync.Mutex
	status := 0
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(done)
		r.ServeHTTP(statusSeen{w, &mu, &status}, req)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/datacircle/providers/bright-data", nil)
	if _, err := http.DefaultClient.Do(req); err == nil {
		t.Fatal("answered")
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("the API's call went on after the visitor left")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the route went on after the visitor left")
	}
	mu.Lock()
	defer mu.Unlock()
	if status != StatusClientClosedRequest {
		t.Fatalf("status %d", status)
	}
}

func TestChiTimeout(t *testing.T) {
	// Under chi's Timeout, a call past its time stops and the middleware answers its 504, with nothing written before.
	s, stopped := hanging(t)
	r := chi.NewRouter()
	r.Use(middleware.Timeout(300 * time.Millisecond))
	r.Mount("/datacircle", Router(NewClient(&Options{BaseURL: s.srv.URL})))
	var logged bytes.Buffer
	srv := httptest.NewUnstartedServer(r)
	srv.Config.ErrorLog = log.New(&logged, "", 0)
	srv.Start()
	defer srv.Close()
	start := time.Now()
	a := get(t, "GET", srv.URL+"/datacircle/plans")
	if a.status != 504 || a.body != "" || time.Since(start) > 3*time.Second {
		t.Fatalf("%+v", a)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("the API's call went on past the timeout")
	}
	srv.Close()
	if logged.Len() != 0 {
		t.Fatalf("the server logged %q", logged.String())
	}
}

func TestChiCompress(t *testing.T) {
	// The API's JSON, unpacked by the client, packed again by chi's Compress for a visitor who asks for gzip.
	s := newStand(t, api)
	r := chi.NewRouter()
	r.Use(middleware.Compress(5))
	r.Mount("/datacircle", Router(NewClient(&Options{BaseURL: s.srv.URL})))
	srv := httptest.NewServer(r)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/datacircle/apis/email-finder/best", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	zr, err := gzip.NewReader(res.Body)
	if err != nil || res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("%v %v", res.Header, err)
	}
	b, _ := io.ReadAll(zr)
	if res.StatusCode != 200 || string(b) != bestBody {
		t.Fatalf("%d %q", res.StatusCode, b)
	}
}

func TestMiddlewareClients(t *testing.T) {
	mine := NewClient(&Options{BaseURL: "http://127.0.0.1:1"})
	var mu sync.Mutex
	var got []*Client
	note := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, FromContext(r.Context()))
		mu.Unlock()
		w.Write([]byte("ok"))
	}
	r := chi.NewRouter()
	r.Get("/none", note)
	r.With(Middleware(mine)).Get("/mine", note)
	r.With(Middleware(nil)).Get("/nil", note)
	// Outside chi: a plain net/http handler wrapped by the middleware.
	plain := http.NewServeMux()
	plain.Handle("/plain", Middleware(mine)(http.HandlerFunc(note)))
	for _, tc := range []struct {
		h    http.Handler
		path string
	}{{r, "/none"}, {r, "/mine"}, {r, "/nil"}, {r, "/none"}, {plain, "/plain"}} {
		w := httptest.NewRecorder()
		tc.h.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != 200 || w.Body.String() != "ok" {
			t.Fatalf("%s: %d %q", tc.path, w.Code, w.Body.String())
		}
	}
	if len(got) != 5 || got[0] != shared || got[1] != mine || got[2] != shared || got[3] != shared || got[4] != mine ||
		shared.base != BaseURL {
		t.Fatalf("%v", got)
	}
	if FromContext(NewContext(context.Background(), mine)) != mine || FromContext(NewContext(context.Background(), nil)) != shared {
		t.Fatal("NewContext")
	}
}
