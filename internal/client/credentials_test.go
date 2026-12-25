// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testID     = "svc_0123456789abcdef0123456789abcdef"
	testSecret = "test-secret-never-leaks"
)

type skillRequest struct {
	method, token, ifMatch, ifNoneMatch, body string
}

// fakeAPI is a synthetic gateway with the token route, the workspace route and a skill route.
type fakeAPI struct {
	server *httptest.Server
	hits   atomic.Int32

	mu            sync.Mutex
	workspace     string            // selected by tokens minted from now on
	lifetime      int64             // expires_in of minted tokens
	tokens        map[string]string // valid bearer token to workspace
	exchanges     int
	reject        int // the next valid skill requests get 401 and revoke their token
	skillStatus   int
	skillDrop     bool
	skills        []skillRequest
	tokenStatus   int
	tokenBody     string
	tokenDrop     bool
	tokenRedirect string
	gate          chan struct{} // when set, token requests wait for it after arrived is signalled
	arrived       chan struct{}
	delay         time.Duration // added to every token response
	failNew       bool          // tokens minted from now on fail the workspace check
	poisoned      map[string]bool
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{workspace: "ws-123", lifetime: 3600, tokens: map[string]string{}, poisoned: map[string]bool{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeAPI) client(t *testing.T) *Client {
	t.Helper()
	c, err := NewClientCredentials(f.server.URL, testID, testSecret)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fakeAPI) set(change func(*fakeAPI)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// counts returns the token exchanges and the skill requests seen so far.
func (f *fakeAPI) counts() (int, []skillRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exchanges, append([]skillRequest(nil), f.skills...)
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	switch r.URL.Path {
	case "/api/v1alpha1/oauth/token":
		f.token(w, r)
	case "/api/v1alpha1/workspace":
		f.mu.Lock()
		ws, ok := f.tokens[bearerOf(r)]
		poisoned := f.poisoned[bearerOf(r)]
		f.mu.Unlock()
		if !ok {
			writeJSON(w, http.StatusUnauthorized, `{"code":"unauthenticated"}`)
			return
		}
		if poisoned {
			writeJSON(w, http.StatusServiceUnavailable, `{"code":"unavailable"}`)
			return
		}
		writeJSON(w, http.StatusOK, fmt.Sprintf(`{"id":%q,"slug":"example"}`, ws))
	default:
		f.skill(w, r)
	}
}

func (f *fakeAPI) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	gate, arrived, delay := f.gate, f.arrived, f.delay
	f.mu.Unlock()
	if arrived != nil {
		arrived <- struct{}{}
	}
	if gate != nil {
		<-gate
	}
	time.Sleep(delay)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exchanges++
	switch {
	case f.tokenRedirect != "":
		http.Redirect(w, r, f.tokenRedirect, http.StatusFound)
		return
	case f.tokenDrop:
		hijackClose(w)
		return
	case f.tokenStatus != 0:
		w.WriteHeader(f.tokenStatus)
		_, _ = io.WriteString(w, f.tokenBody)
		return
	}
	_ = r.ParseForm()
	user, pass, ok := r.BasicAuth()
	if !ok || user != testID || pass != testSecret || r.Method != http.MethodPost || len(r.PostForm) != 1 || r.PostForm.Get("grant_type") != "client_credentials" {
		writeJSON(w, http.StatusUnauthorized, `{"error":"invalid_client","ref":"ref-token"}`)
		return
	}
	token := fmt.Sprintf("bws_%d", f.exchanges)
	f.tokens[token] = f.workspace
	f.poisoned[token] = f.failNew
	writeJSON(w, http.StatusOK, fmt.Sprintf(`{"access_token":%q,"token_type":"Bearer","expires_in":%d,"scope":"workspace.terraform"}`, token, f.lifetime))
}

func (f *fakeAPI) skill(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	token := bearerOf(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.skills = append(f.skills, skillRequest{method: r.Method, token: token, ifMatch: r.Header.Get("If-Match"), ifNoneMatch: r.Header.Get("If-None-Match"), body: string(body)})
	if _, valid := f.tokens[token]; !valid {
		writeJSON(w, http.StatusUnauthorized, `{"code":"unauthenticated"}`)
		return
	}
	if f.reject > 0 {
		f.reject--
		delete(f.tokens, token)
		writeJSON(w, http.StatusUnauthorized, `{"code":"unauthenticated"}`)
		return
	}
	switch {
	case f.skillDrop:
		hijackClose(w)
	case f.skillStatus != 0:
		w.WriteHeader(f.skillStatus)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("ETag", `"sk-1:1"`)
		writeJSON(w, http.StatusOK, `{"id":"sk-1","name":"review","revision":1,"read_only":false,"spec":{"description":"Review","body":"Check the change."}}`)
	}
}

func bearerOf(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func hijackClose(w http.ResponseWriter) {
	conn, _, _ := w.(http.Hijacker).Hijack()
	_ = conn.Close()
}

// receive waits for a signal or fails the test after 5 seconds, so a missed signal cannot hang the run.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a signal")
		var zero T
		return zero
	}
}

// cachedToken returns the token the client currently holds.
func cachedToken(c *Client) string {
	c.credentials.mu.Lock()
	defer c.credentials.mu.Unlock()
	return c.credentials.token
}

// forceRenewal marks the cached token as due without waiting for its lifetime.
func forceRenewal(c *Client) {
	c.credentials.mu.Lock()
	defer c.credentials.mu.Unlock()
	c.credentials.renewAt = time.Time{}
}

var testSpec = Spec{Description: "Review", Body: "Check the change."}

func TestNewClientCredentialsValidation(t *testing.T) {
	cases := []struct {
		name, origin, id, secret string
		want                     error
		text                     string
	}{
		{"uppercase id", "https://gateway.example", "svc_0123456789ABCDEF0123456789abcdef", "s", ErrInvalidClientID, ""},
		{"short id not echoed", "https://gateway.example", "svc_bws-secret-looking", "s", ErrInvalidClientID, ""},
		{"empty secret", "https://gateway.example", testID, "", ErrMissingSecret, ""},
		{"plain HTTP", "http://gateway.example", testID, "s", nil, "HTTPS required outside loopback"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewClientCredentials(tc.origin, tc.id, tc.secret)
			if err == nil {
				t.Fatal("NewClientCredentials() succeeded")
			}
			if tc.want != nil && !errors.Is(err, tc.want) || tc.want == nil && err.Error() != tc.text {
				t.Fatalf("NewClientCredentials() error = %v, want %v or %q", err, tc.want, tc.text)
			}
			if strings.Contains(err.Error(), "bws-secret") {
				t.Fatalf("error %q echoes the client ID", err)
			}
		})
	}
	if _, err := New("http://gateway.example", "bws_token"); err == nil || err.Error() != "HTTPS required outside loopback" {
		t.Fatalf("New() error = %v, want the HTTPS message", err)
	}
	if _, err := New("https://gateway.example", ""); err == nil || err.Error() != "expected a bearer token" {
		t.Fatalf("New() error = %v, want the token message", err)
	}
}

func TestConcurrentCallersShareOneRenewal(t *testing.T) {
	api := newFakeAPI(t)
	c := api.client(t)
	ctx := context.Background()
	run := func() {
		var wg sync.WaitGroup
		errs := make(chan error, 20)
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := c.Workspace(ctx)
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("Workspace() error = %v", err)
			}
		}
	}
	run()
	if n, _ := api.counts(); n != 1 {
		t.Fatalf("exchanges = %d, want 1", n)
	}
	api.set(func(f *fakeAPI) { f.tokens = map[string]string{} })
	run()
	if n, _ := api.counts(); n != 2 {
		t.Fatalf("exchanges after revocation = %d, want 2", n)
	}
}

