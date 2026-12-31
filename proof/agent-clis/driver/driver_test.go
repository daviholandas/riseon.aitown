package main

import (
	"context"
	"testing"
	"time"
)

func TestDelivered(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"fenced object", "done\n```json\n{\"delivered\": true, \"branch\": \"x\"}\n```\n", true},
		{"bare object", `{"delivered":true}`, true},
		{"refused", `{"delivered": false}`, false},
		{"no object", "I finished the work.", false},
		{"brace inside a string", `{"note": "the file has { and } in it"}`, false},
		{"object after a decoy", `{"note": "not a delivery"} then {"delivered": true}`, true},
		{"unbalanced", `{"delivered": true`, false},
	}
	for _, c := range cases {
		if got := delivered(c.text); got != c.want {
			t.Errorf("%s: delivered(%q) = %v, want %v", c.name, c.text, got, c.want)
		}
	}
}

func TestParseSize(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"85.3MiB", 85.3},
		{"1.5GiB", 1536},
		{"512KiB", 0.5},
		{"1048576B", 1},
	}
	for _, c := range cases {
		got, err := parseSize(c.in)
		if err != nil {
			t.Fatalf("parseSize(%q): %v", c.in, err)
		}
		if got < c.want-0.01 || got > c.want+0.01 {
			t.Errorf("parseSize(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	if _, err := parseSize("12 apples"); err == nil {
		t.Error("parseSize of an unknown unit must fail")
	}
}

func TestOwnToolsKeepsOnlyForeignTools(t *testing.T) {
	got := foreignTools([]string{"mcp__sandbox__sandbox_read_file", "web_search", "Bash"})
	if len(got) != 2 || got[0] != "web_search" || got[1] != "Bash" {
		t.Errorf("ownTools = %v, want [web_search Bash]", got)
	}
}

// stubAgent is an agent whose events the test controls.
type stubAgent struct {
	events chan Event
	res    Result
}

func (s *stubAgent) Start(context.Context, string) error { return nil }
func (s *stubAgent) Events() <-chan Event                { return s.events }
func (s *stubAgent) Send(context.Context, string) error  { return nil }
func (s *stubAgent) Cancel(context.Context) error        { return nil }
func (s *stubAgent) Result() Result                      { return s.res }

func TestWatchdogDetectsALoop(t *testing.T) {
	a := &stubAgent{events: make(chan Event, 16)}
	w := newWatchdog(time.Minute, 3)
	go func() {
		for range 3 {
			a.events <- Event{Kind: EvToolCall, Tool: "sandbox_list_dir", Text: `{"path":"."}`}
		}
	}()
	if got := w.watch(context.Background(), a, 5*time.Second); got != "loop" {
		t.Errorf("verdict = %q, want loop", got)
	}
	if w.repeats() != 3 {
		t.Errorf("repeats = %d, want 3", w.repeats())
	}
}

func TestWatchdogDetectsSilence(t *testing.T) {
	a := &stubAgent{events: make(chan Event, 16)}
	a.events <- Event{Kind: EvStarted, Text: "ready"}
	w := newWatchdog(300*time.Millisecond, 100)
	if got := w.watch(context.Background(), a, 5*time.Second); got != "silent" {
		t.Errorf("verdict = %q, want silent", got)
	}
}

func TestWatchdogDetectsAnEndWithoutDelivery(t *testing.T) {
	a := &stubAgent{events: make(chan Event, 16), res: Result{Text: "I am done"}}
	close(a.events)
	w := newWatchdog(time.Minute, 100)
	if got := w.watch(context.Background(), a, 5*time.Second); got != "ended_without_delivery" {
		t.Errorf("verdict = %q, want ended_without_delivery", got)
	}
}

func TestWatchdogAcceptsADelivery(t *testing.T) {
	a := &stubAgent{events: make(chan Event, 16), res: Result{Delivered: true}}
	close(a.events)
	w := newWatchdog(time.Minute, 100)
	if got := w.watch(context.Background(), a, 5*time.Second); got != "delivered" {
		t.Errorf("verdict = %q, want delivered", got)
	}
}

func TestConfineScriptRefusesOutsidePaths(t *testing.T) {
	// The script is a shell fragment; check that it keeps the /work prefix and
	// the refusal message the tests of the proof rely on.
	for _, want := range []string{"realpath -m", "/work/*", "refused:"} {
		if !contains(confineScript, want) {
			t.Errorf("confineScript lacks %q", want)
		}
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}
