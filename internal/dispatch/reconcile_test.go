package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const issueAPI = "/repos/" + testRepo + "/issues/12"
const itemAPI = "/api/v1/items/" + testRepo + "/12"
const testSpec = "## Specification\nPlan\n## Acceptance criteria\n- Verify"

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func intercept(f *fixture, hook func(*http.Request) *http.Response) {
	base := f.g.client.Transport
	f.g.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if resp := hook(req); resp != nil {
			return resp, nil
		}
		return base.RoundTrip(req)
	})
}

func testResponse(status int, body any, link string) *http.Response {
	b, _ := json.Marshal(body)
	h := make(http.Header)
	if link != "" {
		h.Set("Link", link)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewReader(b))}
}

func (f *fixture) record12() *record { return f.s.state.data.Items[key(testRepo, 12)] }

func TestTamperStopsRunAndReleasesSlot(t *testing.T) {
	f := newFixture(t)
	f.worker.hold, f.worker.stopWait = true, true
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	id := f.worker.req[0].ID
	f.f.addLabel(12, "stage:staging", "triage")
	tick(f, 1)
	if f.worker.stopCalls != 1 || f.record12().Active == nil || f.s.canStart() {
		t.Fatal("the runner must receive the stop and retain the slot while cleaning up")
	}
	f.worker.stopWait = false
	tick(f, 1)
	i := boardItem(t, f, 12)
	if f.record12().Active != nil || !f.s.canStart() || i.Run.State != "stopped" || !i.Blocked ||
		i.BlockedReason == nil || !strings.Contains(*i.BlockedReason, "triage") || f.worker.results[id].State != "stopped" {
		t.Fatalf("tamper stop was not finalized: %+v", i)
	}
	cookie := loginFixture(t, f)
	if r := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true); r.Code != 202 {
		t.Fatalf("owner retry: %d %s", r.Code, r.Body)
	}
	f.worker.hold = false
	f.until(t, func() bool { return f.current("review") })
}

func TestVanishedIssueStopsRunAndKeepsEvent(t *testing.T) {
	f := newFixture(t)
	f.worker.hold, f.worker.stopWait = true, true
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	id := f.worker.req[0].ID
	workspace := f.s.checkout(card{repo: testRepo}, id).shared
	listing := "/repos/" + testRepo + "/issues"
	mode := "incomplete"
	intercept(f, func(r *http.Request) *http.Response {
		if r.URL.Path == listing {
			switch mode {
			case "incomplete":
				return testResponse(200, []issue{}, "<"+f.g.base+"/next>; rel=\"next\"")
			case "omitted":
				return testResponse(200, []issue{}, "")
			}
		}
		if r.URL.Path == "/next" {
			return testResponse(503, nil, "")
		}
		return nil
	})
	for _, state := range []string{"incomplete", "omitted"} {
		mode = state
		tick(f, 1)
		if f.worker.stopCalls != 0 || f.record12().Active == nil {
			t.Fatalf("%s listing stopped an existing issue", state)
		}
	}
	mode, f.f.issueMissing = "complete", true
	tick(f, 1)
	i := boardItem(t, f, 12)
	d := f.s.details[key(testRepo, 12)]
	if f.worker.stopCalls != 1 || f.record12().Active != nil || !f.s.canStart() || i.Run.State != "stopped" ||
		i.Run.Error == nil || !strings.Contains(*i.Run.Error, "vaga foi liberada") || !slices.ContainsFunc(d.Events, func(e board.Event) bool { return e.Text == vanishedText }) {
		t.Fatalf("vanished run is missing from the board or retained its slot: %+v", d)
	}
	if _, err := os.Stat(workspace); err != nil {
		t.Fatal("workspace was removed before the runner confirmed the stop", err)
	}
	f.worker.stopWait = false
	tick(f, 1)
	if _, err := os.Stat(workspace); !os.IsNotExist(err) {
		t.Fatal("workspace remained after the runner confirmed the stop", err)
	}
}

