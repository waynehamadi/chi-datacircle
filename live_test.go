package datacircle

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// TestLive calls the API itself: DATACIRCLE_LIVE=1 go test -run Live
func TestLive(t *testing.T) {
	if os.Getenv("DATACIRCLE_LIVE") != "1" {
		t.Skip("DATACIRCLE_LIVE=1 calls the API")
	}
	ctx := context.Background()
	rec := &recorder{}
	c := NewClient(&Options{Timeout: time.Minute, HTTPClient: &http.Client{Transport: rec}})

	apis, err := c.ListAPIs(ctx)
	if err != nil || len(apis) < 50 || apis[0].Slug == "" || apis[0].Best == nil {
		t.Fatalf("ListAPIs: %d %v", len(apis), err)
	}
	if rec.encoding != "gzip" {
		t.Fatalf("the API's answer came %q", rec.encoding)
	}
	t.Logf("ListAPIs: %d APIs, first %s (%s), best %s %s", len(apis), apis[0].API, apis[0].Slug, apis[0].Best.Provider, apis[0].Best.Plan)

	best, err := c.BestPlans(ctx, "email-finder", &BestPlansOptions{Limit: 3})
	if err != nil || len(best.Plans) != 3 || *best.Plans[0].Rank != 1 || best.Plans[0].Page == "" || len(best.Plans[0].Raw) < 100 {
		t.Fatalf("BestPlans: %+v %v", best, err)
	}
	t.Logf("BestPlans: %s, %d plans, first %s %s score %.1f, $%.2f per 1,000, %s", best.API, best.Total, best.Plans[0].Provider,
		best.Plans[0].Plan, *best.Plans[0].Score, *best.Plans[0].PerThousand, best.Plans[0].Page)

	found, err := c.SearchPlans(ctx, &SearchOptions{API: "email-finder", Query: "hunter", Sort: "price", Limit: 2})
	if err != nil || found.Total < 1 || len(found.Plans) < 1 || !strings.Contains(strings.ToLower(found.Plans[0].Provider+found.Plans[0].Plan), "hunter") {
		t.Fatalf("SearchPlans: %+v %v", found, err)
	}
	t.Logf("SearchPlans: %d found, first %s %s", found.Total, found.Plans[0].Provider, found.Plans[0].Plan)

	p, err := c.Provider(ctx, "bright-data", &ProviderOptions{Plans: "best"})
	if err != nil || p.Provider != "Bright Data" || len(p.APIs) < 5 || p.APIs[0].PlanCount < 1 || len(p.APIs[0].Plans) != 1 {
		t.Fatalf("Provider: %+v %v", p, err)
	}
	t.Logf("Provider: %s on %d APIs, first %s rank %v", p.Provider, len(p.APIs), p.APIs[0].API, deref(p.APIs[0].Rank))

	var e *Error
	if _, err := c.BestPlans(ctx, "no-such-api", nil); !errors.As(err, &e) || e.Status != 404 || !strings.Contains(string(e.Body), `"slugs"`) {
		t.Fatalf("unknown API: %#v", err)
	}
	t.Logf("unknown API: %d %s", e.Status, e.Message)
	if _, err := c.SearchPlans(ctx, &SearchOptions{Limit: 51}); !errors.As(err, &e) || e.Status != 400 {
		t.Fatalf("limit 51: %#v", err)
	}
	t.Logf("limit 51: %d %s", e.Status, e.Message)

	// The routes, through a chi app on 127.0.0.1.
	srv := httptest.NewServer(app(c))
	defer srv.Close()
	for _, tc := range []struct {
		path   string
		status int
		check  func(map[string]any, []any) bool
	}{
		{"/datacircle/apis", 200, func(_ map[string]any, a []any) bool { return len(a) == len(apis) }},
		{"/datacircle/apis/email-finder/best?limit=2", 200, func(o map[string]any, _ []any) bool {
			return len(o["plans"].([]any)) == 2 && o["slug"] == "email-finder"
		}},
		{"/datacircle/plans?query=bright+data&sort=price&limit=3", 200, func(o map[string]any, _ []any) bool {
			return len(o["plans"].([]any)) == 3
		}},
		{"/datacircle/providers/bright-data?plans=none", 200, func(o map[string]any, _ []any) bool {
			first := o["apis"].([]any)[0].(map[string]any)
			_, has := first["plans"]
			return o["slug"] == "bright-data" && !has
		}},
		{"/datacircle/apis/no-such-api/best", 404, func(o map[string]any, _ []any) bool {
			return o["error"] == "no API has the slug no-such-api" && len(o["slugs"].([]any)) == len(apis)
		}},
		{"/datacircle/plans?limit=0", 400, func(o map[string]any, _ []any) bool { return o["error"] != "" }},
		{"/own?slug=email-finder", 200, func(o map[string]any, _ []any) bool { return o["first"] == best.Plans[0].Provider }},
		{"/v1/grouped?q=hunter", 200, func(o map[string]any, _ []any) bool { return o["total"].(float64) >= 1 }},
		{"/datacircle/apis/email-finder/best?limit=1&x=1", 200, func(o map[string]any, _ []any) bool {
			return len(o["plans"].([]any)) == 1 && o["plans"].([]any)[0].(map[string]any)["rank"].(float64) == 1
		}},
	} {
		a := get(t, "GET", srv.URL+tc.path)
		var o map[string]any
		var arr []any
		if strings.HasPrefix(a.body, "[") {
			json.Unmarshal([]byte(a.body), &arr)
		} else {
			json.Unmarshal([]byte(a.body), &o)
		}
		if a.status != tc.status || !tc.check(o, arr) {
			t.Fatalf("%s: %d %.300s", tc.path, a.status, a.body)
		}
		t.Logf("GET %s: %d, %d bytes: %.120s", tc.path, a.status, len(a.body), a.body)
	}
}

// recorder notes how the API packed its last answer.
type recorder struct{ encoding string }

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		r.encoding = res.Header.Get("Content-Encoding")
	}
	return res, err
}

func deref(n *int) any {
	if n == nil {
		return nil
	}
	return *n
}