func TestDueTokenIsRenewedBeforeUse(t *testing.T) {
	api := newFakeAPI(t)
	c := api.client(t)
	ctx := context.Background()
	if _, err := c.BindOrganization(ctx); err != nil {
		t.Fatal(err)
	}
	forceRenewal(c)
	if _, err := c.Workspace(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := api.counts(); n != 2 {
		t.Fatalf("exchanges = %d, want 2", n)
	}
}

func TestUnauthorizedRetriesOnceWithIdenticalRequest(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, method string
		call         func(*BoundClient) error
	}{
		{"get", http.MethodGet, func(b *BoundClient) error { _, err := b.Get(ctx, "review"); return err }},
		{"create", http.MethodPut, func(b *BoundClient) error { _, err := b.Create(ctx, "review", testSpec); return err }},
		{"update", http.MethodPut, func(b *BoundClient) error {
			_, err := b.Update(ctx, "review", `"sk-1:1"`, testSpec)
			return err
		}},
		{"delete", http.MethodDelete, func(b *BoundClient) error { return b.Delete(ctx, "review", `"sk-1:1"`) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			bound, err := api.client(t).BindOrganization(ctx)
			if err != nil {
				t.Fatal(err)
			}
			api.set(func(f *fakeAPI) { f.reject = 1 })
			if err := tc.call(bound); err != nil {
				t.Fatalf("call error = %v", err)
			}
			exchanges, skills := api.counts()
			if exchanges != 2 || len(skills) != 2 {
				t.Fatalf("exchanges = %d, skill requests = %d; want 2 and 2", exchanges, len(skills))
			}
			first, second := skills[0], skills[1]
			if first.token == second.token || first.method != tc.method || second.method != tc.method ||
				first.ifMatch != second.ifMatch || first.ifNoneMatch != second.ifNoneMatch || first.body != second.body {
				t.Fatalf("retry differs: %+v then %+v", first, second)
			}
			if tc.method == http.MethodPut && second.body == "" {
				t.Fatal("retry lost its body")
			}
		})
	}
}

