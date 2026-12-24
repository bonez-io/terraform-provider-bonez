// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	clientID    = regexp.MustCompile(`^svc_[0-9a-f]{32}$`)
	bearerToken = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

var (
	ErrInvalidClientID     = errors.New("client_id must be a service account ID (svc_ and 32 lowercase hex digits)")
	ErrMissingSecret       = errors.New("client_secret must not be empty")
	ErrOrganizationChanged = errors.New("renewed token selects a different organization")
)

// TokenError is a failed client credentials exchange. Status is 0 without a response and 200 for a malformed one.
type TokenError struct{ Status int }

func (e *TokenError) Error() string { return fmt.Sprintf("token exchange failed: HTTP %d", e.Status) }

// RenewalError means a token could not be renewed or verified, or the caller gave up while waiting for one.
// The request was not accepted. Err is kept for errors.Is and never shown.
type RenewalError struct{ Err error }

func (e *RenewalError) Error() string { return "token renewal failed" }

func (e *RenewalError) Unwrap() error { return e.Err }

var errRejectedToken = errors.New("the renewal returned the rejected token")

type clientCredentials struct {
	id, secret string

	mu             sync.Mutex
	token          string
	renewAt        time.Time // renew proactively from here
	expiresAt      time.Time // the cached token is never used after this
	retryAt        time.Time // after a failed renewal, a usable token is kept until this
	lifetime       time.Duration
	organizationID string
	renewing       *renewal
}

type renewal struct {
	done     chan struct{}
	rejected string
	token    string
	err      error
}

// NewClientCredentials returns a client that exchanges a service account ID and secret for bearer tokens as needed.
func NewClientCredentials(origin, id, secret string) (*Client, error) {
	if !clientID.MatchString(id) {
		return nil, ErrInvalidClientID
	}
	if secret == "" {
		return nil, ErrMissingSecret
	}
	c, err := newClient(origin)
	if err != nil {
		return nil, err
	}
	c.credentials = &clientCredentials{id: id, secret: secret}
	return c, nil
}

// bearer returns a token other than rejected, renewing it when due. Concurrent callers share one renewal.
func (c *Client) bearer(ctx context.Context, rejected string) (string, error) {
	cc := c.credentials
	if cc == nil {
		return c.token, nil
	}
	cc.mu.Lock()
	if rejected != "" && rejected == cc.token {
		cc.token, cc.retryAt = "", time.Time{}
	}
	now := time.Now()
	cached := cc.token
	if cached != "" && cached != rejected && now.Before(cc.expiresAt) && (now.Before(cc.renewAt) || now.Before(cc.retryAt)) {
		cc.mu.Unlock()
		return cached, nil
	}
	r := cc.renewing
	if r == nil {
		r = &renewal{done: make(chan struct{}), rejected: rejected}
		cc.renewing = r
		// One caller's cancellation must not fail the others. Client.Timeout bounds each request.
		go c.renew(context.WithoutCancel(ctx), r)
	}
	cc.mu.Unlock()
	select {
	case <-r.done:
		if r.token != "" && r.token != rejected {
			return r.token, nil
		}
		if r.err == nil {
			return "", &RenewalError{Err: errRejectedToken}
		}
		return "", r.err
	case <-ctx.Done():
		return "", &RenewalError{Err: ctx.Err()}
	}
}

// renew publishes a new token only after the organization it selects has been verified.
func (c *Client) renew(ctx context.Context, r *renewal) {
	cc := c.credentials
	start := time.Now()
	token, lifetime, err := c.exchange(ctx)
	var w Workspace
	if err == nil {
		probe := &Client{origin: c.origin, token: token, http: c.http, expectedID: c.expectedID}
		if w, err = probe.Workspace(ctx); err != nil {
			err = &RenewalError{Err: err}
		}
	}
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if err == nil && cc.organizationID != "" && w.ID != cc.organizationID {
		err = ErrOrganizationChanged
	}
	if err == nil {
		cc.token, cc.organizationID, cc.lifetime = token, w.ID, lifetime
		cc.renewAt = start.Add(lifetime - min(5*time.Minute, lifetime/10))
		cc.expiresAt = start.Add(lifetime)
		cc.retryAt = time.Time{}
		r.token = token
	} else if fallbackAllowed(err) && cc.token != "" && cc.token != r.rejected && time.Now().Before(cc.expiresAt) {
		// Keep the cached token until it expires, but do not retry the renewal on every request.
		cc.retryAt = time.Now().Add(min(30*time.Second, cc.lifetime/10))
		r.token = cc.token
	} else if !fallbackAllowed(err) {
		cc.token, cc.retryAt = "", time.Time{}
	}
	r.err = err
	cc.renewing = nil
	close(r.done)
}

// fallbackAllowed reports whether a failed renewal may keep using an unexpired token that was not rejected.
// An organization change, a pinned mismatch, or a refused grant never may.
func fallbackAllowed(err error) bool {
	var refused *TokenError
	if errors.Is(err, ErrOrganizationMismatch) || errors.Is(err, ErrOrganizationChanged) {
		return false
	}
	return !errors.As(err, &refused) || (refused.Status != http.StatusBadRequest && refused.Status != http.StatusUnauthorized)
}

func (c *Client) exchange(ctx context.Context) (string, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/api/v1alpha1/oauth/token", strings.NewReader("grant_type=client_credentials"))
	if err != nil {
		return "", 0, err
	}
	req.SetBasicAuth(c.credentials.id, c.credentials.secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.http.Do(req)
	if err != nil {
		return "", 0, &TokenError{}
	}
	defer res.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out) != nil ||
		!bearerToken.MatchString(out.AccessToken) || !strings.EqualFold(out.TokenType, "Bearer") || out.ExpiresIn < 1 {
		return "", 0, &TokenError{Status: res.StatusCode}
	}
	return out.AccessToken, time.Duration(min(out.ExpiresIn, 86400)) * time.Second, nil
}
