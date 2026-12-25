// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

// Package client speaks the workspace HTTP API; it requires no server implementation packages.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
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
	ReadOnly bool   `json:"read_only"`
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
	etag, err = c.client.do(req, &out)
	if err != nil || method == "DELETE" {
		return Skill{}, err
	}
	out.ETag = etag
	if out.Name != name || out.ETag == "" || out.ID == "" || out.Revision < 1 {
		return Skill{}, fmt.Errorf("invalid skill response")
	}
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
	return c.http.Do(req)
}
