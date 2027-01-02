package dispatch

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

type record struct {
	TelegramReady       string `json:",omitempty"`
	Runs                []board.Run
	Active              *execution
	Provider            string
	Head                string
	UnpublishedHead     string
	InitialBase         string
	Pull                int
	PullOpenedAt        time.Time
	PullChecks          string
	PullMerged          bool `json:"PullMerged,omitempty"`
	DraftUnsupported    bool `json:"DraftUnsupported,omitempty"`
	ReviewedHead        string
	Review              string
	HeadReviews         []headReview `json:",omitempty"`
	Revision            int
	RevisionHead        string
	RevisionRefunded    bool
	Feedback            string
	OwnerReview         int64
	BlockedReason       string
	OwnerAnswer         string `json:",omitempty"`
	OwnerAnswerRun      string `json:",omitempty"`
	OwnerAnswerVersion  string `json:",omitempty"`
	BlockPending        bool
	FormatCorrection    *formatCorrection
	LeadDone            bool
	ReadyDigest         string
	ReadyAt             time.Time
	Waiting             time.Time
	TamperKey           string
	TamperAck           string // First acknowledged actor and timestamp in the previous journal format.
	TamperAcks          []string
	TamperReported      []string
	HistoryAck          []string
	HaltReason          string
	HaltWithoutBlock    bool
	Vanished            time.Time
	VanishedRuns        []string
	LastItem            *board.Item
	ProductionPR        string
	Closing             *itemClosing `json:",omitempty"`
	Closed              *itemClosure `json:",omitempty"`
	ReopenApprovalAfter time.Time    `json:",omitempty"`
	InfraStops          int          `json:",omitempty"`
	InfraAutoContinues  int          `json:",omitempty"`
	InfraLastContinueAt time.Time    `json:",omitempty"`
	InfraHeld           string       `json:",omitempty"` // the run whose stop the factory must not end by itself
	SandboxMemoryMB     int          `json:",omitempty"` // raised after a sandbox of this task ran out of memory

	// Agent runtime (agents_work.go).
	AgentQueue   []agentWork                    `json:",omitempty"`
	AgentChains  map[string][]AgentEntry        `json:",omitempty"` // by role: the configuration the item started with
	AgentGoodAt  map[string]map[string][]string `json:",omitempty"` // by role and entryKey: pinned good_at labels
	AgentChanges map[string]int                 `json:",omitempty"` // by stage
	TokenBase    int64                          `json:",omitempty"`
	Authors      []string                       `json:",omitempty"` // companies behind the work saved on the branch
	Replans      int                            `json:",omitempty"`
	ReplanNote   string                         `json:",omitempty"` // set while the Lead has to plan again

	// The plan of the task (docs/v2/orchestration.md): PlanDigest names the block the factory wrote in the
	// specification. PendingPlanDigest is saved before putPartAgent patches GitHub so a restart accepts it.
	PlanDigest        string `json:",omitempty"`
	PendingPlanDigest string `json:",omitempty"`
	// Division choice of the owner (issue #145).
	Division       *board.DivisionChoice `json:",omitempty"`
	DivisionEvents []board.Event         `json:",omitempty"`
	// The parts of the task and the Lead turns (parts*.go, lead_turn*.go).
	Plan    *taskPlan        `json:",omitempty"`
	LeadRec *record          `json:",omitempty"` // the runs and counters of the Lead turns
	Turns   []board.LeadTurn `json:",omitempty"`
	// Question is what the Lead asked the owner; the card waits.
	Question string `json:",omitempty"`
	// PastRuns are the runs of replaced plans, which still count.
	PastRuns       []board.Run  `json:",omitempty"`
	DeleteBranches []partBranch `json:",omitempty"`
	// Set by link: the item of a part or of the Lead turns, and the part.
	parent *record
	own    *planPart

	// The conversation of the item (docs/v2/orchestration.md).
	Messages              []board.Message `json:",omitempty"`
	CoordinatorEvents     []board.Event   `json:",omitempty"`
	CoordinatorRefusalDay string          `json:",omitempty"`
	CoordinatorRefusals   int             `json:",omitempty"`
	// Return is set while a message sends the item back: "adjust" or "scope" (messages_return.go).
	Return string `json:",omitempty"`

	// PullMergedAt is when GitHub says the pull request was merged.
	PullMergedAt *time.Time `json:",omitempty"`
}

type itemClosing struct {
	Outcome        string
	WithoutStaging bool
	ClosePR        bool
	PRClosed       bool
	RequestedAt    time.Time
	StopConfirmed  bool
	Error          string
}