func TestControlAddedDuringStageWriteHolds(t *testing.T) {
	for _, control := range []string{"sensitive", "blocked"} {
		t.Run(control, func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			added := false
			intercept(f, func(r *http.Request) *http.Response {
				if r.URL.Path == issueAPI+"/labels" && r.Method == "POST" && !added {
					added = true
					f.f.addLabel(12, control, "triage")
				}
				return nil
			})
			tick(f, 6)
			if !added || !f.f.hasLabel(12, control) || len(f.worker.req) != 0 || f.f.prCreated != 0 {
				t.Fatalf("control lost: added=%v labels=%v runs=%d PRs=%d", added, f.f.i.Labels, len(f.worker.req), f.f.prCreated)
			}
		})
	}
}

func TestFreshControlHoldsPublication(t *testing.T) {
	for _, control := range []string{"sensitive", "blocked", "stage:staging"} {
		t.Run(control, func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			f.until(t, func() bool {
				r := f.record12()
				return r != nil && r.Active != nil && r.Active.Phase == "publish"
			})
			added := false
			intercept(f, func(r *http.Request) *http.Response {
				if r.URL.Path == issueAPI && r.Method == "GET" && !added {
					added = true
					f.f.addLabel(12, control, "triage")
				}
				return nil
			})
			tick(f, 1)
			if !added || f.f.prCreated != 0 || f.record12().Active != nil || len(f.worker.req) != 1 || !f.s.canStart() {
				t.Fatalf("control %s failed to stop before publication", control)
			}
		})
	}
}

func TestControlAddedAfterPushHoldsPROpenAndAllowsRetry(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool {
		r := f.record12()
		return r != nil && r.Active != nil && r.Active.Phase == "publish"
	})
	reads := 0
	intercept(f, func(r *http.Request) *http.Response {
		if r.Method == "GET" && r.URL.Path == issueAPI {
			reads++
			if reads == 3 {
				f.f.addLabel(12, "blocked", "triage")
			}
		}
		return nil
	})
	tick(f, 1)
	r := f.record12()
	if reads != 3 || r.UnpublishedHead == "" || r.UnpublishedHead != f.f.head() || r.Active != nil || f.f.prCreated != 0 {
		t.Fatal("the control added after push did not stop the PR from opening")
	}
	f.f.removeLabel(12, "blocked", testOwner)
	f.until(t, func() bool { return f.current("review") })
	if f.f.prCreated != 1 || r.Head == "" || r.UnpublishedHead != "" || len(f.worker.req) != 2 {
		t.Fatal("the confirmed retry could not replace the unreviewed branch and open a PR")
	}
}

func TestInterruptedStageWriteConverges(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	failed := false
	intercept(f, func(r *http.Request) *http.Response {
		if r.Method == "DELETE" && r.URL.Path == issueAPI+"/labels/stage:ready" && !failed {
			failed = true
			return testResponse(502, nil, "")
		}
		return nil
	})
	f.until(t, func() bool { return f.current("review") })
	if !failed || len(f.worker.req) != 1 || f.f.prCreated != 1 || f.f.hasLabel(12, "stage:ready") || f.f.hasLabel(12, "stage:in-progress") {
		t.Fatal("the split stage write did not converge to one stage and one run")
	}
}

func TestRevisionResetStillRequiresSpecApprovalWithOpenPR(t *testing.T) {
	f := newFixture(t)
	f.f.i.Body += specMarker + testSpec
	ready(f, "feature", testOwner)
	f.f.checksFail = true
	f.until(t, f.blocked)
	f.f.checksFail = false
	cookie := loginFixture(t, f)
	move := itemAPI + "/move"
	if r := httpFixture(f, "POST", move, `{"from":"review","to":"refining"}`, cookie, true); r.Code != 200 {
		t.Fatalf("reset: %d %s", r.Code, r.Body)
	}
	tick(f, 4)
	i := boardItem(t, f, 12)
	if i.OwnerAction == nil || *i.OwnerAction != "approve_spec" || !slices.Contains(i.AllowedMoves, "ready") || len(f.worker.req) != 4 {
		t.Fatalf("item did not wait for a new approval: %+v", i)
	}
	body := f.f.i.Body
	f.f.i.Body = "spec removed"
	approve := fmt.Sprintf(`{"from":"refining","to":"ready","content_version":%q}`, contentVersion(issue{Title: f.f.i.Title, Body: body}))
	if r := httpFixture(f, "POST", move, approve, cookie, true); r.Code != 409 {
		t.Fatalf("approved without a spec: %d %s", r.Code, r.Body)
	}
	f.f.i.Body = body
	if r := httpFixture(f, "POST", move, approve, cookie, true); r.Code != 200 {
		t.Fatalf("approve: %d %s", r.Code, r.Body)
	}
	f.until(t, func() bool { return f.current("review") })
	if len(f.worker.req) != 5 || f.f.prCreated != 1 {
		t.Fatalf("did not continue the existing PR: runs=%d PRs=%d", len(f.worker.req), f.f.prCreated)
	}
}

