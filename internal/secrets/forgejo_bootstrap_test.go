package secrets

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// importSetupAPI covers the organization, teams and scoped-token probe. The surrounding
// bootstrap tests still handle creating the users and minting tokens on the same server.
type importSetupAPI struct {
	created bool
	teams   []importTeam
	members map[int64][]string
}

func (a *importSetupAPI) handle(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	orgPath := "/api/v1/orgs/" + importOrg
	switch {
	case r.Method == http.MethodGet && path == "/api/v1/users/"+importBot:
		if !a.created {
			w.WriteHeader(http.StatusNotFound)
		} else {
			_ = json.NewEncoder(w).Encode(map[string]string{"email": importBotEmail})
		}
	case r.Method == http.MethodGet && path == orgPath:
		if !a.created {
			w.WriteHeader(http.StatusNotFound)
		} else {
			_, _ = io.WriteString(w, `{"visibility":"private"}`)
		}
	case r.Method == http.MethodPost && path == "/api/v1/admin/users/"+importBot+"/orgs":
		a.created = true
		a.teams = []importTeam{{ID: 1, Name: "Owners", Permission: "owner"}}
		a.members = map[int64][]string{1: {importBot}}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"visibility":"private"}`)
	case r.Method == http.MethodGet && path == "/api/v1/users/"+importBot+"/orgs":
		_ = json.NewEncoder(w).Encode([]map[string]string{{"username": "RiseOn"}})
	case path == orgPath+"/teams" && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(a.teams)
	case path == orgPath+"/teams" && r.Method == http.MethodPost:
		var team importTeam
		_ = json.NewDecoder(r.Body).Decode(&team)
		team.ID = int64(len(a.teams) + 1)
		a.teams = append(a.teams, team)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(team)
	case strings.HasPrefix(path, "/api/v1/teams/"):
		var id int64
		if _, err := fmt.Sscanf(path, "/api/v1/teams/%d/members", &id); err != nil {
			w.WriteHeader(http.StatusNotFound)
			break
		}
		if r.Method == http.MethodPut {
			parts := strings.Split(path, "/")
			a.members[id] = append(a.members[id], parts[len(parts)-1])
			w.WriteHeader(http.StatusNoContent)
		} else {
			users := []map[string]string{}
			for _, user := range a.members[id] {
				users = append(users, map[string]string{"login": user})
			}
			_ = json.NewEncoder(w).Encode(users)
		}
	case path == "/api/v1/repos/migrate" && r.Method == http.MethodPost &&
		r.Header.Get("Authorization") == "token tok-for-"+importBot:
		w.WriteHeader(http.StatusUnprocessableEntity)
	case path == orgPath+"/repos" && r.Method == http.MethodPost &&
		r.Header.Get("Authorization") == "token tok-for-"+importBot:
		// Scope probe of the importer token: the incomplete body is rejected after the scope check.
		w.WriteHeader(http.StatusUnprocessableEntity)
	default:
		return false
	}
	return true
}

func TestBootstrapForgejoEndToEndMockAPI(t *testing.T) {
	ctx := context.Background()
	repo := setupPrepareRepo(t)
	recipient := "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"

	// Mark wave-1 profiles as already encrypted on disk; leave wave-2 missing.
	for _, p := range Catalog(repo) {
		if p.Optional || p.Name == "spoke-cloudflared" || p.Name == "hub-hermes-env" || p.Name == "spoke-woodpecker" || p.Name == "spoke-renovate" {
			continue
		}
		body := "enc-" + p.Name
		if err := os.WriteFile(p.FilePath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	botScopes := map[string][]string{}
	oauthRedirect := ""
	versionHits := 0

	forbidden := map[string]bool{} // tokens rejected with 403 (missing scopes)
	var minted, probed []string
	var importAPI importSetupAPI
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == "/api/v1/user" || r.URL.Path == "/api/v1/orgs/"+importOrg+"/repos") {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "token ")
			mu.Lock()
			defer mu.Unlock()
			probed = append(probed, r.URL.Path+" "+tok)
			switch {
			case !strings.HasPrefix(tok, "tok-for-"):
				w.WriteHeader(http.StatusUnauthorized)
			case forbidden[tok] && r.URL.Path != "/api/v1/user":
				w.WriteHeader(http.StatusForbidden)
			default:
				_, _ = w.Write([]byte(`[]`))
			}
			return
		}
		if importAPI.handle(w, r) {
			return
		}
		user, pass, ok := r.BasicAuth()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/version":
			if !ok || user != "aitown-admin" || pass != "admin-secret-pw" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Only signed in user is allowed to call APIs."}`))
				return
			}
			mu.Lock()
			versionHits++
			hits := versionHits
			mu.Unlock()
			if hits == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"version":"11.0.2"}`))
			return

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/users":
			if !ok || user != "aitown-admin" || pass != "admin-secret-pw" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				Username string `json:"username"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Username == "reviewer-bot" {
				// Exercise idempotent 422 -> PATCH update path.
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"username":"` + body.Username + `"}`))
			return

		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/admin/users/"):
			if !ok || user != "aitown-admin" || pass != "admin-secret-pw" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/tokens"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/users/"), "/")
			botName := parts[0]
			if !ok || user != botName || len(pass) < 16 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				Scopes []string `json:"scopes"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			botScopes[botName] = slices.Clone(body.Scopes)
			minted = append(minted, botName)
			sha := "tok-for-" + botName
			if forbidden[sha] {
				sha += "-rotated"
			}
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"sha1":"` + sha + `"}`))
			return

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user/applications/oauth2":
			_, _ = w.Write([]byte(`[{"id":9,"name":"woodpecker"}]`))
			return

		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/user/applications/oauth2/9":
			w.WriteHeader(http.StatusNoContent)
			return

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/user/applications/oauth2":
			if !ok || user != "aitown-admin" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				RedirectURIs []string `json:"redirect_uris"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if len(body.RedirectURIs) > 0 {
				oauthRedirect = body.RedirectURIs[0]
			}
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"client_id":"wp-client-id","client_secret":"wp-client-sec"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// Test fake SOPS runner storing plaintexts in memory to assert zero secret leakage & exact tokens.
	storedPlain := map[string]string{}
	fakeSops := func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		if len(args) > 0 && args[0] == "-d" {
			target := filepath.Base(args[1])
			if target == "spoke-forgejo.sops.yaml" {
				return "apiVersion: v1\nkind: Secret\nmetadata:\n  name: forgejo-admin\n  namespace: forge\ntype: Opaque\nstringData:\n  username: aitown-admin\n  password: admin-secret-pw\n  email: admin@acme.test\n", "", nil
			}
			if v, ok := storedPlain[target]; ok {
				return v, "", nil
			}
			if target == "hub-credential-gateway.sops.yaml" {
				return "apiVersion: v1\nkind: Secret\ntype: Opaque\nstringData:\n  OPENAI_API_KEY: sk-mock\n", "", nil
			}
			return "apiVersion: v1\nkind: Secret\ntype: Opaque\nstringData:\n  k: v\n", "", nil
		}
		if len(args) > 0 && args[0] == "set" {
			var fields map[string]string
			if err := json.NewDecoder(stdin).Decode(&fields); err != nil {
				return "", "", err
			}
			target := "hub-hermes.sops.yaml"
			if _, ok := fields["RENOVATE_TOKEN"]; ok {
				target = "spoke-renovate.sops.yaml"
			}
			plain, err := yaml.Marshal(map[string]any{"stringData": fields})
			if err != nil {
				return "", "", err
			}
			storedPlain[target] = string(plain)
			enc := map[string]string{}
			for k := range fields {
				enc[k] = "ENC[AES256_GCM,data:mock]"
			}
			out, err := yaml.Marshal(map[string]any{"stringData": enc})
			if err != nil {
				return "", "", err
			}
			return "", "", os.WriteFile(args[2], out, 0o600)
		}
		raw, _ := io.ReadAll(stdin)
		var name string
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--filename-override" {
				name = filepath.Base(args[i+1])
			}
		}
		storedPlain[name] = string(raw)
		return "stringData:\n  token: ENC[AES256_GCM,data:mock]\nsops:\n  age:\n    - recipient: " + recipient + "\n", "", nil
	}

	// Replace httptest IPv4 host cleanly with loopback URL allowed by validForgeAPIBaseURL.
	rep, err := BootstrapForgejo(ctx, BootstrapForgejoOptions{
		Repo:                repo,
		AgeRecipient:        recipient,
		ForgeURL:            srv.URL,
		WoodpeckerURL:       "https://ci.internal.acme.test",
		RenovateGitHubToken: "ghp_readonly_test_token",
		WaitTimeout:         2 * time.Second,
		PollInterval:        10 * time.Millisecond,
		HTTPClient:          srv.Client(),
		RunSops:             fakeSops,
	})
	if err != nil {
		t.Fatalf("BootstrapForgejo failed: %v", err)
	}
	if rep.Status != "encrypted" || !rep.OAuthConfigured || len(rep.CreatedProfiles) != 3 || len(rep.BotsProvisioned) != 5 || rep.ImportOrganization != "riseon" {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if oauthRedirect != "https://ci.internal.acme.test/authorize" {
		t.Fatalf("unexpected oauth redirect URI: %q", oauthRedirect)
	}
	if !slices.Equal(botScopes["lead-bot"], []string{"read:repository", "read:issue", "write:issue", "read:user", "read:organization"}) {
		t.Fatalf("unexpected lead-bot scopes: %v", botScopes["lead-bot"])
	}
	if !slices.Equal(botScopes["engineer-bot"], []string{"read:repository", "write:repository", "write:issue", "read:user", "read:organization"}) {
		t.Fatalf("unexpected engineer-bot scopes: %v", botScopes["engineer-bot"])
	}
	if !slices.Equal(botScopes["reviewer-bot"], []string{"read:repository", "write:issue", "read:user", "read:organization"}) {
		t.Fatalf("unexpected reviewer-bot scopes: %v", botScopes["reviewer-bot"])
	}
	if !slices.Equal(botScopes["renovate-bot"], []string{"read:user", "read:organization", "read:repository", "write:repository", "write:issue"}) {
		t.Fatalf("unexpected renovate-bot scopes: %v", botScopes["renovate-bot"])
	}
	if !slices.Equal(botScopes[importBot], []string{"write:repository", "read:user", "write:organization"}) {
		t.Fatalf("unexpected importer scopes: %v", botScopes[importBot])
	}
	if !slices.Equal(importAPI.members[2], []string{"lead-bot", "reviewer-bot"}) ||
		!slices.Equal(importAPI.members[3], []string{"engineer-bot"}) ||
		!slices.Equal(importAPI.members[4], []string{"renovate-bot"}) ||
		importAPI.teams[1].Permission != "read" || importAPI.teams[2].Permission != "write" ||
		importAPI.teams[3].Name != "factory-renovate" || importAPI.teams[3].Permission != "write" {
		t.Fatalf("unexpected import teams: %+v, members: %+v", importAPI.teams, importAPI.members)
	}
	if !strings.Contains(storedPlain["hub-hermes.sops.yaml"], "tok-for-engineer-bot") ||
		!strings.Contains(storedPlain["hub-hermes.sops.yaml"], importOrgKey+": riseon") ||
		!strings.Contains(storedPlain["hub-hermes.sops.yaml"], "tok-for-"+importBot) ||
		!strings.Contains(storedPlain["spoke-woodpecker.sops.yaml"], "wp-client-sec") ||
		!strings.Contains(storedPlain["spoke-renovate.sops.yaml"], "ghp_readonly_test_token") {
		t.Fatalf("missing expected values in encrypted payloads: %+v", storedPlain)
	}
	// Verify validForgeAPIBaseURL rejects remote insecure http://.
	if _, err := validForgeAPIBaseURL("http://forge.internal.acme.test"); err == nil {
		t.Fatal("expected remote http:// Forgejo URL to be rejected")
	}

	// Idempotent rerun once all wave-2 profiles exist returns already_configured cleanly.
	rep2, err := BootstrapForgejo(ctx, BootstrapForgejoOptions{
		Repo:          repo,
		AgeRecipient:  recipient,
		ForgeURL:      srv.URL,
		WoodpeckerURL: "https://ci.internal.acme.test",
		RunSops:       fakeSops,
		Prompt:        &stubPromptIO{tty: false},
	})
	if err != nil || rep2.Status != "already_configured" {
		t.Fatalf("expected already_configured on rerun, got rep=%+v err=%v", rep2, err)
	}
	if len(probed) != 9 {
		t.Fatalf("expected both probes for all four bots plus the importer read:user probe, got %v", probed)
	}

	// Regression: 403 on engineer/reviewer tokens rotates only those bots and re-encrypts hub-hermes-env.
	mu.Lock()
	forbidden["tok-for-engineer-bot"] = true
	forbidden["tok-for-reviewer-bot"] = true
	minted = nil
	mu.Unlock()
	renovateBefore := storedPlain["spoke-renovate.sops.yaml"]
	rep3, err := BootstrapForgejo(ctx, BootstrapForgejoOptions{
		Repo:          repo,
		AgeRecipient:  recipient,
		ForgeURL:      srv.URL,
		WoodpeckerURL: "https://ci.internal.acme.test",
		RunSops:       fakeSops,
	})
	want := []string{"engineer-bot", "reviewer-bot"}
	if err != nil || rep3.Status != "encrypted" || !slices.Equal(rep3.BotsProvisioned, want) || !slices.Equal(minted, want) {
		t.Fatalf("expected rotation of %v only, got rep=%+v minted=%v err=%v", want, rep3, minted, err)
	}
	hub := storedPlain["hub-hermes.sops.yaml"]
	for _, needle := range []string{"tok-for-engineer-bot-rotated", "tok-for-reviewer-bot-rotated", "tok-for-lead-bot", "tok-for-" + importBot} {
		if !strings.Contains(hub, needle) {
			t.Fatalf("hub-hermes-env missing %s:\n%s", needle, hub)
		}
	}
	if storedPlain["spoke-renovate.sops.yaml"] != renovateBefore {
		t.Fatal("spoke-renovate must not be rewritten")
	}
}