func TestSecondUnauthorizedIsAnError(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI(t)
	bound, err := api.client(t).BindOrganization(ctx)
	if err != nil {
		t.Fatal(err)
	}
	api.set(func(f *fakeAPI) { f.reject = 2 })
	_, err = bound.Create(ctx, "review", testSpec)
	var problem *APIError
	if !errors.As(err, &problem) || problem.Status != http.StatusUnauthorized {
		t.Fatalf("Create() error = %v, want HTTP 401", err)
	}
	if exchanges, skills := api.counts(); exchanges != 2 || len(skills) != 2 {
		t.Fatalf("exchanges = %d, skill requests = %d; want 2 and 2", exchanges, len(skills))
	}
}

func TestStaticClientNeverRenews(t *testing.T) {
	api := newFakeAPI(t)
	c, err := New(api.server.URL, "bws_static")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Workspace(context.Background())
	var problem *APIError
	if !errors.As(err, &problem) || problem.Status != http.StatusUnauthorized {
		t.Fatalf("Workspace() error = %v, want HTTP 401", err)
	}
	if exchanges, _ := api.counts(); exchanges != 0 || api.hits.Load() != 1 {
		t.Fatalf("exchanges = %d, requests = %d; want 0 and 1", exchanges, api.hits.Load())
	}
}

func TestNonRetryableFailuresSendOnce(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		status int
		drop   bool
	}{
		{"403", http.StatusForbidden, false},
		{"412", http.StatusPreconditionFailed, false},
		{"503", http.StatusServiceUnavailable, false},
		{"dropped connection", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			bound, err := api.client(t).BindOrganization(ctx)
			if err != nil {
				t.Fatal(err)
			}
			api.set(func(f *fakeAPI) { f.skillStatus, f.skillDrop = tc.status, tc.drop })
			if _, err := bound.Create(ctx, "review", testSpec); err == nil {
				t.Fatal("Create() succeeded")
			}
			if exchanges, skills := api.counts(); exchanges != 1 || len(skills) != 1 {
				t.Fatalf("exchanges = %d, skill requests = %d; want 1 and 1", exchanges, len(skills))
			}
		})
	}
}

