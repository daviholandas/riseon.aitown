package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func TestReviewOnGitHubHasNoSecret(t *testing.T) {
	// The Reviewer runs beside its own login, so its text is filtered before it leaves the factory.
	access, refresh := "ya"+"29."+strings.Repeat("aB3-", 12), "1/"+"/0"+strings.Repeat("xY_9", 12)
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.f.checksPass, f.worker.reviewApproves = true, true
	f.worker.reviewSummary = "Looks good. " + access + " and " + refresh
	f.until(t, func() bool { return f.current("pull-request") })
	if len(f.f.reviews) != 1 {
		t.Fatalf("reviews = %d", len(f.f.reviews))
	}
	body := f.f.reviews[0].Body
	if strings.Contains(body, access[5:]) || strings.Contains(body, refresh[4:]) || !strings.Contains(body, "Looks good. [REDACTED] and [REDACTED]") {
		t.Fatalf("review published as %q", body)
	}
}

func TestDraftPullRequestLifecycleAndFallback(t *testing.T) {
	t.Run("opens draft, promotes after CI and approval, reverts to draft on rejection or failing CI", func(t *testing.T) {
		f := newFixture(t)
		ready(f, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		if !f.f.prDraft || !slices.Equal(f.f.prCreateDrafts, []bool{true}) {
			t.Fatalf("expected PR to open as draft: draft=%v createDrafts=%v", f.f.prDraft, f.f.prCreateDrafts)
		}

		f.f.checksPass = true
		f.worker.reviewApproves = true
		f.until(t, func() bool { return f.current("pull-request") })
		if f.f.prDraft || !slices.Equal(f.f.prDraftMutations, []string{"ready"}) {
			t.Fatalf("expected PR to leave draft on promotion: draft=%v mutations=%v", f.f.prDraft, f.f.prDraftMutations)
		}

		// Failing CI in pull-request converts back to draft and moves to in-progress.
		f.f.checksPass = false
		f.f.checksFail = true
		f.until(t, func() bool { return f.current("in-progress") })
		if !f.f.prDraft || !slices.Equal(f.f.prDraftMutations, []string{"ready", "draft"}) {
			t.Fatalf("expected PR to revert to draft on failing CI: draft=%v mutations=%v", f.f.prDraft, f.f.prDraftMutations)
		}

		// Next push returns to review, CI passes, Reviewer approves -> ready again.
		f.f.checksFail = false
		f.until(t, func() bool { return f.current("review") })
		if !f.f.prDraft {
			t.Fatal("expected PR to remain draft during second review")
		}
		f.f.checksPass = true
		f.until(t, func() bool { return f.current("pull-request") })
		if f.f.prDraft || !slices.Equal(f.f.prDraftMutations, []string{"ready", "draft", "ready"}) {
			t.Fatalf("expected PR to become ready again: draft=%v mutations=%v", f.f.prDraft, f.f.prDraftMutations)
		}

		// Owner requesting changes in pull-request converts back to draft and returns to in-progress.
		f.f.reviews = append(f.f.reviews, ghReview{
			ID:     int64(len(f.f.reviews) + 1),
			Commit: f.f.head(),
			State:  "CHANGES_REQUESTED",
			Body:   "Please adjust edge case",
			User:   identity{testOwner},
		})
		f.until(t, func() bool { return f.current("in-progress") })
		if !f.f.prDraft || !slices.Equal(f.f.prDraftMutations, []string{"ready", "draft", "ready", "draft"}) {
			t.Fatalf("expected PR to revert to draft on owner rejection: draft=%v mutations=%v", f.f.prDraft, f.f.prDraftMutations)
		}
	})

	t.Run("draft unsupported 422 falls back to normal PR and keeps same stages", func(t *testing.T) {
		f := newFixture(t)
		f.f.draftUnsupported = true
		ready(f, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		if f.f.prDraft || f.f.prCreated != 1 || !slices.Equal(f.f.prCreateDrafts, []bool{true, false}) {
			t.Fatalf("expected fallback to non-draft PR: draft=%v created=%d drafts=%v",
				f.f.prDraft, f.f.prCreated, f.f.prCreateDrafts)
		}
		if !f.record12().DraftUnsupported {
			t.Fatal("expected DraftUnsupported to be persisted")
		}

		f.f.checksPass = true
		f.worker.reviewApproves = true
		f.until(t, func() bool { return f.current("pull-request") })
		if len(f.f.prDraftMutations) != 0 {
			t.Fatalf("expected no draft GraphQL mutations when repo does not support drafts, got %v", f.f.prDraftMutations)
		}

		f.f.checksPass = false
		f.f.checksFail = true
		f.until(t, func() bool { return f.current("in-progress") })
		if len(f.f.prDraftMutations) != 0 {
			t.Fatalf("expected no convertPullRequestToDraft when DraftUnsupported is true, got %v", f.f.prDraftMutations)
		}
	})

	t.Run("other 422 error does not retry without draft", func(t *testing.T) {
		f := newFixture(t)
		intercept(f, func(r *http.Request) *http.Response {
			if r.Method == "POST" && r.URL.Path == "/repos/"+testRepo+"/pulls" {
				f.f.prCreateDrafts = append(f.f.prCreateDrafts, true)
				return testResponse(422, map[string]any{
					"message": "Validation Failed",
					"errors":  []map[string]any{{"message": "A pull request already exists for octo-org:factory/12."}},
				}, "")
			}
			return nil
		})
		ready(f, "bug", testOwner)
		tick(f, 5)
		if len(f.f.prCreateDrafts) != 1 || f.f.prCreated != 0 {
			t.Fatalf("non-draft 422 must not retry without draft: attempts=%v created=%d", f.f.prCreateDrafts, f.f.prCreated)
		}
	})

	t.Run("422 with mixed draft and other error does not retry without draft", func(t *testing.T) {
		f := newFixture(t)
		intercept(f, func(r *http.Request) *http.Response {
			if r.Method == "POST" && r.URL.Path == "/repos/"+testRepo+"/pulls" {
				f.f.prCreateDrafts = append(f.f.prCreateDrafts, true)
				return testResponse(422, map[string]any{
					"message": "Validation Failed",
					"errors": []map[string]any{
						{"message": "Draft pull requests are not supported on your current plan."},
						{"message": "No commits between main and factory/12."},
					},
				}, "")
			}
			return nil
		})
		ready(f, "bug", testOwner)
		tick(f, 5)
		if len(f.f.prCreateDrafts) != 1 || f.f.prCreated != 0 {
			t.Fatalf("mixed 422 must not retry without draft: attempts=%v created=%d", f.f.prCreateDrafts, f.f.prCreated)
		}
	})
}

func TestPullRequestIdempotentRecoveryAndLegacyReview(t *testing.T) {
	t.Run("crash between markPullRequestReadyForReview and label move recovers cleanly", func(t *testing.T) {
		f := newFixture(t)
		ready(f, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		f.f.checksPass = true
		f.worker.reviewApproves = true
		failLabelOnce := true
		intercept(f, func(r *http.Request) *http.Response {
			if failLabelOnce && r.Method == "POST" && r.URL.Path == issueAPI+"/labels" {
				failLabelOnce = false
				return testResponse(502, nil, "")
			}
			return nil
		})
		f.until(t, func() bool { return !f.f.prDraft })
		if failLabelOnce || !f.current("review") || !slices.Equal(f.f.prDraftMutations, []string{"ready"}) {
			t.Fatalf("expected PR ready while label move failed: draft=%v labels=%v mutations=%v",
				f.f.prDraft, f.f.i.Labels, f.f.prDraftMutations)
		}
		f.until(t, func() bool { return f.current("pull-request") })
		if !slices.Equal(f.f.prDraftMutations, []string{"ready"}) {
			t.Fatalf("expected no duplicate ready mutation on recovery, got %v", f.f.prDraftMutations)
		}
	})

	t.Run("crash between convertPullRequestToDraft and label move recovers cleanly", func(t *testing.T) {
		f := newFixture(t)
		ready(f, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		f.f.checksPass = true
		f.worker.reviewApproves = true
		f.until(t, func() bool { return f.current("pull-request") })

		f.f.checksPass = false
		f.f.checksFail = true
		failLabelOnce := true
		intercept(f, func(r *http.Request) *http.Response {
			if failLabelOnce && r.Method == "POST" && r.URL.Path == issueAPI+"/labels" {
				failLabelOnce = false
				return testResponse(502, nil, "")
			}
			return nil
		})
		tick(f, 1)
		if failLabelOnce || !f.f.prDraft || !f.current("pull-request") || f.record12().Revision != 1 {
			t.Fatalf("expected draft set while label move failed: draft=%v labels=%v rev=%d",
				f.f.prDraft, f.f.i.Labels, f.record12().Revision)
		}
		f.until(t, func() bool { return f.current("in-progress") })
		if f.record12().Revision != 1 || !slices.Equal(f.f.prDraftMutations, []string{"ready", "draft"}) {
			t.Fatalf("expected idempotent revert without double revision or mutation: rev=%d mutations=%v",
				f.record12().Revision, f.f.prDraftMutations)
		}
	})

	t.Run("existing item in review with non-draft PR keeps working", func(t *testing.T) {
		f := newFixture(t)
		ready(f, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		f.f.prDraft = false
		f.f.checksPass = true
		f.worker.reviewApproves = true
		f.until(t, func() bool { return f.current("pull-request") })
		if len(f.f.prDraftMutations) != 0 {
			t.Fatalf("expected already-ready legacy PR to skip markPullRequestReadyForReview, got %v", f.f.prDraftMutations)
		}
	})

	t.Run("GraphQL mutation error re-checks REST state for idempotency", func(t *testing.T) {
		f := newFixture(t)
		ready(f, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		f.f.checksPass = true
		f.worker.reviewApproves = true
		mutationErrored := false
		intercept(f, func(r *http.Request) *http.Response {
			if r.URL.Path == "/graphql" && f.f.prDraft && f.record12().ReviewedHead == f.f.head() && !mutationErrored {
				mutationErrored = true
				// Simulate concurrent ready transition on GitHub causing a GraphQL error.
				f.f.prDraft = false
				return testResponse(200, map[string]any{
					"errors": []map[string]any{{"message": "Pull request is already ready for review"}},
				}, "")
			}
			return nil
		})
		f.until(t, func() bool { return f.current("pull-request") })
		if !mutationErrored || f.blocked() {
			t.Fatalf("expected mutation error re-check to succeed without blocking: errored=%v blocked=%v", mutationErrored, f.blocked())
		}
	})
}

func TestNewHeadAfterApprovalInvalidatesAndReturnsToReview(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") })
	f.f.checksPass = true
	f.worker.reviewApproves = true
	f.until(t, func() bool { return f.current("pull-request") })
	oldHead := f.f.head()

	// Advance the PR head (and record Head) to a new commit without a review on it.
	work := t.TempDir()
	testGit(t, work, "clone", f.f.dir, "repo")
	repoDir := work + "/repo"
	testGit(t, repoDir, "checkout", "factory/12")
	writeTest(t, repoDir, "README.md", "new head after approval\n")
	testGit(t, repoDir, "add", "README.md")
	testGit(t, repoDir, "commit", "-m", "Follow-up commit")
	testGit(t, repoDir, "push", "origin", "factory/12")
	newHead := f.f.head()
	if newHead == oldHead {
		t.Fatal("expected new head SHA")
	}
	rec := f.record12()
	rec.Head = newHead
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}

	f.until(t, func() bool { return f.current("review") })
	if !f.f.prDraft {
		t.Fatal("expected PR to return to draft when approval is invalidated by a new head")
	}
	if rec.ReviewedHead != "" || rec.Review != "" {
		t.Fatalf("expected stale approval to be cleared: reviewedHead=%q review=%q", rec.ReviewedHead, rec.Review)
	}
	if !slices.Equal(f.f.prDraftMutations, []string{"ready", "draft"}) {
		t.Fatalf("expected ready -> draft mutations, got %v", f.f.prDraftMutations)
	}

	// Checks pass on the new head -> Reviewer runs again and promotes back to pull-request.
	f.until(t, func() bool { return f.current("pull-request") })
	if rec.ReviewedHead != newHead || rec.Review != "approved" || f.f.prDraft {
		t.Fatalf("expected re-review and promotion on new head: reviewedHead=%q review=%q draft=%v",
			rec.ReviewedHead, rec.Review, f.f.prDraft)
	}
}

func TestMergeDuringActiveReviewStopsAndDoesNotBlock(t *testing.T) {
	t.Run("stops running review and moves to staging without blocking", func(t *testing.T) {
		f := newFixture(t)
		ready(f, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		f.f.checksPass = true
		f.worker.hold = true
		f.worker.stopWait = true
		f.until(t, func() bool { return len(f.worker.req) == 2 })

		// Owner merges while Reviewer is still running.
		f.f.prMerged = true
		tick(f, 1)
		if f.worker.stopCalls != 1 {
			t.Fatalf("expected runner stop to be requested, got %d", f.worker.stopCalls)
		}
		if !f.current("staging") || f.blocked() {
			t.Fatalf("expected staging without block immediately on merge: labels=%v", f.f.i.Labels)
		}

		// Runner confirms stop.
		f.worker.stopWait = false
		tick(f, 2)
		rec := f.record12()
		if rec.Active != nil || rec.BlockPending || rec.BlockedReason != "" || f.blocked() {
			t.Fatalf("expected stopped run without block: active=%v blockPending=%v reason=%q labels=%v",
				rec.Active, rec.BlockPending, rec.BlockedReason, f.f.i.Labels)
		}
		last := rec.Runs[len(rec.Runs)-1]
		if last.Role != "reviewer" || last.State != "stopped" || last.Error == nil || *last.Error != reasonMergedReview {
			t.Fatalf("unexpected stopped review run: %+v", last)
		}
		if rec.PullMergedAt == nil {
			t.Fatal("merge time not recorded")
		}
		d := f.s.details[key(testRepo, 12)]
		if m := taskMetrics(*d.Facts, utcNow()); m.MergedAt == nil || m.LeadTimeHours == nil || m.Runs != 2 || m.Corrections.Total != 0 {
			t.Fatalf("metrics of the merged task: %+v", m)
		}
	})

	t.Run("merged item previously blocked by run, review, CI or limit reason is unblocked", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			reason string
			state  string
		}{
			{"failed run", "O Hermes não concluiu a execução com Z.AI. Tente novamente e, se persistir, peça ao operador para verificar os logs locais.", "failed"},
			{"discarded format", "A resposta do Reviewer foi recusada: formato inválido.", "failed"},
			{"stopped review", reasonStopped, "stopped"},
			{"revision limit", reasonRevisions, "succeeded"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFixture(t)
				ready(f, "bug", testOwner)
				f.until(t, func() bool { return f.current("review") })
				rec := f.record12()
				now := utcNow()
				rec.Runs = append(rec.Runs, board.Run{
					ID:         "zzzzzzzzzzzzzzzzzzzzzzzzzz",
					Role:       "reviewer",
					State:      tc.state,
					StartedAt:  now,
					FinishedAt: &now,
					Error:      &tc.reason,
				})
				rec.BlockedReason = tc.reason
				rec.BlockPending = false
				f.f.addLabel(12, "blocked", testBot)
				if err := f.s.save(); err != nil {
					t.Fatal(err)
				}

				f.f.prMerged = true
				f.until(t, func() bool { return f.current("staging") && !f.blocked() })
				if rec.BlockedReason != "" || rec.BlockPending || f.blocked() {
					t.Fatalf("expected merged item to be unblocked: reason=%q pending=%v labels=%v",
						rec.BlockedReason, rec.BlockPending, f.f.i.Labels)
				}
				cookie := loginFixture(t, f)
				res := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true)
				if res.Code != 409 || !strings.Contains(res.Body.String(), "mesclado") {
					t.Fatalf("expected 409 on retry of unblocked merged item, got %d %s", res.Code, res.Body)
				}
			})
		}
	})

	t.Run("merged item blocked by trust, branch, tamper or owner keeps block and allows retry", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			reason string
			actor  string
		}{
			{"untrusted approval", reasonApproval, testBot},
			{"unexpected branch or head", reasonBranch, testBot},
			{"owner-set block label", reasonRun, testOwner},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFixture(t)
				ready(f, "bug", testOwner)
				f.until(t, func() bool { return f.current("review") })
				rec := f.record12()
				now := utcNow()
				reason := tc.reason
				rec.Runs = append(rec.Runs, board.Run{
					ID:         "yyyyyyyyyyyyyyyyyyyyyyyyyy",
					Role:       "reviewer",
					State:      "failed",
					StartedAt:  now,
					FinishedAt: &now,
					Error:      &reason,
				})
				rec.BlockedReason = reason
				f.f.addLabel(12, "blocked", tc.actor)
				if err := f.s.save(); err != nil {
					t.Fatal(err)
				}

				f.f.prMerged = true
				f.until(t, func() bool { return f.current("staging") })
				if !f.blocked() || rec.BlockedReason != tc.reason {
					t.Fatalf("real block must not be cleared on merge: blocked=%v reason=%q", f.blocked(), rec.BlockedReason)
				}
				if tc.name != "untrusted approval" {
					cookie := loginFixture(t, f)
					res := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true)
					if res.Code != 202 {
						t.Fatalf("expected owner retry to clear real block on merged item, got %d %s", res.Code, res.Body)
					}
				}
			})
		}
	})
}

