package security

import (
	"context"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// Mock only the Docker CLI. The release script, worker guard, jq evaluations,
// Unix socket arguments and cleanup traps all execute unchanged.
const fakeProofDocker = `
fake_docker() {
    local cid=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    case "$1" in
        network) echo '[{"Internal":true}]' ;;
        ps) if [[ -e created && ! -e removed ]]; then echo "$cid"; fi ;;
        inspect)
            jq -cn --arg task "$task" --arg runtime "$runtime" '[{
                State:{Running:true},
                HostConfig:{
                    CapDrop:["ALL"],Privileged:false,SecurityOpt:["no-new-privileges:true"],
                    Runtime:$runtime,ReadonlyRootfs:true,AutoRemove:true,Memory:268435456,
                    NanoCpus:500000000,PidsLimit:512,
                    Mounts:[{Target:("/workspaces/"+$task),VolumeOptions:{Subpath:$task}}]
                },
                Mounts:[{Name:"aitown-hub_hermes-workspaces",Type:"volume",Source:"fixture",Destination:("/workspaces/"+$task)}],
                Config:{Env:["HTTPS_PROXY=http://aitown-sandbox-egress-proxy:3128"],
                    User:"1000:1000",Labels:{"aitown.io/task-id":$task}},
                NetworkSettings:{Networks:{"aitown-sandbox-net":{}}}
            }]'
            ;;
        exec)
            [[ $2 == aitown-hermes ]] || return 1
            case "$3" in
                test)
                    if [[ $4 == -d && $5 == "/workspaces/$task/.aitown-cache" ]]; then
                        [[ -e created && ! -e cache_cleaned ]]
                    else
                        [[ $4 == '!' && $5 == -e && $6 == "/workspaces/$task" ]]
                    fi
                    ;;
                rmdir)
                    if [[ $4 == -- && $5 == "/workspaces/$task/.aitown-cache" ]]; then
                        [[ -e removed ]] && : >cache_cleaned
                    else
                        [[ $4 == -- && $5 == "/workspaces/$task" && -e removed && -e cache_cleaned ]] && : >cleaned
                    fi
                    ;;
                curl)
                    [[ $* == *'--noproxy * --unix-socket /run/sandbox-broker/broker.sock'* ]] || return 1
                    if [[ $* == *'-X DELETE'* ]]; then
                        [[ ${!#} == "$url/$cid" ]] || return 1
                        if [[ $mode != lingering ]]; then : >removed; fi
                        jq -cn --arg id "$cid" '{removed:true,id:$id}'
                    elif [[ ${!#} == "$url" ]]; then
                        [[ $* != *'"env"'* && $* == *'"ttl_seconds":90'* ]] || return 1
                        : >created
                        if [[ $mode == lost ]]; then return 1; fi
                        if [[ $mode == wrongid ]]; then cid=other; fi
                        jq -cn --arg id "$cid" --arg task "$task" '{id:$id,name:("aitown-sbx-"+$task),task_id:$task,runtime:"runsc",state:"running"}'
                    elif [[ ${!#} == "$url/$cid/exec" ]]; then
                        : >executed
                        if [[ $mode == execfail ]]; then echo '{"exit_code":1,"stderr":"private-error"}'; else echo '{"exit_code":0,"stderr":"","stdout":"verified"}'; fi
                    else return 1; fi
                    ;;
                *) return 1 ;;
            esac
            ;;
        *) return 1 ;;
    esac
}
`

func TestProveWorker(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq unavailable")
	}
	client := sshx.NewClient(config.ExampleConfig())
	for _, mode := range []string{"success", "wrongid", "lost", "runc", "execfail", "lingering"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			// Make jq the only external command available in the mock environment.
			// Copy the resolved binary if the workstation uses a mise shim.
			if strings.Contains(jq, "/mise/shims/") {
				path, err := exec.Command("mise", "which", "jq").Output()
				if err != nil {
					t.Fatal(err)
				}
				jq = strings.TrimSpace(string(path))
			}
			if err := os.Symlink(jq, dir+"/jq"); err != nil {
				t.Fatal(err)
			}
			client.RunCmd = func(ctx context.Context, name string, args []string, stdin io.Reader) (string, string, error) {
				command := args[len(args)-1]
				if name != "ssh" || !regexp.MustCompile(`^bash -s -- proof-[a-z2-7]{26}$`).MatchString(command) {
					t.Fatalf("unexpected proof command %q", command)
				}
				body, err := io.ReadAll(stdin)
				if err != nil {
					t.Fatal(err)
				}
				runtime := "runsc"
				if mode == "runc" {
					runtime = "runc"
				}
				cmd := exec.CommandContext(ctx, "bash", "-s", "--", strings.TrimPrefix(command, "bash -s -- "))
				cmd.Dir = dir
				cmd.Env = []string{"PATH=" + dir, "mode=" + mode, "runtime=" + runtime}
				cmd.Stdin = strings.NewReader(fakeProofDocker + strings.ReplaceAll(string(body), "sudo -n docker", "fake_docker"))
				out, err := cmd.CombinedOutput()
				return string(out), "private-error", err
			}
			err := ProveWorker(context.Background(), client)
			if (err == nil) != (mode == "success") || (err != nil && strings.Contains(err.Error(), "private-error")) {
				t.Fatalf("unexpected result: %v", err)
			}
			_, cleanupErr := os.Stat(dir + "/cleaned")
			if (cleanupErr == nil) != (mode != "lingering") {
				t.Fatalf("cleanup: %v", cleanupErr)
			}
			_, execErr := os.Stat(dir + "/executed")
			if (execErr == nil) != (mode == "success" || mode == "execfail" || mode == "lingering") {
				t.Fatalf("exec: %v", execErr)
			}
		})
	}
}
