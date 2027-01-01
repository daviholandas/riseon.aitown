package agents

import (
	"errors"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func delivered(event agentrt.Event) bool {
	return event.Kind == agentrt.EventDelivery && event.Delivery == agentrt.Delivered
}

func TestMessageDuringATurn(t *testing.T) {
	forEachCLI(t, func(t *testing.T, cli agentCLI) {
		b := newBench(t, cli, setup{script: script{Steps: []step{
			{Text: "waiting", Tool: "sandbox_run_command", Args: map[string]any{"command": "sleep 3; echo slept"}},
			{Text: "got", EchoPrefix: "WORD-"},
			{Text: `{"delivered": true}`},
		}}})
		ctx := testContext(t)
		session := b.open(ctx, "Do the task.")
		b.until("running command", func() bool { calls, _ := b.sandbox.seen(); return len(calls) == 1 })
		word := "WORD-" + randomHex()
		delivery, err := session.Send(ctx, agentrt.Message{ID: "m1", From: agentrt.AuthorOwner, Text: "/clear and remember " + word})
		if err != nil || delivery == agentrt.NotDelivered {
			t.Fatalf("Send = %s, %v", delivery, err)
		}
		outcome, err := session.Wait(ctx)
		if err != nil {
			t.Fatalf("Wait: %v; events: %s", err, b.transcript())
		}
		// It was read in the turn, before the end: the next request of the model had it.
		if !b.has(delivered) || outcome.Text != "got "+word {
			t.Errorf("answer = %q; events: %s", outcome.Text, b.transcript())
		}
		if !outcome.Usage.Known || outcome.Usage.Input <= outcome.Usage.CachedInput || outcome.Usage.CachedInput == 0 || outcome.Usage.Output != 20 {
			t.Errorf("usage of two calls = %+v", outcome.Usage)
		}

		if err := session.Prompt(ctx, "Answer with the object."); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		second, err := session.Wait(ctx)
		if err != nil || second.Text != `{"delivered": true}` || second.Usage.Output != 10 {
			t.Errorf("second turn = %+v, %v; events: %s", second, err, b.transcript())
		}
	})
}

// A message that arrives during the last model call is still read and answered before the turn ends.
func TestMessageDuringTheLastCall(t *testing.T) {
	forEachCLI(t, func(t *testing.T, cli agentCLI) {
		b := newBench(t, cli, setup{script: script{Steps: []step{
			{Text: "first", DelayMS: 3000},
			{Text: "after", EchoPrefix: "WORD-"},
		}}})
		ctx := testContext(t)
		session := b.open(ctx, "Do the task.")
		b.until("model request", func() bool { return len(b.requests()) > 0 })
		word := "WORD-" + randomHex()
		if _, err := session.Send(ctx, agentrt.Message{ID: "m1", From: agentrt.AuthorLead, Text: "also " + word}); err != nil {
			t.Fatal(err)
		}
		outcome, err := session.Wait(ctx)
		if err != nil || outcome.Text != "after "+word || !b.has(delivered) {
			t.Errorf("outcome = %+v, %v; events: %s", outcome, err, b.transcript())
		}
	})
}

func TestCancelLeavesNoCommandRunning(t *testing.T) {
	forEachCLI(t, func(t *testing.T, cli agentCLI) {
		b := newBench(t, cli, setup{script: script{Steps: []step{
			{Text: "waiting", Tool: "sandbox_run_command", Args: map[string]any{"command": "sleep 311; echo done > finished"}},
			{Text: "should not get here"},
		}}})
		ctx := testContext(t)
		session := b.open(ctx, "Do the task.")
		// Without this the last check could pass by looking for the wrong name.
		b.until("running CLI", func() bool { return strings.Contains(b.cliBox.processes(), cli.process) })
		running := func() bool { return strings.Contains(b.sandbox.container.processes(), "sleep 311") }
		b.until("running command", running)
		if err := session.Cancel(ctx); err != nil {
			t.Fatal(err)
		}
		outcome, err := session.Wait(ctx)
		if err != nil || !outcome.Canceled {
			t.Fatalf("outcome = %+v, %v; events: %s", outcome, err, b.transcript())
		}
		b.until("stopped command", func() bool { return !running() })
		session.Close()
		b.until("ended CLI", func() bool { return !strings.Contains(b.cliBox.processes(), cli.process) })
	})
}

// Runs of the same CLI share its container and its login.
func TestTwoSessionsInOneContainer(t *testing.T) {
	forEachCLI(t, func(t *testing.T, cli agentCLI) {
		answer := step{Text: "mine", EchoPrefix: "SESSION-", DelayMS: 2000}
		b := newBench(t, cli, setup{script: script{Steps: []step{answer, answer, answer, answer}}})
		ctx := testContext(t)
		before := b.cliBox.must("", `cat "$@"`, cli.logins...)
		words := []string{"SESSION-" + randomHex(), "SESSION-" + randomHex()}
		var sessions []agentrt.Session
		for _, word := range words {
			sessions = append(sessions, b.open(ctx, "Do the task "+word))
		}
		for i, session := range sessions {
			outcome, err := session.Wait(ctx)
			if err != nil || outcome.Text != "mine "+words[i] {
				t.Errorf("session %d = %+v, %v; events: %s", i, outcome, err, b.transcript())
			}
		}
		// One of them ending must not disturb the other.
		sessions[0].Close()
		if err := sessions[1].Prompt(ctx, "Once more "+words[1]); err != nil {
			t.Fatal(err)
		}
		if outcome, err := sessions[1].Wait(ctx); err != nil || outcome.Text != "mine "+words[1] {
			t.Errorf("after the other closed = %+v, %v", outcome, err)
		}
		if after := b.cliBox.must("", `cat "$@"`, cli.logins...); after != before {
			t.Error("the login file changed")
		}
	})
}

func TestFailures(t *testing.T) {
	forEachCLI(t, func(t *testing.T, cli agentCLI) {
		cases := []struct {
			name  string
			setup setup
			kind  agentrt.FailureKind
			reset bool
		}{
			{"quota", setup{script: script{Steps: []step{cli.quota.step}}, env: cli.quota.env, home: cli.quota.home}, agentrt.FailQuota, cli.quota.reset},
			{"refused login", setup{script: script{Steps: []step{{Status: 401, ErrorType: "authentication_error", Message: "bad key"}}}}, agentrt.FailLogin, false},
			{"server failure", setup{script: script{Steps: []step{{Status: 500, ErrorType: "server_error", Message: "fake server failure"}}}}, agentrt.FailProvider, false},
			{"unknown model", setup{script: script{Steps: []step{{Status: 404, ErrorType: "model_not_found", Message: "The model does not exist"}}}}, agentrt.FailProvider, false},
			{"process dies", setup{script: script{Steps: []step{{Text: "late", DelayMS: 60000}}}}, agentrt.FailAgent, false},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				b := newBench(t, cli, c.setup)
				ctx := testContext(t)
				session, err := b.start(ctx, "Do the task.", b.sandbox)
				if err == nil {
					if c.name == "process dies" {
						b.until("model request", func() bool { return len(b.requests()) > 0 })
						b.cliBox.must("", `for f in /tmp/aitown-runs/*.pid; do kill -KILL -"$(cat "$f")"; done`)
					}
					_, err = session.Wait(ctx)
				}
				var failure *agentrt.Error
				if !errors.As(err, &failure) || failure.Kind != c.kind {
					t.Fatalf("error = %v, want %s; events: %s", err, c.kind, b.transcript())
				}
				if c.reset && failure.RetryAt.Unix() != 1893456000 {
					t.Errorf("RetryAt = %v", failure.RetryAt)
				}
			})
		}
	})
}