type itemClosure struct {
	Outcome        string
	WithoutStaging bool
	PRClosed       bool
	At             time.Time
	ByOwner        bool
}

// tamperOpen reports a block the dispatcher raised for a relief by another
// actor that the owner has not acknowledged yet. Such a block keeps its reason
// when the run it stopped is finalized.
func (r *record) tamperOpen() bool {
	return r.TamperKey != "" && !slices.Contains(r.TamperAcks, r.TamperKey)
}

func (r *record) acknowledge(keys []string) {
	for _, key := range keys {
		if !slices.Contains(r.TamperAcks, key) {
			r.TamperAcks = append(r.TamperAcks, key)
		}
	}
	if !r.tamperOpen() {
		r.TamperKey = ""
	}
}

type headReview struct {
	Head     string `json:"head"`
	Kind     string `json:"kind"`
	Decision string `json:"decision"`
	RunID    string `json:"run_id,omitempty"`
	CLI      string `json:"cli,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Findings string `json:"findings,omitempty"`
}

type formatCorrection struct {
	Role       string
	ReviewKind string `json:",omitempty"`
	Base       string
	Parent     string
	Digest     string
	Previous   string
	Problems   []board.RunProblem
	CheckoutID string // Non-empty for Engineer: kept local checkout handed to the correction run.
}

type execution struct {
	ID               string
	Role             string
	ReviewKind       string `json:",omitempty"`
	Phase            string
	Base             string
	Parent           string
	Digest           string
	Prompt           string
	Commit           string
	Result           result
	Stopped          bool
	Sensitive        bool
	SensitiveEvent   string
	IsCorrection     bool
	SourceCheckoutID string       // Non-empty while handing a kept Engineer checkout to ID.
	Models           []ModelEntry `json:"models,omitempty"`
	// Work is set when the agent runtime is configured: the agent of this run and what came before it.
	Work *agentWork `json:",omitempty"`
	// Correction and Refunded are what the start consumed, given back when the run never starts.
	Correction *formatCorrection `json:",omitempty"`
	Refunded   bool              `json:",omitempty"`
	// Failure is the failure being settled while the work of the run is saved.
	Failure *agentFailure `json:",omitempty"`
	// Pause says who stopped the run to give it an instruction: it is not a failure, and the work goes on.
	Pause string `json:",omitempty"`
	// Reserve is what the run holds of the token budgets until it ends. Zero is run_token_reserve.
	Reserve int64 `json:",omitempty"`
	// Join is set in the run that resolves a conflict: the two commits of the merge.
	Join *joinIntent `json:",omitempty"`
	// Stopping: the run was stopped and its work is being saved.
	Stopping bool `json:",omitempty"`
	// News is how much of the news of the plan went into this Lead turn.
	News int `json:",omitempty"`
	// Division is the owner's division choice that this Lead run's prompt contained.
	Division *board.DivisionChoice `json:",omitempty"`
}

type budget struct {
	Runs   int
	Tokens int64
}
type diskState struct {
	Telegram    *telegramState    `json:",omitempty"`
	Coordinator *coordinatorState `json:",omitempty"`
	Items       map[string]*record
	Days        map[string]budget
	Notify      *notifyState `json:"Notify,omitempty"`
	// AgentHolds keeps agents out of the queue after quota, login and provider failures.
	AgentHolds  map[string]agentHold `json:",omitempty"`
	Housekeeper *housekeeperState    `json:",omitempty"`
}

type stateFile struct {
	dir     string
	lock    *os.File
	traceMu sync.Mutex
	data    diskState
}

func openState(dir string) (*stateFile, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "dispatcher.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("dispatcher state is already locked")
	}
	s := &stateFile{dir: dir, lock: f, data: diskState{Items: map[string]*record{}, Days: map[string]budget{}}}
	b, err := os.ReadFile(filepath.Join(dir, "dispatcher.json"))
	b = readAsPi(b)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		f.Close()
		return nil, err
	case json.Unmarshal(b, &s.data) != nil || s.data.Items == nil || s.data.Days == nil:
		f.Close()
		return nil, errors.New("invalid dispatcher state")
	default:
		for _, r := range s.data.Items {
			if r != nil {
				r.link()
			}
		}
		return s, nil
	}
}

func (s *stateFile) save() error {
	f, err := os.CreateTemp(s.dir, ".dispatcher-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = json.NewEncoder(f).Encode(s.data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(s.dir, "dispatcher.json")); err != nil {
		return err
	}
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