func TestMergedItemBlockedInStagingFromLegacyState(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") })
	head := f.f.head()
	runsBefore := len(f.worker.req)

	// Simulate the exact state persisted by the previous version: PR merged
	// while the last Reviewer run had failed, now sitting in staging with the
	// dispatcher-applied blocked label and no DraftUnsupported field on disk.
	f.f.prMerged = true
	f.f.labels([]string{"type:bug", "stage:staging", "blocked"}, testBot)
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	now := utcNow()
	reviewErr := "O Hermes não concluiu a execução com Z.AI. Tente novamente e, se persistir, peça ao operador para verificar os logs locais."
	legacyState := map[string]any{
		"Items": map[string]any{
			key(testRepo, 12): map[string]any{
				"Runs": []map[string]any{
					{
						"id":          "aaaaaaaaaaaaaaaaaaaaaaaaaa",
						"role":        "engineer",
						"state":       "succeeded",
						"provider":    "openai-codex",
						"model":       "fixture",
						"attempt":     1,
						"started_at":  now,
						"finished_at": now,
					},
					{
						"id":          "bbbbbbbbbbbbbbbbbbbbbbbbbb",
						"role":        "reviewer",
						"state":       "failed",
						"provider":    "zai",
						"model":       "glm-5.4",
						"attempt":     1,
						"started_at":  now,
						"finished_at": now,
						"error":       reviewErr,
					},
				},
				"Provider":      "openai-codex",
				"Head":          head,
				"Pull":          13,
				"PullOpenedAt":  now,
				"PullChecks":    "passing",
				"BlockedReason": reviewErr,
				"BlockPending":  false,
			},
		},
		"Days": map[string]any{},
	}
	raw, err := json.Marshal(legacyState)
	if err != nil {
		t.Fatal(err)
	}
	beforeTheDatabase(t, f.cfg.StateDir, map[string]string{dispatcherFileName: string(raw)})

	// Restart from legacy persisted state and run a single tick.
	f.start(t)
	tick(f, 1)
	rec := f.record12()
	if f.blocked() || rec.BlockedReason != "" || rec.BlockPending {
		t.Fatalf("expected legacy merged item to unblock on first tick: labels=%v reason=%q pending=%v",
			f.f.i.Labels, rec.BlockedReason, rec.BlockPending)
	}
	if !f.current("staging") {
		t.Fatalf("expected item to stay in staging, labels=%v", f.f.i.Labels)
	}
	item := boardItem(t, f, 12)
	if item.Blocked || item.BlockedReason != nil || item.OwnerAction != nil || item.NeedsOwner {
		t.Fatalf("expected board item without block or owner action after merge: %+v", item)
	}

	// No new run starts across subsequent ticks.
	tick(f, 4)
	if len(f.worker.req) != runsBefore {
		t.Fatalf("merged item must not start a new run: before=%d after=%d", runsBefore, len(f.worker.req))
	}

	// POST retry must answer 409 with a clear pt-BR message.
	cookie := loginFixture(t, f)
	res := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true)
	if res.Code != 409 || !strings.Contains(res.Body.String(), "mesclado") {
		t.Fatalf("expected 409 on retry of merged item, got %d %s", res.Code, res.Body)
	}
}

