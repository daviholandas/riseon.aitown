package githubintegration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// APIBaseURL is the only endpoint the production client talks to.
	APIBaseURL = "https://api.github.com"

	apiVersion       = "2022-11-28"
	userAgent        = "aitown-cli"
	maxResponseBytes = 2 << 20
	pageSize         = 100
	maxPages         = 10
)

// Client performs read-only GitHub App metadata discovery. It only issues GET requests and never follows redirects.
type Client struct {
	base *url.URL
	http *http.Client
	now  func() time.Time
}

// NewClient returns the production client, fixed to https://api.github.com.
func NewClient() *Client {
	return newClient(APIBaseURL, &http.Client{Timeout: 20 * time.Second})
}

// NewClientForTesting points the client at a test server. Production code and the CLI never call it: there is no
// flag, environment variable or config key that changes the GitHub endpoint.
func NewClientForTesting(baseURL string, httpClient *http.Client, now func() time.Time) *Client {
	c := newClient(baseURL, httpClient)
	if now != nil {
		c.now = now
	}
	return c
}

func newClient(baseURL string, hc *http.Client) *Client {
	u, _ := url.Parse(baseURL)
	clone := *hc
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: u, http: &clone, now: time.Now}
}

// App is the verified GitHub App identity.
type App struct {
	ID         int64  `json:"id"`
	Slug       string `json:"slug"`
	Name       string `json:"name"`
	OwnerLogin string `json:"owner_login"`
}

// Installation is one installation of the App on a user or organization account.
type Installation struct {
	ID                  int64             `json:"id"`
	AccountLogin        string            `json:"account"`
	AccountType         string            `json:"account_type"`
	RepositorySelection string            `json:"repository_selection"`
	Permissions         map[string]string `json:"permissions"`
	Suspended           bool              `json:"suspended"`
}

// Eligible returns nil when the installation can serve private imports: active, limited to selected repositories, and
// granting Contents: read or write. Unrelated extra grants are not rejected: the credential gateway always mints
// installation tokens reduced to Contents: read, whatever the installation grants (see Warnings).
func (i Installation) Eligible() error {
	switch {
	case i.Suspended:
		return errors.New("installation is suspended")
	case i.RepositorySelection != "selected":
		return errors.New("installation grants access to all repositories; reinstall with only selected repositories")
	case i.Permissions["contents"] != "read" && i.Permissions["contents"] != "write":
		return errors.New("installation does not grant Contents: read")
	}
	return nil
}

// Warnings lists non-blocking advice for an eligible installation: broader grants than the import needs. A dedicated
// read-only App is recommended, but an existing App is never refused for this.
func (i Installation) Warnings() []string {
	var broad []string
	for name, level := range i.Permissions {
		if level == "write" || level == "admin" {
			broad = append(broad, name)
		}
	}
	if len(broad) == 0 {
		return nil
	}
	sort.Strings(broad)
	return []string{"the App also holds write or admin grants (" + strings.Join(broad, ", ") + "); the credential gateway only ever uses Contents: read tokens, but a dedicated read-only App is recommended"}
}

type rawAccount struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// VerifyApp calls GET /app with the signed App JWT and checks that the key belongs to the given App id.
func (c *Client) VerifyApp(ctx context.Context, appID string, key *PrivateKey) (App, error) {
	var raw struct {
		ID    int64      `json:"id"`
		Slug  string     `json:"slug"`
		Name  string     `json:"name"`
		Owner rawAccount `json:"owner"`
	}
	if err := c.get(ctx, appID, key, "/app", nil, &raw); err != nil {
		return App{}, err
	}
	if strconv.FormatInt(raw.ID, 10) != appID {
		return App{}, errors.New("GitHub reports a different App id than the one supplied")
	}
	return App{ID: raw.ID, Slug: raw.Slug, Name: raw.Name, OwnerLogin: raw.Owner.Login}, nil
}

