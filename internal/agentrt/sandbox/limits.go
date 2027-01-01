package sandbox

import (
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// Limits of the sandbox tools, in one place. Output is bounded inside the sandbox before it crosses the broker and
// again in Go before it becomes a ToolResult, so one call never moves more than a few MiB.
const (
	// defaultReadLines and maxReadLines bound sandbox_read_file.
	defaultReadLines = 2000
	maxReadLines     = 20000
	// maxReadBytes is the raw content one sandbox_read_file exec may return.
	maxReadBytes = 256 * 1024
	// maxAnswerBytes bounds the text of one ToolResult; longer text keeps head and tail with a note of what was cut.
	maxAnswerBytes = 768 * 1024
	// writePartBytes is the raw content of one write exec: its base64 form is 87 KiB, under the 128 KiB limit of
	// one argument of execve.
	writePartBytes = 64 * 1024
	// maxBrokerBody is the request body limit of the broker.
	maxBrokerBody = 1 << 20
	// maxBrokerResponse is the largest answer the broker can send: Docker's stream is capped at 4 MiB and JSON can
	// escape a byte as six characters.
	maxBrokerResponse = 24 << 20
	// maxEditFileBytes is the largest file sandbox_edit_file reads whole for the replacement.
	maxEditFileBytes = 32 << 20
	// editSliceBytes is the raw size of one read exec of the edit pipeline.
	editSliceBytes = 1024 * 1024
	// streamSliceBytes is the head and the tail kept of each stream of sandbox_run_command.
	streamSliceBytes = 128 * 1024
	// defaultSearchResults and maxSearchResults bound sandbox_search.
	defaultSearchResults = 200
	maxSearchResults     = 2000
	// controlSeconds is the timeout of the short control commands of the tools.
	controlSeconds = 120
	// createTimeout is the HTTP time of POST /v1/sandboxes (the broker's own start timeout is 90 s).
	createTimeout = 100 * time.Second
	// deleteTimeout is the HTTP time of one DELETE attempt.
	deleteTimeout = 10 * time.Second
	// removeAttempts, removeBackoffMin and removeBackoffMax bound the retry of DELETE: until the broker confirms
	// the removal, the context ends, or the attempts are used.
	removeAttempts   = 30
	removeBackoffMin = 200 * time.Millisecond
	removeBackoffMax = 2 * time.Second
	// killExecSeconds is the timeout of the exec that kills a cancelled call's process group.
	killExecSeconds = 30
	// killRetryPause is the wait between two kill asks while the command has not written its group file yet, and
	// killAttempts bounds those asks.
	killRetryPause = 150 * time.Millisecond
	killAttempts   = 12
	// mountProofSeconds is the timeout of the read-only mount proof at Open.
	mountProofSeconds = 30
	// maxMemoryRestarts is how many times a run gets its sandbox recreated after the memory limit killed it (the
	// third kill ends the run), as in factory/sandbox/__init__.py.
	maxMemoryRestarts = 2
	// noticeBuffer is the capacity of Sandbox.Notices; a notice the runtime does not read is dropped.
	noticeBuffer = 32
	// tempDir holds the process-group files and the command output captures of the calls. It is the broker's
	// per-run disk cache: large command output must not be charged to the RAM-backed /tmp.
	tempDir = "/cache/tmp"
	// defaultBrokerSocket is the broker socket when the runtime configures none.
	defaultBrokerSocket = "/run/sandbox-broker/broker.sock"
	// digestTimeout bounds one resolve_image_digest call end to end (the gateway's own upstream bound is
	// 10 s), digestMaxResponseBytes bounds the gateway answer the tool reads, and the other three bound the
	// lookup input, as in factory/sandbox/image_digest.py.
	digestMaxResponseBytes = 256 * 1024
	digestMaxImageLen      = 200
	digestMaxRepoLen       = 128
	digestMaxRepoSegments  = 4
	digestMaxTagLen        = 128
)

// The execution time of sandbox_run_command and the hard cap of one Tools.Call are part of the contract.
var (
	// maxToolTime is the hard cap of one Tools.Call, including a broker that never answers (agentrt.MaxToolTime).
	// It is a variable so a test can shorten it.
	maxToolTime = agentrt.MaxToolTime
	// digestTimeout bounds one resolve_image_digest call (15 s, as the Python tool). It is a variable so a
	// test can shorten it.
	digestTimeout = 15 * time.Second
)

// execGrace is the HTTP time given to the broker's answer beyond the command's timeout.
const execGrace = agentrt.MaxToolTime - time.Duration(agentrt.MaxCommandSeconds)*time.Second

// controlWait is the HTTP time of a control command of the file tools.
const controlWait = time.Duration(controlSeconds)*time.Second + execGrace
