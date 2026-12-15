// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// VaultRef is a field of a secret in Vault's KV engine.
type VaultRef struct {
	Path string `yaml:"path"` // in the engine, such as datalink/pm-200
	Key  string `yaml:"key"`
}

// Vault reads secrets from a KV version 2 engine of HashiCorp Vault or
// OpenBao.
type Vault struct {
	Address string // such as https://vault:8200
	Mount   string // the engine's path
	// Token is a token, such as one Vault Agent keeps in a file. If it is
	// empty, DataLink logs in with the Kubernetes service account.
	Token     Secret
	Role      string // of the Kubernetes login
	AuthMount string // the Kubernetes auth method's path
	JWTFile   string // the service account token
	Client    *http.Client
	Log       *slog.Logger // for the last values in use while Vault can not be reached

	mu    sync.Mutex // of the cache
	cache map[string]cached
	// asking makes one request to Vault at a time, and guards the token.
	asking  sync.Mutex
	token   string // of the Kubernetes login
	expires time.Time
	forced  time.Time // of the last login a refusal caused
}

type cached struct {
	data map[string]any
	err  error // instead of data, if Vault gave none
	at   time.Time
}

const (
	// cacheFor is how long a secret is used before Vault is asked again,
	// so that a rotated secret is used within it.
	cacheFor = time.Minute
	// retryAfter is how long the last data is used without asking while
	// Vault can not be reached.
	retryAfter = 10 * time.Second
	// reloginAfter is the least time between logins that refusals cause.
	// Each leaves a token in Vault until it expires, and if the token can
	// not look itself up, a path the policy refuses causes them.
	reloginAfter = 5 * time.Minute
)

var vault atomic.Pointer[Vault]

// UseVault sets where secrets with a vault reference come from.
func UseVault(v *Vault) { vault.Store(v) }

// unreachable is an error of a request that Vault did not answer, or
// answered with a server error or its rate limit.
type unreachable struct{ error }

func (e unreachable) Unwrap() error { return e.error }

func (v *Vault) read(ref VaultRef) (string, error) {
	c, ok := v.cached(ref.Path)
	switch {
	case ok && time.Since(c.at) < cacheFor:
	case ok && c.err == nil:
		// A reader with data never waits: Vault is asked apart, and the
		// next read gets the answer, so the last data stays in use while
		// Vault hangs.
		if v.asking.TryLock() {
			go func() {
				defer v.asking.Unlock()
				v.refresh(ref.Path)
			}()
		}
	default:
		v.asking.Lock()
		c = v.refresh(ref.Path)
		v.asking.Unlock()
	}
	return c.field(ref)
}

func (v *Vault) cached(path string) (cached, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	c, ok := v.cache[path]
	return c, ok
}