func TestReconcileForgejoImportTokenScopeReconciliation(t *testing.T) {
	units := []string{"repo.code", "repo.issues", "repo.pulls"}
	for _, tc := range []struct {
		name          string
		userStatus    int
		orgRepoStatus int
		wantToken     string
		wantMinted    bool
	}{
		{"token with every snapshot scope is kept", http.StatusOK, http.StatusUnprocessableEntity, "stored-token", false},
		{"token without read:user is rotated", http.StatusForbidden, http.StatusUnprocessableEntity, "fresh-token", true},
		{"token without write:organization is rotated", http.StatusOK, http.StatusForbidden, "fresh-token", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			importAPI := importSetupAPI{
				created: true,
				teams: []importTeam{
					{ID: 1, Name: "Owners", Permission: "owner"},
					{ID: 2, Name: "factory-readers", Permission: "read", AllRepos: true, Units: units},
					{ID: 3, Name: "factory-engineers", Permission: "write", AllRepos: true, Units: units},
					{ID: 4, Name: "factory-renovate", Permission: "write", AllRepos: true, Units: units},
				},
				members: map[int64][]string{
					1: {importBot},
					2: {"lead-bot", "reviewer-bot"},
					3: {"engineer-bot"},
					4: {"renovate-bot"},
				},
			}
			var mintedScopes []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/migrate":
					w.WriteHeader(http.StatusUnprocessableEntity)
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user":
					w.WriteHeader(tc.userStatus)
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/orgs/"+importOrg+"/repos":
					w.WriteHeader(tc.orgRepoStatus)
				case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/admin/users/"+importBot:
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/users/"+importBot+"/tokens":
					var body struct {
						Scopes []string `json:"scopes"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					mintedScopes = body.Scopes
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{"sha1":"fresh-token"}`)
				default:
					if !importAPI.handle(w, r) {
						w.WriteHeader(http.StatusNotFound)
					}
				}
			}))
			defer srv.Close()

			token, err := reconcileForgejoImport(context.Background(), srv.Client(), srv.URL, "aitown-admin", "admin-secret-pw", "stored-token")
			if err != nil {
				t.Fatalf("reconcileForgejoImport: %v", err)
			}
			if token != tc.wantToken {
				t.Fatalf("token = %q, want %q", token, tc.wantToken)
			}
			if tc.wantMinted {
				if !slices.Equal(mintedScopes, []string{"write:repository", "read:user", "write:organization"}) {
					t.Fatalf("unexpected minted importer scopes: %v", mintedScopes)
				}
			} else if mintedScopes != nil {
				t.Fatalf("a valid importer token must not be re-minted, got scopes %v", mintedScopes)
			}
		})
	}
}