func TestMovesPreventManualDragIntoPullRequest(t *testing.T) {
	f := newFixture(t)
	cookie := loginFixture(t, f)
	for _, from := range []string{"backlog", "refining", "ready", "in-progress", "review"} {
		f.f.labelStage(from, testOwner)
		f.s.Tick(context.Background())
		item := boardItem(t, f, 12)
		if slices.Contains(item.AllowedMoves, "pull-request") {
			t.Fatalf("owner must not be allowed to move from %s into pull-request: %v", from, item.AllowedMoves)
		}
		res := httpFixture(f, "POST", itemAPI+"/move", `{"from":"`+from+`","to":"pull-request"}`, cookie, true)
		if res.Code != 409 {
			t.Fatalf("manual move %s -> pull-request returned %d, want 409", from, res.Code)
		}
	}

	// Blocked by sensitive/approval in pull-request allows moving to ready, same as review.
	f.f.i.Body += specMarker + testSpec
	f.f.labels([]string{"type:feature", "sensitive", "stage:pull-request"}, testOwner)
	rec := f.s.record(testRepo, 12)
	rec.BlockedReason = reasonSensitive
	rec.BlockPending = true
	rec.Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
	}
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}
	f.f.addLabel(12, "blocked", testBot)
	f.s.Tick(context.Background())
	item := boardItem(t, f, 12)
	if !slices.Equal(item.AllowedMoves, []string{"ready"}) {
		t.Fatalf("expected sensitive block in pull-request to allow move to ready, got %v", item.AllowedMoves)
	}
}