func TestRenewedTokenForAnotherWorkspaceNeverWrites(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, expected string
		want           error
	}{
		{"first workspace", "", ErrOrganizationChanged},
		{"pinned workspace", "ws-123", ErrOrganizationMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			c := api.client(t)
			c.ExpectOrganization(tc.expected)
			bound, err := c.BindOrganization(ctx)
			if err != nil {
				t.Fatal(err)
			}
			api.set(func(f *fakeAPI) { f.workspace, f.reject = "ws-456", 1 })
			if _, err := bound.Create(ctx, "review", testSpec); !errors.Is(err, tc.want) {
				t.Fatalf("Create() error = %v, want %v", err, tc.want)
			}
			if _, skills := api.counts(); len(skills) != 1 {
				t.Fatalf("skill requests = %d, want only the rejected one", len(skills))
			}
		})
	}
}

func TestCancelledCallerDoesNotFailOthers(t *testing.T) {
	api := newFakeAPI(t)
	c := api.client(t)
	ctx := context.Background()
	if _, err := c.Workspace(ctx); err != nil {
		t.Fatal(err)
	}
	expireToken(c) // the renewal must succeed, not fall back to the cached token
	gate, arrived := make(chan struct{}), make(chan struct{}, 10)
	api.set(func(f *fakeAPI) { f.gate, f.arrived = gate, arrived })
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	cancelled, cancel := context.WithCancel(ctx)
	first := make(chan error, 1)
	go func() {
		_, err := c.Workspace(cancelled)
		first <- err
	}()
	receive(t, arrived) // the renewal is now blocked at the token route
	second := make(chan error, 1)
	go func() {
		_, err := c.Workspace(ctx)
		second <- err
	}()
	time.Sleep(100 * time.Millisecond) // let B join the blocked renewal before A gives up
	cancel()
	var renewal *RenewalError
	if err := receive(t, first); !errors.Is(err, context.Canceled) || !errors.As(err, &renewal) {
		t.Fatalf("cancelled Workspace() error = %v, want RenewalError wrapping context.Canceled", err)
	}
	release()
	if err := receive(t, second); err != nil {
		t.Fatalf("other Workspace() error = %v", err)
	}
	if n, _ := api.counts(); n != 2 {
		t.Fatalf("exchanges = %d, want 2", n)
	}
}

func TestRenewalDeadlineMeasuredBeforeExchange(t *testing.T) {
	const delay, tolerance = 300 * time.Millisecond, 100 * time.Millisecond
	cases := []struct {
		lifetime int64
		margin   time.Duration
	}{{3600, 5 * time.Minute}, {100, 10 * time.Second}}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("lifetime %d", tc.lifetime), func(t *testing.T) {
			api := newFakeAPI(t)
			api.set(func(f *fakeAPI) { f.lifetime, f.delay = tc.lifetime, delay })
			c := api.client(t)
			before := time.Now()
			if _, err := c.Workspace(context.Background()); err != nil {
				t.Fatal(err)
			}
			c.credentials.mu.Lock()
			renewAt := c.credentials.renewAt
			c.credentials.mu.Unlock()
			want := before.Add(time.Duration(tc.lifetime)*time.Second - tc.margin)
			if skew := renewAt.Sub(want); skew < 0 || skew > tolerance {
				t.Fatalf("renewAt is %v from the deadline measured before the exchange, want 0 to %v", skew, tolerance)
			}
		})
	}
}

