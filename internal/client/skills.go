// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

// Package client speaks the workspace HTTP API; it requires no server implementation packages.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

type Client struct {
	origin, token string
	http          *http.Client
	expectedID    string
	credentials   *clientCredentials // nil for a static token
}

type Spec struct {
	Description string `json:"description"`
	Body        string `json:"body"`
}

type Skill struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	ReadOnly *bool  `json:"read_only"`
	Spec     Spec   `json:"spec"`
	ETag     string `json:"-"`
}

type APIError struct {
	Status int    `json:"-"`
	Code   string `json:"code"`
	Ref    string `json:"ref"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("workspace API: HTTP %d %s %s", e.Status, e.Code, e.Ref)
}

// NotSentError means the request never reached the server, because no connection was ready to carry it.
type NotSentError struct{ Err error }

func (e *NotSentError) Error() string { return "request not sent: " + e.Err.Error() }

func (e *NotSentError) Unwrap() error { return e.Err }

// HiddenAttemptError means the transport retried a request that may have reached the server, and the retry could not
// connect. The server may have processed the first attempt or refused it. The transport does not say which.
type HiddenAttemptError struct{ Err error }

func (e *HiddenAttemptError) Error() string { return "earlier attempt hidden: " + e.Err.Error() }

func (e *HiddenAttemptError) Unwrap() error { return e.Err }

func New(origin, token string) (*Client, error) {
	c, err := newClient(origin)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, fmt.Errorf("expected a bearer token")
	}
	c.token = token
	return c, nil
}

func newClient(origin string) (*Client, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("expected an API origin")
	}
	local := u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost"
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return nil, fmt.Errorf("HTTPS required outside loopback")
	}
	return &Client{origin: strings.TrimSuffix(origin, "/"), http: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// ExpectOrganization makes Workspace fail with ErrOrganizationMismatch unless the token selects id.
// Call it before the client is shared.
func (c *Client) ExpectOrganization(id string) {
	c.expectedID = id
}

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// BoundClient pins requests to the authenticated organization without mutating the shared client.
type BoundClient struct {
	client         *Client
	OrganizationID string
}

func (c *Client) BindOrganization(ctx context.Context) (*BoundClient, error) {
	w, err := c.Workspace(ctx)
	if err != nil {
		return nil, err
	}
	return &BoundClient{client: c, OrganizationID: w.ID}, nil
}

func (c *BoundClient) Get(ctx context.Context, name string) (Skill, error) {
	return c.call(ctx, "GET", name, nil, "", false)
}
func (c *BoundClient) Create(ctx context.Context, name string, spec Spec) (Skill, error) {
	return c.call(ctx, "PUT", name, &spec, "", true)
}
func (c *BoundClient) Update(ctx context.Context, name, etag string, spec Spec) (Skill, error) {
	return c.call(ctx, "PUT", name, &spec, etag, false)
}
func (c *BoundClient) Delete(ctx context.Context, name, etag string) error {
	_, err := c.call(ctx, "DELETE", name, nil, etag, false)
	return err
}

func (c *BoundClient) call(ctx context.Context, method, name string, spec *Spec, etag string, create bool) (Skill, error) {
	var out Skill
	if !validName.MatchString(name) {
		return out, fmt.Errorf("invalid skill name")
	}
	var body bytes.Buffer
	if spec != nil {
		if err := json.NewEncoder(&body).Encode(spec); err != nil {
			return out, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.client.origin+"/api/v1alpha1/skills/"+name, &body)
	if err != nil {
		return out, err
	}
	req.Header.Set("X-Bonez-Expected-Org", c.OrganizationID)
	if spec != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if create {
		req.Header.Set("If-None-Match", "*")
	} else if method != "GET" {
		if etag == "" || etag == "*" {
			return out, fmt.Errorf("exact ETag required")
		}
		req.Header.Set("If-Match", etag)
	}
	var reply struct {
		Skill
		// Pointers tell omitted or null text from an empty string that the API sent.
		Spec *struct {
			Description *string `json:"description"`
			Body        *string `json:"body"`
		} `json:"spec"`
	}
	etag, err = c.client.do(req, &reply)
	if err != nil || method == "DELETE" {
		return Skill{}, err
	}
	out = reply.Skill
	out.ETag = etag
	if out.Name != name || out.ETag == "" || out.ID == "" || out.Revision < 1 || out.ReadOnly == nil {
		return Skill{}, fmt.Errorf("invalid skill response")
	}
	switch {
	case reply.Spec == nil:
		return Skill{}, &MissingFieldError{Field: "spec"}
	case reply.Spec.Description == nil:
		return Skill{}, &MissingFieldError{Field: "spec.description"}
	case reply.Spec.Body == nil:
		return Skill{}, &MissingFieldError{Field: "spec.body"}
	}
	out.Spec = Spec{Description: *reply.Spec.Description, Body: *reply.Spec.Body}
	return out, nil
}

func (c *Client) do(req *http.Request, out any) (string, error) {
	token, err := c.bearer(req.Context(), "")
	if err != nil {
		return "", err
	}
	res, err := c.send(req, token)
	replayable := req.GetBody != nil || req.Body == nil || req.Body == http.NoBody
	if err == nil && res.StatusCode == http.StatusUnauthorized && c.credentials != nil && replayable {
		// The gateway rejected the token before acting on the request, so one renewal and one identical resend are safe.
		res.Body.Close()
		if token, err = c.bearer(req.Context(), token); err != nil {
			return "", err
		}
		retry := req.Clone(req.Context())
		if req.GetBody != nil {
			if retry.Body, err = req.GetBody(); err != nil {
				return "", err
			}
		}
		res, err = c.send(retry, token)
	}
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if req.Method == http.MethodDelete && res.StatusCode == http.StatusNoContent {
		return "", nil
	}
	if res.StatusCode != http.StatusOK || req.Method == http.MethodDelete {
		problem := &APIError{Status: res.StatusCode}
		if err := json.NewDecoder(res.Body).Decode(problem); err != nil {
			return "", &APIError{Status: res.StatusCode}
		}
		return "", problem
	}
	return res.Header.Get("ETag"), json.NewDecoder(res.Body).Decode(out)
}

func (c *Client) send(req *http.Request, token string) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+token)
	// GotConn runs only after dialing, any proxy CONNECT and the TLS handshake have succeeded.
	// The transport can retry a write itself, so a later attempt may fail to connect after an earlier one was sent.
	var connected, http2, maybeSent atomic.Bool
	trace := &httptrace.ClientTrace{
		// HTTP/1 retries a write only if no byte of it was written, so a new attempt starts over.
		GetConn: func(string) { connected.Store(false) },
		GotConn: func(info httptrace.GotConnInfo) {
			conn, ok := info.Conn.(*tls.Conn)
			http2.Store(ok && conn.ConnectionState().NegotiatedProtocol == "h2")
			connected.Store(true)
		},
		// HTTP/2 can retry after the server got the request. HTTP/1 calls this before flushing, so it proves nothing there.
		WroteHeaders: func() {
			if http2.Load() {
				maybeSent.Store(true)
			}
		},
	}
	res, err := c.http.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err != nil && !connected.Load() {
		if maybeSent.Load() {
			return nil, &HiddenAttemptError{Err: err}
		}
		return nil, &NotSentError{Err: err}
	}
	return res, err
}
