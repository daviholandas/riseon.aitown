package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func TestTelegramReadinessWizardAndSensitiveLink(t *testing.T) {
	s, fake, _, api, _ := newTelegramTestService(t)
	ctx := context.Background()
	now := utcNow()
	fake.labels([]string{"type:bug", "stage:refining"}, testOwner)
	s.mu.Lock()
	r := s.record(testRepo, 12)
	r.Readiness = &readinessState{
		State:  board.ReadinessQuestions,
		Digest: contentVersion(fake.i),
		Rounds: 1,
		Questions: []board.ReadinessQuestion{
			{ID: "goal-1", Topic: "goal", Question: "Qual erro retornar?", Options: []string{"400", "422"}},
			{ID: "data-1", Topic: "access_and_data", Question: "Precisa de dados de exemplo?"},
		},
		CheckedTitle: fake.i.Title,
		CheckedBody:  fake.i.Body,
		UpdatedAt:    now,
	}
	c, _ := s.readCard(ctx, testRepo, 12)
	s.publishItem(c)
	s.mu.Unlock()

	ref := itemRef(testRepo, 12)

	// One notification message contains all questions and a view button (never a token button).
	s.mu.Lock()
	item := s.view.Items[0]
	enqueued := s.emitReadinessNoticeLocked(item, r, now)
	s.mu.Unlock()
	if !enqueued {
		t.Fatal("expected readiness notification to be enqueued")
	}
	s.mu.Lock()
	msg := s.state.data.Notify.Queue[len(s.state.data.Notify.Queue)-1]
	s.mu.Unlock()
	if !strings.Contains(msg.Text, "Qual erro retornar?") || !strings.Contains(msg.Text, "Precisa de dados de exemplo?") {
		t.Fatalf("notification must list all questions in one message: %s", msg.Text)
	}
	if len(msg.Rows) == 0 || msg.Rows[0][0].View != "readiness:"+ref || msg.Rows[0][0].Token != "" {
		t.Fatalf("notification must use view button (no token button): %+v", msg.Rows)
	}

	// Start answering one by one.
	q1 := api.command(ctx, telegramRequest{Owner: testTelegramOwner, Update: 1, Command: "view", Args: "readiness:" + ref}, now)
	if !strings.Contains(q1.Text, "Pergunta 1 de 2") || !strings.Contains(q1.Text, "Qual erro retornar?") {
		t.Fatalf("unexpected first question screen: %+v", q1)
	}
	// Pick option "422" (index 1).
	optBtn := q1.Rows[1][0].Token
	if optBtn == "" {
		t.Fatalf("expected option button token, got %+v", q1.Rows)
	}
	q2 := api.command(ctx, telegramRequest{Owner: testTelegramOwner, Update: 2, Command: "token", Args: optBtn}, now.Add(time.Second))
	if !strings.Contains(q2.Text, "Pergunta 2 de 2") || q2.Ask == "" {
		t.Fatalf("unexpected second question screen: %+v", q2)
	}
	// Reply with free text for question 2.
	confirm := api.command(ctx, telegramRequest{Owner: testTelegramOwner, Update: 3, Command: "answer", Args: q2.Ask + " Não se aplica"}, now.Add(2*time.Second))
	if !strings.Contains(confirm.Text, "Enviar respostas") || !strings.Contains(confirm.Text, "422") || !strings.Contains(confirm.Text, "Não se aplica") {
		t.Fatalf("unexpected confirmation screen: %+v", confirm)
	}
	confirmBtn := confirm.Rows[0][0].Token
	done := api.command(ctx, telegramRequest{Owner: testTelegramOwner, Update: 4, Command: "token", Args: confirmBtn}, now.Add(3*time.Second))
	if !strings.Contains(done.Text, "Respostas registradas") {
		t.Fatalf("unexpected completion message: %+v", done)
	}
	s.mu.Lock()
	gotR := s.state.data.Items[key(testRepo, 12)].Readiness
	s.mu.Unlock()
	if gotR.State != board.ReadinessChecking || len(gotR.Answers) != 2 || gotR.Answers[0].Answer != "422" || gotR.Answers[1].Answer != "Não se aplica" {
		t.Fatalf("answers not saved properly: %+v", gotR)
	}

	// Sensitive task gets only a dashboard link, no answer flow.
	fake.labels([]string{"type:feature", "stage:refining", "sensitive"}, testOwner)
	s.mu.Lock()
	r.Readiness.State = board.ReadinessQuestions
	r.Readiness.Questions = []board.ReadinessQuestion{{ID: "sec-1", Topic: "risks", Question: "Confirm auth rule?"}}
	r.Readiness.Rounds = 2
	r.Readiness.NotifiedRound = 0
	c, _ = s.readCard(ctx, testRepo, 12)
	s.publishItem(c)
	enqueued = s.emitReadinessNoticeLocked(s.view.Items[0], r, now)
	s.mu.Unlock()
	if !enqueued {
		t.Fatal("expected sensitive notice")
	}
	s.mu.Lock()
	smsg := s.state.data.Notify.Queue[len(s.state.data.Notify.Queue)-1]
	s.mu.Unlock()
	if !strings.Contains(smsg.Text, "Task sensível") {
		t.Fatalf("expected sensitive text, got %s", smsg.Text)
	}
	for _, row := range smsg.Rows {
		for _, b := range row {
			if b.View != "" || b.Token != "" {
				t.Fatalf("sensitive task must only have dashboard URL link, got %+v", smsg.Rows)
			}
		}
	}
	refused := api.command(ctx, telegramRequest{Owner: testTelegramOwner, Update: 5, Command: "view", Args: "readiness:" + ref}, now.Add(4*time.Second))
	if !strings.Contains(refused.Text, "painel web") {
		t.Fatalf("expected sensitive task refusal directing to dashboard, got %+v", refused)
	}
}