// expireToken moves the hard expiry of the cached token into the past.
func expireToken(c *Client) {
	c.credentials.mu.Lock()
	defer c.credentials.mu.Unlock()
	c.credentials.expiresAt = time.Now().Add(-time.Second)
}

// endBackoff lets the next call attempt a renewal again.
func endBackoff(c *Client) {
	c.credentials.mu.Lock()
	defer c.credentials.mu.Unlock()
	c.credentials.retryAt = time.Now().Add(-time.Second)
}

func TestFailedEarlyRenewalKeepsUnexpiredToken(t *testing.T) {
	ctx := context.Background()
	t.Run("transient failure uses the cached token and backs off", func(t *testing.T) {
		api := newFakeAPI(t)
		c := api.client(t)
		if _, err := c.BindOrganization(ctx); err != nil {
			t.Fatal(err)
		}
		api.set(func(f *fakeAPI) { f.tokenStatus = http.StatusServiceUnavailable })
		forceRenewal(c)
		if _, err := c.Workspace(ctx); err != nil {
			t.Fatalf("Workspace() error = %v, want the cached token", err)
		}
		if n, _ := api.counts(); n != 2 {
			t.Fatalf("exchanges = %d, want 2", n)
		}
		if _, err := c.Workspace(ctx); err != nil {
			t.Fatal(err)
		}
		if n, _ := api.counts(); n != 2 {
			t.Fatalf("exchanges during back-off = %d, want 2", n)
		}
		endBackoff(c)
		if _, err := c.Workspace(ctx); err != nil {
			t.Fatal(err)
		}
		if n, _ := api.counts(); n != 3 {
			t.Fatalf("exchanges after back-off = %d, want 3", n)
		}
	})
	t.Run("a token rejected by a request is never kept", func(t *testing.T) {
		api := newFakeAPI(t)
		bound, err := api.client(t).BindOrganization(ctx)
		if err != nil {
			t.Fatal(err)
		}
		api.set(func(f *fakeAPI) { f.tokenStatus, f.reject = http.StatusServiceUnavailable, 1 })
		_, err = bound.Create(ctx, "review", testSpec)
		var te *TokenError
		if !errors.As(err, &te) || te.Status != http.StatusServiceUnavailable {
			t.Fatalf("Create() error = %v, want TokenError 503", err)
		}
	})
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized} {
		t.Run(fmt.Sprintf("token route refusal %d is never kept", status), func(t *testing.T) {
			api := newFakeAPI(t)
			c := api.client(t)
			if _, err := c.BindOrganization(ctx); err != nil {
				t.Fatal(err)
			}
			api.set(func(f *fakeAPI) { f.tokenStatus = status })
			forceRenewal(c)
			var te *TokenError
			if _, err := c.Workspace(ctx); !errors.As(err, &te) || te.Status != status {
				t.Fatalf("Workspace() error = %v, want TokenError %d", err, status)
			}
		})
	}
	t.Run("workspace change is never kept", func(t *testing.T) {
		api := newFakeAPI(t)
		c := api.client(t)
		if _, err := c.BindOrganization(ctx); err != nil {
			t.Fatal(err)
		}
		api.set(func(f *fakeAPI) { f.workspace = "ws-456" })
		forceRenewal(c)
		if _, err := c.Workspace(ctx); !errors.Is(err, ErrOrganizationChanged) {
			t.Fatalf("Workspace() error = %v, want ErrOrganizationChanged", err)
		}
	})
	t.Run("pinned workspace mismatch is never kept", func(t *testing.T) {
		api := newFakeAPI(t)
		c := api.client(t)
		c.ExpectOrganization("ws-123")
		if _, err := c.BindOrganization(ctx); err != nil {
			t.Fatal(err)
		}
		api.set(func(f *fakeAPI) { f.workspace = "ws-456" })
		forceRenewal(c)
		if _, err := c.Workspace(ctx); !errors.Is(err, ErrOrganizationMismatch) {
			t.Fatalf("Workspace() error = %v, want ErrOrganizationMismatch", err)
		}
	})
	t.Run("failed verification of the new token keeps the cached token", func(t *testing.T) {
		api := newFakeAPI(t)
		c := api.client(t)
		if _, err := c.BindOrganization(ctx); err != nil {
			t.Fatal(err)
		}
		api.set(func(f *fakeAPI) { f.failNew = true })
		forceRenewal(c)
		if _, err := c.Workspace(ctx); err != nil {
			t.Fatalf("Workspace() error = %v, want the cached token", err)
		}
	})
	t.Run("an expired token is never kept", func(t *testing.T) {
		api := newFakeAPI(t)
		c := api.client(t)
		if _, err := c.BindOrganization(ctx); err != nil {
			t.Fatal(err)
		}
		api.set(func(f *fakeAPI) { f.tokenStatus = http.StatusServiceUnavailable })
		expireToken(c)
		var te *TokenError
		if _, err := c.Workspace(ctx); !errors.As(err, &te) || te.Status != http.StatusServiceUnavailable {
			t.Fatalf("Workspace() error = %v, want TokenError 503", err)
		}
	})
}