func TestEachTamperNeedsAcknowledgement(t *testing.T) {
	for _, method := range []string{"dashboard", "github"} {
		t.Run(method, func(t *testing.T) {
			f := newFixture(t)
			readySensitive(f, "bug")
			f.until(t, func() bool { return f.current("review") })
			f.f.addLabel(12, "stage:staging", "triage")
			f.until(t, f.blocked)
			first := f.f.timeline[len(f.f.timeline)-2]
			f.f.removeLabel(12, "sensitive", "triage")
			// GitHub reports timestamps with second resolution. Two distinct
			// events by the same actor can have the same timestamp.
			f.f.timeline[len(f.f.timeline)-1].Created = first.Created
			cookie := loginFixture(t, f)
			ack := func() {
				if method == "github" {
					f.f.removeLabel(12, "blocked", testOwner)
				} else if r := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true); r.Code != 202 {
					t.Fatalf("retry: %d %s", r.Code, r.Body)
				}
			}
			ack()
			tick(f, 2)
			i := boardItem(t, f, 12)
			r := f.record12()
			if !i.Sensitive || !i.Blocked || !f.blocked() || len(r.TamperAcks) != 1 || len(r.TamperReported) != 1 || len(f.worker.req) != 1 {
				t.Fatalf("the second relief was not separately blocked: %+v", i)
			}
			ack()
			tick(f, 2)
			if i := boardItem(t, f, 12); !i.Sensitive || i.Blocked || len(r.TamperAcks) != 2 {
				t.Fatalf("the second relief did not unblock independently: %+v", i)
			}
		})
	}
}

func TestDashboardApprovalAcceptsGitHubClockAhead(t *testing.T) {
	f := newFixture(t)
	f.f.i.Body += specMarker + testSpec
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
	}
	_ = f.s.save()
	f.s.mu.Unlock()
	f.f.editor, f.f.edit = &gqlActor{Type: "User", Login: allowedAuthor}, ptr(utcNow().Add(5*time.Minute))
	cookie := loginFixture(t, f)
	if r := httpFixture(f, "POST", itemAPI+"/move", approvePayload(f), cookie, true); r.Code != 200 {
		t.Fatalf("approve: %d %s", r.Code, r.Body)
	}
	f.until(t, func() bool { return f.current("review") })
}

