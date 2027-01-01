package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// fakeDigestGateway serves the credential gateway's digest route on a Unix socket for the tool tests. The
// handler receives only validated requests: pre-validation happens in the tool, as in the Python one.
func fakeDigestGateway(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "aitown-digest-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	sock := filepath.Join(dir, "digest.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen digest socket: %v", err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
		_ = os.RemoveAll(dir)
	})
	return sock
}

// openDigestBox opens an engineer sandbox whose Sandboxes also knows the digest socket.
func openDigestBox(t *testing.T, f *fakeBroker, sock string, role agentrt.Role) *box {
	t.Helper()
	sb, err := New(Options{BrokerSocket: f.sock, Profiles: testProfiles(), ImageDigestSocket: sock}).Open(
		context.Background(), agentrt.SandboxRequest{RunID: "digest-" + fmt.Sprint(digestSeq.Add(1)),
			Role: role, TTLSeconds: 300})
	if err != nil {
		t.Fatalf("open sandbox: %v", err)
	}
	b := sb.(*box)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = b.Close(ctx)
	})
	return b
}

var digestSeq atomic.Int64

// digestAnswer decodes the JSON answer of the digest tool.
func digestAnswer(t *testing.T, res agentrt.ToolResult) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(res.Text), &obj); err != nil {
		t.Fatalf("digest answer is not JSON: %q", res.Text)
	}
	return obj
}

func TestDigestToolFollowsConfigAndRole(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})

	// Without a socket the tool is not offered, and a call by its name is refused.
	b, err := f.sandboxes().Open(context.Background(), agentrt.SandboxRequest{
		RunID: "no-digest", Role: agentrt.Engineer, TTLSeconds: 300})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	plain := b.(*box)
	t.Cleanup(func() { _ = plain.Close(context.Background()) })
	if contains(toolNames(plain), "resolve_image_digest") {
		t.Fatal("resolve_image_digest offered without a digest socket")
	}
	res := call(t, plain, "resolve_image_digest", `{"image":"alpine","tag":"3.21"}`)
	if !res.IsError || !strings.Contains(res.Text, "no such tool") {
		t.Fatalf("call without a socket = %q", res.Text)
	}

	// With a socket the three roles of the Python toolset get it; the housekeeper does not.
	sock := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("no request should reach the gateway in this test: %s", r.URL.Path)
	})
	for _, role := range []agentrt.Role{agentrt.Engineer, agentrt.Lead, agentrt.Reviewer} {
		b := openDigestBox(t, f, sock, role)
		if !contains(toolNames(b), "resolve_image_digest") {
			t.Fatalf("role %s lacks resolve_image_digest", role)
		}
	}
	housekeeper := openDigestBox(t, f, sock, agentrt.Housekeeper)
	if contains(toolNames(housekeeper), "resolve_image_digest") {
		t.Fatal("the housekeeper has resolve_image_digest")
	}
}

func TestDigestResolveSuccess(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	var hits atomic.Int64
	sock := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/image-digest/resolve" || r.URL.RawQuery != "" {
			t.Errorf("unexpected request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("request body: %v", err)
		}
		if body["image"] != "mcr.microsoft.com/dotnet/runtime" || body["tag"] != "10.0" {
			t.Errorf("request body = %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"reference":"mcr.microsoft.com/dotnet/runtime@sha256:` +
			strings.Repeat("a", 64) + `","registry":"mcr.microsoft.com","repository":"dotnet/runtime",` +
			`"tag":"10.0","digest":"sha256:` + strings.Repeat("a", 64) + `",` +
			`"media_type":"application/vnd.oci.image.index.v1+json","platforms":["linux/amd64"],"cached":true}`))
	})
	b := openDigestBox(t, f, sock, agentrt.Engineer)
	res := call(t, b, "resolve_image_digest", `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`)
	if res.IsError {
		t.Fatalf("resolve answered an error: %s", res.Text)
	}
	obj := digestAnswer(t, res)
	if obj["reference"] != "mcr.microsoft.com/dotnet/runtime@sha256:"+strings.Repeat("a", 64) ||
		obj["registry"] != "mcr.microsoft.com" || obj["repository"] != "dotnet/runtime" ||
		obj["tag"] != "10.0" || obj["digest"] != "sha256:"+strings.Repeat("a", 64) ||
		obj["media_type"] != "application/vnd.oci.image.index.v1+json" || obj["cached"] != true {
		t.Fatalf("resolve answer = %v", obj)
	}
	if plats, ok := obj["platforms"].([]any); !ok || len(plats) != 1 || plats[0] != "linux/amd64" {
		t.Fatalf("platforms = %v", obj["platforms"])
	}
	if hits.Load() != 1 {
		t.Fatalf("gateway hits = %d", hits.Load())
	}

	// Missing optional fields get the defaults of the Python tool, and the asked tag fills an absent one.
	sock2 := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"reference":"docker.io/library/alpine@sha256:` + strings.Repeat("b", 64) +
			`","digest":"sha256:` + strings.Repeat("b", 64) + `"}`))
	})
	b2 := openDigestBox(t, f, sock2, agentrt.Reviewer)
	res = call(t, b2, "resolve_image_digest", `{"image":"alpine","tag":"3.21"}`)
	if res.IsError {
		t.Fatalf("defaults resolve answered an error: %s", res.Text)
	}
	obj = digestAnswer(t, res)
	if obj["registry"] != "" || obj["repository"] != "" || obj["media_type"] != "" ||
		obj["tag"] != "3.21" || obj["cached"] != false {
		t.Fatalf("defaults answer = %v", obj)
	}
	if plats, ok := obj["platforms"].([]any); !ok || len(plats) != 0 {
		t.Fatalf("platforms default = %v", obj["platforms"])
	}
}