func TestTokenRouteRedirectIsNotFollowed(t *testing.T) {
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	api := newFakeAPI(t)
	api.set(func(f *fakeAPI) { f.tokenRedirect = target.URL + "/capture" })
	_, err := api.client(t).Workspace(context.Background())
	var te *TokenError
	if !errors.As(err, &te) || te.Status != http.StatusFound {
		t.Fatalf("Workspace() error = %v, want a 302 TokenError", err)
	}
	if received.Load() != 0 {
		t.Fatalf("redirect target received %d requests", received.Load())
	}
}

func TestTokenErrorsCarryOnlyStatus(t *testing.T) {
	const serverText = "server-text-must-not-leak"
	cases := []struct {
		name   string
		status int
		body   string
		drop   bool
		want   int
	}{
		{"400", http.StatusBadRequest, `{"error":"invalid_scope","ref":"` + serverText + `"}`, false, 400},
		{"401", http.StatusUnauthorized, `{"error":"invalid_client","ref":"` + serverText + `"}`, false, 401},
		{"503", http.StatusServiceUnavailable, serverText, false, 503},
		{"no response", 0, "", true, 0},
		{"not JSON", http.StatusOK, serverText, false, 200},
		{"wrong token type", http.StatusOK, `{"access_token":"bws_x","token_type":"MAC","expires_in":60}`, false, 200},
		{"invalid token", http.StatusOK, `{"access_token":"bws x","token_type":"Bearer","expires_in":60}`, false, 200},
		{"zero lifetime", http.StatusOK, `{"access_token":"bws_x","token_type":"Bearer","expires_in":0}`, false, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			api.set(func(f *fakeAPI) { f.tokenStatus, f.tokenBody, f.tokenDrop = tc.status, tc.body, tc.drop })
			_, err := api.client(t).Workspace(context.Background())
			var te *TokenError
			if !errors.As(err, &te) || te.Status != tc.want {
				t.Fatalf("Workspace() error = %v, want TokenError status %d", err, tc.want)
			}
			for _, leak := range []string{testSecret, serverText, "bws_x"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error %q contains %q", err, leak)
				}
			}
		})
	}
}