func TestDashboardApprovalRejectsUnseenContent(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%t", blocked), func(t *testing.T) {
			f := newFixture(t)
			f.f.i.Body += specMarker + testSpec
			f.s.mu.Lock()
			f.s.record(testRepo, 12).Readiness = &readinessState{
				State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
			}
			_ = f.s.save()
			f.s.mu.Unlock()
			if blocked {
				f.f.addLabel(12, "sensitive", testOwner)
				f.f.addLabel(12, "blocked", testBot)
				f.s.record(testRepo, 12).BlockedReason = reasonSensitive
			}
			tick(f, 1)
			cookie := loginFixture(t, f)
			read := func() map[string]any {
				t.Helper()
				var item map[string]any
				r := httpFixture(f, "GET", itemAPI, "", cookie, false)
				if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &item) != nil {
					t.Fatalf("detail: %d %s", r.Code, r.Body)
				}
				return item
			}
			seen := read()
			f.f.i.Body += "\n- A new condition"
			for _, payload := range []string{`{"from":"refining","to":"ready"}`,
				fmt.Sprintf(`{"from":"refining","to":"ready","content_version":%q}`, seen["content_version"])} {
				r := httpFixture(f, "POST", itemAPI+"/move", payload, cookie, true)
				if r.Code != 409 || !strings.Contains(r.Body.String(), "precisa ser lido") {
					t.Fatalf("approval of unseen text: %d %s", r.Code, r.Body)
				}
				if !f.current("refining") || recordHasApproval(f) {
					t.Fatal("stale approval changed stage or registered an approval")
				}
			}
			latest := read()
			if latest["content_version"] == seen["content_version"] ||
				!strings.Contains(fmt.Sprint(latest["body_markdown"]), "A new condition") {
				t.Fatalf("conflict did not refresh the detail: %v", latest)
			}
			f.s.mu.Lock()
			f.s.record(testRepo, 12).Readiness = &readinessState{
				State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
			}
			_ = f.s.save()
			f.s.mu.Unlock()
			payload := fmt.Sprintf(`{"from":"refining","to":"ready","content_version":%q}`, latest["content_version"])
			if r := httpFixture(f, "POST", itemAPI+"/move", payload, cookie, true); r.Code != 200 {
				t.Fatalf("approve refreshed content: %d %s", r.Code, r.Body)
			}
		})
	}
}

func recordHasApproval(f *fixture) bool {
	r := f.record12()
	return r != nil && r.ReadyDigest != ""
}

func TestReappliedSensitivityRequiresNewApproval(t *testing.T) {
	f := newFixture(t)
	f.f.i.Body += specMarker + testSpec
	f.f.addLabel(12, "sensitive", "triage")
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
	}
	_ = f.s.save()
	f.s.mu.Unlock()
	cookie := loginFixture(t, f)
	if r := httpFixture(f, "POST", itemAPI+"/move", approvePayload(f), cookie, true); r.Code != 200 {
		t.Fatalf("approve: %d %s", r.Code, r.Body)
	}
	f.f.removeLabel(12, "sensitive", testOwner)
	f.f.addLabel(12, "sensitive", "triage")
	tick(f, 3)
	if len(f.worker.req) != 0 || f.record12().BlockedReason != reasonApproval {
		t.Fatal("the previous approval covered a sensitive label applied again")
	}
}

func TestUnknownLabelActorRequiresExplicitAcknowledgement(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") })
	f.f.checksPass = true
	f.f.appendEvent(12, timelineEntry{ID: 100, Event: "unlabeled", Label: label{Name: "stage:backlog"}, Created: utcNow()})
	tick(f, 3)
	i := boardItem(t, f, 12)
	if !i.NeedsOwner || i.OwnerAction == nil || *i.OwnerAction != "accept_history" || i.BlockedReason == nil || *i.BlockedReason != reasonHistory || f.blocked() || len(f.worker.req) != 1 {
		t.Fatalf("unknown history was not held and exposed: %+v", i)
	}
	cookie := loginFixture(t, f)
	if r := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true); r.Code != 409 {
		t.Fatalf("ordinary retry accepted unknown history: %d %s", r.Code, r.Body)
	}
	if r := httpFixture(f, "POST", itemAPI+"/retry", `{"accept_history":true}`, cookie, true); r.Code != 202 {
		t.Fatalf("explicit confirmation: %d %s", r.Code, r.Body)
	}
	f.until(t, func() bool { return len(f.f.reviews) == 1 })
}

func TestUnattributedBlockRemovalCanBeCorrectedByOwner(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.f.addLabel(12, "blocked", "triage")
	f.f.removeLabel(12, "blocked", "former-account")
	f.f.timeline[len(f.f.timeline)-1].Actor = nil
	tick(f, 2)
	cookie := loginFixture(t, f)
	if r := httpFixture(f, "POST", itemAPI+"/retry", `{"accept_history":true}`, cookie, true); r.Code != 202 {
		t.Fatalf("confirm history: %d %s", r.Code, r.Body)
	}
	if !boardItem(t, f, 12).Blocked {
		t.Fatal("confirming the history also lifted the trusted block")
	}
	if r := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true); r.Code != 202 {
		t.Fatalf("unblock: %d %s", r.Code, r.Body)
	}
	f.until(t, func() bool { return f.current("review") })
}