func TestReconcileForgejoImportRejectsRenovateBotAdmin(t *testing.T) {
	importAPI := importSetupAPI{
		created: true,
		teams:   []importTeam{{ID: 1, Name: "Owners", Permission: "owner"}},
		members: map[int64][]string{1: {importBot, "renovate-bot"}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !importAPI.handle(w, r) {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	_, err := reconcileForgejoImport(context.Background(), srv.Client(), srv.URL, "aitown-admin", "admin-secret-pw", "")
	if err == nil || !strings.Contains(err.Error(), "renovate-bot") || !strings.Contains(err.Error(), "administrative access") {
		t.Fatalf("expected renovate-bot admin rejection, got %v", err)
	}
}

func TestBootstrapForgejoRealSops(t *testing.T) {
	if _, err := exec.LookPath("sops"); err != nil {
		t.Skip("sops unavailable")
	}
	if _, err := exec.LookPath("age-keygen"); err != nil {
		t.Skip("age-keygen unavailable")
	}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	if out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("age-keygen failed: %v (%s)", err, string(out))
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	kb, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	recipient := ""
	for _, line := range strings.Split(string(kb), "\n") {
		if strings.HasPrefix(line, "# public key: ") {
			recipient = strings.TrimSpace(strings.TrimPrefix(line, "# public key: "))
		}
	}
	repo := setupPrepareRepo(t)
	if _, err := PrepareProfiles(context.Background(), nil, PrepareOptions{Repo: repo, Bootstrap: true}, recipient, validBootstrapValues()); err != nil {
		t.Fatalf("wave-1 PrepareProfiles failed: %v", err)
	}

	var importAPI importSetupAPI
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if importAPI.handle(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/version":
			_, _ = w.Write([]byte(`{"version":"11.0.2"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/users":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/tokens"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/users/"), "/")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"sha1":"real-sops-tok-` + parts[0] + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/user/applications/oauth2":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"client_id":"wp-cid","client_secret":"wp-csec"}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	rep, err := BootstrapForgejo(context.Background(), BootstrapForgejoOptions{
		Repo:          repo,
		AgeRecipient:  recipient,
		ForgeURL:      srv.URL,
		WoodpeckerURL: "https://ci.internal.acme.test",
		HTTPClient:    srv.Client(),
		Prompt:        &stubPromptIO{tty: true, secrets: []string{"ghp_real_sops"}},
	})
	if err != nil {
		t.Fatalf("real SOPS BootstrapForgejo failed: %v", err)
	}
	if rep.Status != "encrypted" || len(rep.CreatedProfiles) != 3 {
		t.Fatalf("unexpected real SOPS report: %+v", rep)
	}
}

func TestWaitForForgejoReadyAuthAndDiagnostics(t *testing.T) {
	var mu sync.Mutex
	authedHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/version" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "aitown-admin" || pass != "admin-secret-pw" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Only signed in user is allowed to call APIs."}`))
			return
		}
		mu.Lock()
		authedHits++
		hits := authedHits
		mu.Unlock()
		if hits == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"version":"10.0.1"}`))
	}))
	defer srv.Close()

	if err := waitForForgejoReady(context.Background(), srv.Client(), srv.URL, "aitown-admin", "admin-secret-pw", time.Second, 5*time.Millisecond); err != nil {
		t.Fatalf("expected waitForForgejoReady with Basic Auth to succeed, got %v", err)
	}

	err := waitForForgejoReady(context.Background(), srv.Client(), srv.URL, "", "", 25*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "last HTTP status 403") {
		t.Fatalf("expected timeout error reporting last HTTP status 403, got %v", err)
	}
}