// refresh reads the secret again, unless a request that ended meanwhile
// did. v.asking is held.
func (v *Vault) refresh(path string) cached {
	c, ok := v.cached(path)
	if ok && time.Since(c.at) < cacheFor {
		return c
	}
	data, err := v.fetch(path)
	var down unreachable
	switch {
	case err == nil:
		c = cached{data: data, at: time.Now()}
	case ok && c.err == nil && errors.As(err, &down):
		// The last data stays in use, and Vault is asked again later.
		c.at = time.Now().Add(retryAfter - cacheFor)
		if v.Log != nil {
			v.Log.Warn("the last value of a secret from Vault stays in use", "path", path, "error", err)
		}
	default:
		// The error stands until Vault is asked again, so that a path
		// the policy refuses does not cost a request, and a login, on
		// each read.
		c = cached{err: err, at: time.Now().Add(retryAfter - cacheFor)}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.cache == nil {
		v.cache = map[string]cached{}
	}
	v.cache[path] = c
	return c
}

func (c cached) field(ref VaultRef) (string, error) {
	if c.err != nil {
		return "", c.err
	}
	s, ok := c.data[ref.Key].(string)
	if !ok {
		return "", fmt.Errorf("vault: the secret %s has no text in %s", ref.Path, ref.Key)
	}
	return s, nil
}

// fetch reads the latest version of the secret at path.
func (v *Vault) fetch(path string) (map[string]any, error) {
	for again := true; ; again = false {
		token, err := v.login()
		if err != nil {
			return nil, err
		}
		var body struct {
			Data struct {
				Data map[string]any `json:"data"`
			} `json:"data"`
		}
		status, err := v.do(http.MethodGet, "/v1/"+escapePath(v.Mount)+"/data/"+escapePath(path), token, nil, &body)
		switch {
		case status == http.StatusForbidden && again && v.Token == (Secret{}) && time.Since(v.forced) >= reloginAfter && !v.valid(token):
			// The login's token expired or was revoked. A refusal of a
			// path the policy does not allow needs no new login.
			v.token, v.forced = "", time.Now()
			continue
		case err != nil:
			return nil, fmt.Errorf("vault: reading %s: %w", path, err)
		}
		return body.Data.Data, nil
	}
}

// valid tells whether Vault takes the token. The default policy allows a
// token to look itself up; a role without it gets false.
func (v *Vault) valid(token string) bool {
	status, _ := v.do(http.MethodGet, "/v1/auth/token/lookup-self", token, nil, &struct{}{})
	return status != http.StatusForbidden
}

// login gives the token, and logs in with Kubernetes if there is none.
func (v *Vault) login() (string, error) {
	if v.Token != (Secret{}) {
		token, err := v.Token.Read()
		if err != nil {
			return "", fmt.Errorf("vault token: %w", err)
		}
		return token, nil
	}
	if v.token != "" && time.Now().Before(v.expires) {
		return v.token, nil
	}
	jwt, err := os.ReadFile(v.JWTFile)
	if err != nil {
		return "", fmt.Errorf("vault: the service account token: %w", err)
	}
	var body struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int64  `json:"lease_duration"` // seconds; 0 for none
		} `json:"auth"`
	}
	login, _ := json.Marshal(map[string]string{"role": v.Role, "jwt": strings.TrimSpace(string(jwt))})
	if _, err := v.do(http.MethodPost, "/v1/auth/"+escapePath(v.AuthMount)+"/login", "", login, &body); err != nil {
		return "", fmt.Errorf("vault: logging in as %s: %w", v.Role, err)
	}
	if body.Auth.ClientToken == "" {
		return "", errors.New("vault: the login gave no token")
	}
	// A new login after two thirds of the lease, before the token expires.
	lease := time.Duration(body.Auth.LeaseDuration) * time.Second * 2 / 3
	if lease <= 0 {
		lease = time.Hour
	}
	v.token, v.expires = body.Auth.ClientToken, time.Now().Add(lease)
	return v.token, nil
}

// do sends the request and decodes the answer into out. The status is 0 if
// there is none.
func (v *Vault) do(method, path, token string, body []byte, out any) (int, error) {
	req, err := http.NewRequest(method, strings.TrimSuffix(v.Address, "/")+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	// Go would send the token along to wherever a redirect points.
	client := *v.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return 0, unreachable{err}
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, unreachable{err}
	}
	if resp.StatusCode != http.StatusOK {
		// Vault's errors, such as "permission denied", name no secrets.
		var e struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(b, &e)
		// They can span lines, such as "2 errors occurred:\n\t* permission denied".
		err := fmt.Errorf("status %d %s", resp.StatusCode, strings.Join(strings.Fields(strings.Join(e.Errors, " ")), " "))
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			return resp.StatusCode, unreachable{err}
		}
		return resp.StatusCode, err
	}
	return resp.StatusCode, json.Unmarshal(b, out)
}

// escapePath escapes each segment of a path.
func escapePath(path string) string {
	segments := strings.Split(path, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return strings.Join(segments, "/")
}

// CheckVaultRef tells whether the reference is a path of segments and a
// key.
func CheckVaultRef(ref VaultRef) error {
	for _, s := range strings.Split(ref.Path, "/") {
		if s == "" || s == "." || s == ".." {
			return fmt.Errorf("vault path %q must be segments split by single slashes", ref.Path)
		}
	}
	if ref.Key == "" {
		return fmt.Errorf("vault path %q needs a key", ref.Path)
	}
	return nil
}