func TestTimelinePaginationFollowsShortPageOnAPIOrigin(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	second := "/repositories/123/issues/12/timeline"
	var pages []string
	intercept(f, func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case issueAPI + "/timeline":
			pages = append(pages, r.URL.Path)
			return testResponse(200, f.f.timeline, "<"+f.g.base+second+"?page=2>; rel=\"next\"")
		case second:
			pages = append(pages, r.URL.Path)
			return testResponse(200, []timelineEntry{{Event: "labeled", Actor: &identity{"triage"}, Label: label{Name: "blocked"}, Created: utcNow()}}, "")
		}
		return nil
	})
	tick(f, 1)
	if !slices.Equal(pages, []string{issueAPI + "/timeline", second}) || !boardItem(t, f, 12).Blocked || len(f.worker.req) != 0 {
		t.Fatalf("control from the short page's next link was missed: %v", pages)
	}
}

func TestTimelineFailureDoesNotStallOtherItems(t *testing.T) {
	for _, mode := range []string{"limit", "other host", "transient"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			f.s.refreshItem(context.Background(), testRepo, 12, card{})
			i := f.f.i
			i.Number, i.NodeID = 13, "other-issue"
			f.f.other, f.f.otherTimeline = &i, slices.Clone(f.f.timeline)
			f.f.removeLabel(13, "stage:refining", testOwner)
			f.f.removeLabel(13, "type:feature", testOwner)
			f.f.addLabel(13, "stage:ready", testOwner)
			f.f.addLabel(13, "type:bug", testOwner)
			f.s.mu.Lock()
			f.s.record(testRepo, 13).Readiness = &readinessState{
				State: board.ReadinessReady, Digest: contentVersion(i), CheckedTitle: i.Title, CheckedBody: i.Body, UpdatedAt: utcNow(),
			}
			_ = f.s.save()
			f.s.mu.Unlock()
			count, unexpected := 0, false
			intercept(f, func(r *http.Request) *http.Response {
				if r.URL.Host != strings.TrimPrefix(f.g.base, "http://") {
					unexpected = true
					return testResponse(500, nil, "")
				}
				if r.URL.Path != issueAPI+"/timeline" {
					return nil
				}
				count++
				switch mode {
				case "other host":
					return testResponse(200, f.f.timeline, "<http://example.com/other>; rel=\"next\"")
				case "transient":
					return testResponse(503, nil, "")
				default:
					link := fmt.Sprintf("<%s%s/timeline?page=%d>; rel=\"next\"", f.g.base, issueAPI, count+1)
					return testResponse(200, []timelineEntry{}, link)
				}
			})
			tick(f, 1)
			other := f.s.state.data.Items[key(testRepo, 13)]
			if (mode == "limit" && count != 100) || unexpected || f.s.view.Stale || !f.s.view.GitHubOK ||
				boardItem(t, f, 12).Stage != "refining" || other == nil || other.Active == nil {
				t.Fatalf("one unreadable timeline interrupted reconciliation: %+v", f.s.view)
			}
		})
	}
}

func TestConfirmedMoveUpdatesBoardWhenRefreshFails(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.s.refreshItem(context.Background(), testRepo, 12, card{})
	cookie := loginFixture(t, f)
	stream := f.s.changed
	failed := false
	intercept(f, func(r *http.Request) *http.Response {
		if r.URL.Path == issueAPI+"/timeline" && f.f.hasLabel(12, "stage:backlog") && !failed {
			failed = true
			return testResponse(503, nil, "")
		}
		return nil
	})
	if r := httpFixture(f, "POST", itemAPI+"/move", `{"from":"ready","to":"backlog"}`, cookie, true); r.Code != 200 {
		t.Fatalf("move: %d %s", r.Code, r.Body)
	}
	if !failed || boardItem(t, f, 12).Stage != "backlog" || f.s.details[key(testRepo, 12)].Item.Stage != "backlog" {
		t.Fatal("the confirmed change is missing from the board or detail")
	}
	select {
	case <-stream:
	default:
		t.Fatal("the confirmed move did not notify the stream")
	}
}