// ListInstallations pages through GET /app/installations (100 per page, at most 1000 installations).
func (c *Client) ListInstallations(ctx context.Context, appID string, key *PrivateKey) ([]Installation, error) {
	var out []Installation
	for page := 1; page <= maxPages; page++ {
		var raw []struct {
			ID                  int64             `json:"id"`
			AppID               int64             `json:"app_id"`
			Account             rawAccount        `json:"account"`
			RepositorySelection string            `json:"repository_selection"`
			Permissions         map[string]string `json:"permissions"`
			SuspendedAt         *string           `json:"suspended_at"`
		}
		q := url.Values{"per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}}
		if err := c.get(ctx, appID, key, "/app/installations", q, &raw); err != nil {
			return nil, err
		}
		for _, r := range raw {
			if r.ID <= 0 || r.Account.Login == "" || strconv.FormatInt(r.AppID, 10) != appID {
				continue
			}
			out = append(out, Installation{
				ID: r.ID, AccountLogin: r.Account.Login, AccountType: r.Account.Type,
				RepositorySelection: r.RepositorySelection, Permissions: r.Permissions, Suspended: r.SuspendedAt != nil,
			})
		}
		if len(raw) < pageSize {
			sort.Slice(out, func(a, b int) bool {
				return strings.ToLower(out[a].AccountLogin) < strings.ToLower(out[b].AccountLogin)
			})
			return out, nil
		}
	}
	return nil, fmt.Errorf("the App has more than %d installations; remove unused installations and retry", maxPages*pageSize)
}

func (c *Client) get(ctx context.Context, appID string, key *PrivateKey, path string, query url.Values, out any) error {
	jwt, err := key.AppJWT(appID, c.now())
	if err != nil {
		return err
	}
	u := *c.base
	u.Path = strings.TrimRight(c.base.Path, "/") + path
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return errors.New("could not build the GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// url.Error would repeat the URL and transport detail; report only the class of failure.
		return errors.New("could not reach the GitHub API (network or TLS error)")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return describeStatus(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return errors.New("unexpected GitHub API response (unreadable or too large)")
	}
	if json.Unmarshal(body, out) != nil {
		return errors.New("unexpected GitHub API response (not the expected JSON)")
	}
	return nil
}

func describeStatus(status int) error {
	switch {
	case status == http.StatusUnauthorized:
		return errors.New("GitHub rejected the App JWT (HTTP 401): check the App id, that the private key belongs to this App, and the workstation clock")
	case status == http.StatusForbidden || status == http.StatusTooManyRequests:
		return fmt.Errorf("GitHub refused the request (HTTP %d): rate limited or App access restricted; retry later", status)
	case status == http.StatusNotFound:
		return errors.New("GitHub returned HTTP 404: the App does not exist or is not visible to this key")
	case status >= 300 && status < 400:
		return fmt.Errorf("GitHub answered with a redirect (HTTP %d), which is never followed", status)
	case status >= 500:
		return fmt.Errorf("GitHub API error (HTTP %d); retry later", status)
	default:
		return fmt.Errorf("unexpected GitHub API status HTTP %d", status)
	}
}

// AmbiguousError is returned by SelectInstallation when several eligible installations exist and none was chosen.
type AmbiguousError struct{ Accounts []string }

func (e *AmbiguousError) Error() string {
	return "several installations are eligible; choose one with --installation-account (" + strings.Join(e.Accounts, ", ") + ")"
}

// SelectInstallation picks one installation. A non-empty account (case-insensitive login) or non-zero id selects
// explicitly; with neither, exactly one eligible installation is chosen and several give *AmbiguousError. An explicitly
// chosen ineligible installation is an error naming the reason.
func SelectInstallation(all []Installation, account string, id int64) (Installation, error) {
	if account != "" && id != 0 {
		return Installation{}, errors.New("choose the installation by account or by id, not both")
	}
	if account != "" || id != 0 {
		for _, inst := range all {
			if (account != "" && strings.EqualFold(inst.AccountLogin, account)) || (id != 0 && inst.ID == id) {
				if err := inst.Eligible(); err != nil {
					return Installation{}, fmt.Errorf("installation for account %s cannot be used: %w", inst.AccountLogin, err)
				}
				return inst, nil
			}
		}
		return Installation{}, errors.New("the App has no installation matching the requested account or id")
	}
	var eligible []Installation
	for _, inst := range all {
		if inst.Eligible() == nil {
			eligible = append(eligible, inst)
		}
	}
	switch len(eligible) {
	case 0:
		if len(all) == 0 {
			return Installation{}, errors.New("the App is not installed on any account; install it on an account with selected repositories and Contents: read, then retry")
		}
		return Installation{}, errors.New("no installation is usable: each needs selected repositories only, Contents: read or write, and must be active")
	case 1:
		return eligible[0], nil
	}
	accounts := make([]string, len(eligible))
	for i, inst := range eligible {
		accounts[i] = inst.AccountLogin
	}
	return Installation{}, &AmbiguousError{Accounts: accounts}
}