func TestRejectedCallerNeverGetsItsTokenBack(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI(t)
	c := api.client(t)
	if _, err := c.BindOrganization(ctx); err != nil {
		t.Fatal(err)
	}
	old := cachedToken(c)
	gate, arrived := make(chan struct{}), make(chan struct{}, 10)
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	api.set(func(f *fakeAPI) { f.tokenStatus, f.gate, f.arrived = http.StatusServiceUnavailable, gate, arrived })
	forceRenewal(c)
	type result struct {
		token string
		err   error
	}
	started := make(chan result, 1)
	go func() {
		tok, err := c.bearer(ctx, "")
		started <- result{tok, err}
	}()
	receive(t, arrived) // the due renewal is blocked at the token route
	joined := make(chan result, 1)
	go func() {
		tok, err := c.bearer(ctx, old)
		joined <- result{tok, err}
	}()
	time.Sleep(100 * time.Millisecond) // let the rejected caller join the blocked renewal
	release()
	if got := receive(t, joined); got.err == nil || got.token != "" {
		t.Fatalf("rejected caller got token %q, error %v; want an error", got.token, got.err)
	}
	receive(t, started)
	if tok, err := c.bearer(ctx, ""); err == nil {
		t.Fatalf("later caller got token %q, want an error", tok)
	}
}

func TestRenewalReturningTheRejectedTokenIsAnError(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI(t)
	c := api.client(t)
	if _, err := c.BindOrganization(ctx); err != nil {
		t.Fatal(err)
	}
	old := cachedToken(c)
	api.set(func(f *fakeAPI) {
		f.tokenStatus = http.StatusOK
		f.tokenBody = fmt.Sprintf(`{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, old)
	})
	tok, err := c.bearer(ctx, old)
	var renewal *RenewalError
	if tok != "" || !errors.As(err, &renewal) {
		t.Fatalf("bearer() = %q, %v; want a RenewalError", tok, err)
	}
}

func TestRefusedRenewalAfterFallbackNeverServesOldToken(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		change func(*fakeAPI)
	}{
		{"token route 400", func(f *fakeAPI) { f.tokenStatus = http.StatusBadRequest }},
		{"token route 401", func(f *fakeAPI) { f.tokenStatus = http.StatusUnauthorized }},
		{"workspace change", func(f *fakeAPI) { f.workspace = "ws-456" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			c := api.client(t)
			if _, err := c.BindOrganization(ctx); err != nil {
				t.Fatal(err)
			}
			api.set(func(f *fakeAPI) { f.tokenStatus = http.StatusServiceUnavailable })
			forceRenewal(c)
			if _, err := c.Workspace(ctx); err != nil {
				t.Fatalf("Workspace() error = %v, want the cached token", err)
			}
			api.set(func(f *fakeAPI) { f.tokenStatus = 0 })
			api.set(tc.change)
			endBackoff(c)
			if _, err := c.Workspace(ctx); err == nil {
				t.Fatal("refused renewal succeeded")
			}
			api.set(func(f *fakeAPI) { f.tokenStatus, f.workspace = http.StatusServiceUnavailable, "ws-123" })
			endBackoff(c)
			forceRenewal(c)
			if _, err := c.Workspace(ctx); err == nil {
				t.Fatal("later caller was served the token from before the refusal")
			}
		})
	}
}

func TestFallbackBackOffScalesWithLifetime(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		lifetime int64
		want     time.Duration
	}{{100, 10 * time.Second}, {3600, 30 * time.Second}}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("lifetime %d", tc.lifetime), func(t *testing.T) {
			api := newFakeAPI(t)
			api.set(func(f *fakeAPI) { f.lifetime = tc.lifetime })
			c := api.client(t)
			if _, err := c.BindOrganization(ctx); err != nil {
				t.Fatal(err)
			}
			api.set(func(f *fakeAPI) { f.tokenStatus = http.StatusServiceUnavailable })
			forceRenewal(c)
			before := time.Now()
			if _, err := c.Workspace(ctx); err != nil {
				t.Fatalf("Workspace() error = %v, want the cached token", err)
			}
			after := time.Now()
			c.credentials.mu.Lock()
			retryAt := c.credentials.retryAt
			c.credentials.mu.Unlock()
			if retryAt.Before(before.Add(tc.want)) || retryAt.After(after.Add(tc.want)) {
				t.Fatalf("retryAt is %v after the call, want %v", retryAt.Sub(before), tc.want)
			}
		})
	}
}