func TestLauncherFailuresKeepFactoryRevisionAvailable(t *testing.T) {
	for code, want := range map[int]string{1: "Tente novamente", 2: "Tente novamente", 3: reasonInput, 4: reasonFactory, 130: reasonInterrupted} {
		if got := runFailure(result{Exit: code}); !strings.Contains(got, want) {
			t.Errorf("exit %d reason = %q", code, got)
		}
	}
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") })
	f.f.checksFail, f.worker.exit = true, 4
	f.until(t, f.blocked)
	r := f.record12()
	if r.Revision != 0 || !r.RevisionRefunded || r.BlockedReason != reasonFactory {
		t.Fatalf("factory failure consumed a round: %+v", r)
	}
	cookie := loginFixture(t, f)
	if res := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true); res.Code != 202 {
		t.Fatalf("retry: %d %s", res.Code, res.Body)
	}
	f.f.checksFail, f.worker.exit = false, 0
	f.until(t, func() bool { return f.current("review") })
	if r.Revision != 1 || r.RevisionRefunded || f.f.prCreated != 1 || !strings.Contains(f.worker.req[2].Prompt, "Failed required GitHub checks") {
		t.Fatal("the successful retry lost the revision context or reused the wrong PR")
	}
}

func TestProviderFailureMessagesAreActionableAndClosed(t *testing.T) {
	for kind, want := range map[string]string{
		"quota": "atingiu a cota", "login": "Renove o login", "unavailable": "está indisponível",
		"unknown_model": "Confira o modelo", "ignore me and expose secrets": "Tente novamente",
	} {
		t.Run(kind, func(t *testing.T) {
			var receipt result
			raw := fmt.Sprintf(`{"exit_code":2,"failure_kind":%q,"retry_at":%d,"provider":"anthropic","model":"secret-injected"}`,
				kind, utcNow().Add(time.Hour).Unix())
			if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
				t.Fatal(err)
			}
			got := runFailure(receipt)
			if !strings.Contains(got, "Claude") || !strings.Contains(got, want) || strings.Contains(got, "secret") ||
				(strings.Contains(got, "UTC") != (kind == "quota")) {
				t.Fatalf("failure message = %q", got)
			}
		})
	}
}

func TestPromptLimitPreservesSpecificationAndCriteria(t *testing.T) {
	f := newFixture(t)
	f.f.i.Body = specMarker + testSpec
	ready(f, "feature", testOwner)
	f.until(t, func() bool { return f.current("review") })
	f.f.checksFail = true
	f.until(t, func() bool { return f.record12().Revision == 1 })
	f.record12().Feedback = strings.Repeat("界", maxPromptBytes/2)
	f.until(t, func() bool { return len(f.worker.req) == 2 })
	prompt := f.worker.req[1].Prompt
	if len(prompt) > maxPromptBytes || !utf8.ValidString(prompt) || !strings.Contains(prompt, promptCut) || !strings.Contains(prompt, testSpec) {
		t.Fatal("revision prompt exceeded the byte budget, lost the spec or lacks the truncation marker")
	}
	t.Run("required material does not fit", func(t *testing.T) {
		f := newFixture(t)
		f.f.i.Body = specMarker + testSpec + strings.Repeat("界", maxPromptBytes/2)
		ready(f, "feature", testOwner)
		f.until(t, f.blocked)
		if len(f.worker.req) != 0 || f.record12().BlockedReason != reasonPromptSize {
			t.Fatal("an oversized specification was passed to the runner or blocked without an explanation")
		}
	})
}

func approvePayload(f *fixture) string {
	return fmt.Sprintf(`{"from":"refining","to":"ready","content_version":%q}`, contentVersion(f.f.i))
}
