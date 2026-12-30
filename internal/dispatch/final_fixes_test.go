package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRunner503WaitsWithoutFailingOrSpendingRevision(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.current("in-progress") })
	rec := f.record12()
	if rec.Active == nil {
		// Advance once more to create the queued run record.
		tick(f, 1)
		rec = f.record12()
	}
	rec.Revision = 1
	rec.RevisionHead = "rev-head"
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}
	// Refuse POST /runs with 503 like the runner does while startup cleanup is pending.
	base := f.s.runner.client.Transport
	refuse := true
	f.s.runner = runner{&http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if refuse && r.Method == "POST" && r.URL.Path == "/runs" {
			return testResponse(503, map[string]any{}, ""), nil
		}
		return base.RoundTrip(r)
	})}}
	tick(f, 3)
	rec = f.record12()
	if rec.Active == nil || rec.Active.Phase != "submit" {
		t.Fatalf("expected active execution to stay waiting in submit, got %+v", rec.Active)
	}
	if got := rec.Runs[len(rec.Runs)-1].State; got != "queued" {
		t.Fatalf("expected run state to stay queued, got %q", got)
	}
	if rec.Revision != 1 {
		t.Fatalf("expected revision round to stay 1, got %d", rec.Revision)
	}
	if f.blocked() {
		t.Fatal("issue must not be blocked while runner is temporarily refusing new runs")
	}
	refuse = false
	f.until(t, func() bool { return f.current("review") })
	if got := f.record12().Revision; got != 1 {
		t.Fatalf("expected revision round to remain 1 after runner recovered, got %d", got)
	}
}

func TestRetryAcceptsEmptyUnknownLengthBody(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.exit = 2
	f.until(t, func() bool {
		rec := f.record12()
		return rec != nil && len(rec.Runs) > 0 && rec.Runs[len(rec.Runs)-1].State == "failed"
	})
	cookie := loginFixture(t, f)
	send := func(body io.Reader, contentLength int64) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", itemAPI+"/retry", body)
		r.ContentLength = contentLength
		r.Host = "factory.example.com"
		r.Header.Set("Origin", f.cfg.Origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(w, r)
		return w
	}

	if res := send(strings.NewReader(""), -1); res.Code != 202 {
		t.Fatalf("empty chunked retry: got %d %s, want 202", res.Code, res.Body)
	}
	if res := send(strings.NewReader("  \n\t "), -1); res.Code != 202 {
		t.Fatalf("whitespace chunked retry: got %d %s, want 202", res.Code, res.Body)
	}
	if res := send(strings.NewReader(`{"unknown":true}`), -1); res.Code != 400 {
		t.Fatalf("unknown field retry: got %d %s, want 400", res.Code, res.Body)
	}
	oversized := `{"pad":"` + strings.Repeat("a", 64<<10) + `"}`
	if res := send(bytes.NewBufferString(oversized), -1); res.Code != 400 {
		t.Fatalf("oversized retry: got %d %s, want 400", res.Code, res.Body)
	}
}

func TestBodyEditPaginatesAndRefusesAboveTenPages(t *testing.T) {
	makeEdits := func(n int) []map[string]any {
		out := make([]map[string]any, n)
		for i := range out {
			out[i] = map[string]any{"editor": map[string]string{"__typename": "User", "login": testOwner}}
		}
		return out
	}
	servePages := func(t *testing.T, total int) (*fixture, *int) {
		t.Helper()
		f := newFixture(t)
		editedAt := utcNow().Add(-time.Minute)
		f.f.edit = &editedAt
		f.f.editor = &gqlActor{Type: "User", Login: testOwner}
		calls := 0
		intercept(f, func(r *http.Request) *http.Response {
			if r.URL.Path != "/graphql" {
				return nil
			}
			calls++
			var req struct {
				Variables struct {
					ID    string `json:"id"`
					After string `json:"after"`
				} `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			offset := 0
			if req.Variables.After != "" {
				_, _ = fmt.Sscanf(req.Variables.After, "cursor-%d", &offset)
			}
			count := min(100, total-offset)
			if count < 0 {
				count = 0
			}
			hasNext := offset+count < total
			endCursor := ""
			if hasNext {
				endCursor = fmt.Sprintf("cursor-%d", offset+count)
			}
			return testResponse(200, map[string]any{
				"data": map[string]any{
					"node": map[string]any{
						"title":        f.f.i.Title,
						"body":         f.f.i.Body,
						"editor":       f.f.editor,
						"lastEditedAt": f.f.edit,
						"userContentEdits": map[string]any{
							"totalCount": total,
							"pageInfo":   map[string]any{"hasNextPage": hasNext, "endCursor": endCursor},
							"nodes":      makeEdits(count),
						},
					},
				},
			}, "")
		})
		return f, &calls
	}

	t.Run("two pages accepted", func(t *testing.T) {
		f, calls := servePages(t, 150)
		trusted := func(a gqlActor) bool { return a.Login == testOwner }
		got, err := f.g.bodyEdit(context.Background(), testRepo, f.f.i, trusted)
		if err != nil || got == nil {
			t.Fatalf("expected 150 edits across 2 pages to succeed, got edited=%v err=%v", got, err)
		}
		if *calls != 2 {
			t.Fatalf("expected 2 GraphQL calls, got %d", *calls)
		}
	})

	t.Run("ten pages accepted", func(t *testing.T) {
		f, calls := servePages(t, 1000)
		trusted := func(a gqlActor) bool { return a.Login == testOwner }
		got, err := f.g.bodyEdit(context.Background(), testRepo, f.f.i, trusted)
		if err != nil || got == nil {
			t.Fatalf("expected 1000 edits across 10 pages to succeed, got edited=%v err=%v", got, err)
		}
		if *calls != 10 {
			t.Fatalf("expected 10 GraphQL calls, got %d", *calls)
		}
	})

	t.Run("eleven pages refused with owner-facing reason", func(t *testing.T) {
		f, _ := servePages(t, 1001)
		trusted := func(a gqlActor) bool { return a.Login == testOwner }
		_, err := f.g.bodyEdit(context.Background(), testRepo, f.f.i, trusted)
		if !errors.Is(err, errUntrusted) {
			t.Fatalf("expected errUntrusted for >10 pages, got %v", err)
		}
		if !errors.Is(err, errTooManyEdits) {
			t.Fatalf("expected errTooManyEdits for >10 pages, got %v", err)
		}
		tick(f, 2)
		rec := f.record12()
		if rec == nil || !strings.Contains(rec.BlockedReason, "10 páginas") {
			t.Fatalf("expected blocked reason explaining the 10-page limit, got %+v", rec)
		}
	})
}