func TestDigestValidatesBeforeCalling(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	var hits atomic.Int64
	sock := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	b := openDigestBox(t, f, sock, agentrt.Engineer)

	cases := []struct {
		name string
		args string
		want string
	}{
		{"digest in image", `{"image":"alpine@sha256:` + strings.Repeat("a", 64) + `","tag":"3.21"}`,
			"image must not contain a digest (@...); pass the image name and tag separately."},
		{"inline tag", `{"image":"alpine:3.21","tag":"3.21"}`,
			"image must not contain a port or inline tag (:); pass the tag in the tag field and omit ports."},
		{"unknown registry", `{"image":"evil.example/app","tag":"1.0"}`,
			"registry 'evil.example' is not allowlisted; supported registries are: docker.io, mcr.microsoft.com, " +
				"ghcr.io, quay.io, registry.k8s.io, gcr.io/distroless, public.ecr.aws."},
		{"gcr outside distroless", `{"image":"gcr.io/other/app","tag":"1.0"}`,
			"only gcr.io/distroless images are allowlisted on gcr.io; supported registries are: docker.io, " +
				"mcr.microsoft.com, ghcr.io, quay.io, registry.k8s.io, gcr.io/distroless, public.ecr.aws."},
		{"empty tag", `{"image":"alpine","tag":""}`,
			"tag must be a non-empty string (for example, '3.21' or '1.0.0')."},
		{"bad tag", `{"image":"alpine","tag":"1..2"}`,
			"invalid tag format; use 1-128 ASCII letters, digits, dots, underscores or hyphens, starting with an " +
				"alphanumeric or underscore and without '..'."},
		{"non-string image", `{"image":123,"tag":"3.21"}`,
			"image must be a non-empty string without a tag or digest."},
		{"missing image", `{"tag":"3.21"}`,
			"image must be a non-empty string without a tag or digest."},
		{"uppercase registry", `{"image":"GHCR.io/app","tag":"1.0"}`,
			"registry hostname must be lowercase."},
		{"whitespace", `{"image":"alpine ","tag":"3.21"}`,
			"image contains whitespace or invalid characters; pass a clean ASCII repository name."},
		{"traversal", `{"image":"ghcr.io/a/../b","tag":"1.0"}`,
			"image contains path traversal or empty segments; pass registry/repository with single slashes."},
		{"unexpected argument", `{"image":"alpine","tag":"3.21","url":"https://evil.example"}`,
			"unexpected argument(s): url; pass only image and tag."},
		{"non-object arguments", `"alpine"`,
			"arguments must be an object with image and tag strings."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := call(t, b, "resolve_image_digest", tc.args)
			if !res.IsError {
				t.Fatalf("invalid input answered success: %s", res.Text)
			}
			obj := digestAnswer(t, res)
			if obj["error"] != tc.want {
				t.Fatalf("error = %q, want %q", obj["error"], tc.want)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("an invalid input reached the gateway: %d hits", hits.Load())
	}
}

func TestDigestGatewayAnswers(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	statusBody := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	// One gateway that answers each request from a queue of canned responses.
	responses := make([]struct {
		status int
		body   string
	}, 0, 8)
	push := func(status int, body string) {
		responses = append(responses, struct {
			status int
			body   string
		}{status, body})
	}
	push(http.StatusBadRequest, `{"error":"registry message"}`)
	push(http.StatusInternalServerError, `{"error":"boom"}`)
	push(http.StatusInternalServerError, `{}`)
	push(http.StatusOK, `{"reference":"r"}`)
	push(http.StatusOK, `not json`)
	push(http.StatusOK, `[1,2]`)
	sock := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if len(responses) == 0 {
			t.Error("the gateway ran out of canned responses")
			statusBody(w, http.StatusInternalServerError, `{}`)
			return
		}
		next := responses[0]
		responses = responses[1:]
		statusBody(w, next.status, next.body)
	})
	b := openDigestBox(t, f, sock, agentrt.Engineer)
	args := `{"image":"alpine","tag":"3.21"}`

	// A gateway error is passed through with its message.
	res := call(t, b, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "registry message" {
		t.Fatalf("gateway error answer = %s", res.Text)
	}
	// Any other non-2xx error with a message is passed through too.
	res = call(t, b, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "boom" {
		t.Fatalf("second gateway error answer = %s", res.Text)
	}
	// A non-2xx without a message names the status.
	res = call(t, b, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "image digest lookup failed (HTTP 500); verify the image name and tag." {
		t.Fatalf("status-only error answer = %s", res.Text)
	}
	// A 2xx without the resolved fields is refused.
	res = call(t, b, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "image digest gateway response is missing digest or reference." {
		t.Fatalf("missing digest answer = %s", res.Text)
	}
	// An unreadable body and a body that is not a JSON object are both refused.
	res = call(t, b, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "image digest gateway returned an unreadable response (HTTP 200); retry later." {
		t.Fatalf("unreadable answer = %s", res.Text)
	}
	res = call(t, b, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "image digest gateway returned an invalid JSON payload; retry later." {
		t.Fatalf("non-object answer = %s", res.Text)
	}
}

func TestDigestBoundsTimeAndSize(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	big := `{"reference":"` + strings.Repeat("x", digestMaxResponseBytes) + `","digest":"sha256:` +
		strings.Repeat("a", 64) + `"}`
	sock := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(big))
	})
	b := openDigestBox(t, f, sock, agentrt.Engineer)
	args := `{"image":"alpine","tag":"3.21"}`

	// An answer above the size limit is refused instead of moved into the history.
	res := call(t, b, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "image digest gateway response exceeded the size limit; retry later." {
		t.Fatalf("oversized answer = %s", res.Text)
	}

	// A gateway that never answers only holds the call for its bounded time.
	unreachable := openDigestBox(t, f, filepath.Join(t.TempDir(), "missing.sock"), agentrt.Engineer)
	start := time.Now()
	res = call(t, unreachable, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "could not reach the image digest gateway; wait briefly and retry." {
		t.Fatalf("unreachable answer = %s", res.Text)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("an unreachable gateway held the call for %s", elapsed)
	}

	hangSock := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	saved := digestTimeout
	digestTimeout = 300 * time.Millisecond
	defer func() { digestTimeout = saved }()
	hanging := openDigestBox(t, f, hangSock, agentrt.Engineer)
	start = time.Now()
	res = call(t, hanging, "resolve_image_digest", args)
	if !res.IsError || digestAnswer(t, res)["error"] != "could not reach the image digest gateway; wait briefly and retry." {
		t.Fatalf("hung gateway answer = %s", res.Text)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("a hung gateway held the call for %s", elapsed)
	}
}

func TestDigestCancelAbortsLookup(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	hangSock := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	b := openDigestBox(t, f, hangSock, agentrt.Engineer)
	args := []byte(`{"image":"alpine","tag":"3.21"}`)

	// Cancel: the call answers at once and the lookup is aborted with the connection.
	done := make(chan agentrt.ToolResult, 1)
	go func() {
		done <- b.Tools().Call(context.Background(), "digest-cancel", "resolve_image_digest", args)
	}()
	time.Sleep(100 * time.Millisecond)
	b.Tools().Cancel("digest-cancel")
	select {
	case res := <-done:
		if !res.IsError || !strings.Contains(res.Text, "cancelled") {
			t.Fatalf("cancelled digest answer = %s", res.Text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not end the digest call")
	}

	// CancelAll aborts every lookup in flight.
	for _, id := range []string{"digest-all-1", "digest-all-2"} {
		go func(id string) {
			done <- b.Tools().Call(context.Background(), id, "resolve_image_digest", args)
		}(id)
	}
	time.Sleep(100 * time.Millisecond)
	b.Tools().CancelAll()
	for range 2 {
		select {
		case res := <-done:
			if !res.IsError || !strings.Contains(res.Text, "cancelled") {
				t.Fatalf("CancelAll digest answer = %s", res.Text)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("CancelAll did not end the digest calls")
		}
	}

	// The calls that were aborted leave nothing behind: a later lookup still works.
	served := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"reference":"docker.io/library/alpine@sha256:` + strings.Repeat("c", 64) +
			`","digest":"sha256:` + strings.Repeat("c", 64) + `"}`))
	})
	fresh := openDigestBox(t, f, served, agentrt.Engineer)
	res := call(t, fresh, "resolve_image_digest", `{"image":"alpine","tag":"3.21"}`)
	if res.IsError {
		t.Fatalf("lookup after cancels = %s", res.Text)
	}
}
