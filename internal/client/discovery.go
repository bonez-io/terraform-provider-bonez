// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

var (
	ErrNoMatch     = errors.New("no visible match")
	ErrAmbiguous   = errors.New("multiple visible matches")
	ErrInvalidPage = errors.New("invalid discovery page or repeated cursor")
	// ErrOrganizationMismatch means the token selects an organization other than the one expected.
	ErrOrganizationMismatch = errors.New("token selects a different organization")
)

type Workspace struct {
	ID   string `json:"id" tfsdk:"id"`
	Slug string `json:"slug" tfsdk:"slug"`
}

type Agent struct {
	Handle      string `json:"handle" tfsdk:"handle"`
	DisplayName string `json:"display_name" tfsdk:"display_name"`
	Version     int64  `json:"version" tfsdk:"version"`
}

type Loop struct {
	Name     string `json:"name" tfsdk:"name"`
	Revision *int64 `json:"revision" tfsdk:"revision"`
	State    string `json:"state" tfsdk:"state"`
}

type Rig struct {
	ID      string `json:"id" tfsdk:"id"`
	Name    string `json:"name" tfsdk:"name"`
	Builtin bool   `json:"builtin" tfsdk:"builtin"`
	Ready   bool   `json:"ready" tfsdk:"ready"`
}

type Environment struct {
	Name    string `json:"name" tfsdk:"name"`
	State   string `json:"state" tfsdk:"state"`
	Enabled bool   `json:"enabled" tfsdk:"enabled"`
	Shared  bool   `json:"shared" tfsdk:"shared"`
}

type Runner struct {
	ID     string `json:"id" tfsdk:"id"`
	Name   string `json:"name" tfsdk:"name"`
	Tag    string `json:"tag" tfsdk:"tag"`
	Status string `json:"status" tfsdk:"status"`
}

type Plugin struct {
	Name         string `json:"name" tfsdk:"name"`
	Active       bool   `json:"active" tfsdk:"active"`
	VersionCount int64  `json:"version_count" tfsdk:"version_count"`
}

func (c *Client) read(ctx context.Context, endpoint, cursor string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/api/v1alpha1/"+endpoint, nil)
	if err != nil {
		return err
	}
	if cursor != "" {
		req.URL.RawQuery = url.Values{"cursor": {cursor}}.Encode()
	}
	_, err = c.do(req, out)
	return err
}

func (c *Client) Workspace(ctx context.Context) (Workspace, error) {
	var w Workspace
	if err := c.read(ctx, "workspace", "", &w); err != nil {
		return Workspace{}, err
	}
	if w.ID == "" || w.Slug == "" {
		return Workspace{}, errors.New("invalid workspace identity")
	}
	if c.expectedID != "" && w.ID != c.expectedID {
		return Workspace{}, ErrOrganizationMismatch
	}
	return w, nil
}

// Scan even after the first match: a later page may make the result ambiguous.
func lookup[T any](ctx context.Context, c *Client, endpoint string, matches func(T) bool) (T, error) {
	var result T
	found := false
	seen := make(map[string]bool)
	cursor := ""
	for {
		var page struct {
			Items []T             `json:"items"`
			Next  json.RawMessage `json:"next_cursor"`
		}
		if err := c.read(ctx, endpoint, cursor, &page); err != nil {
			return result, err
		}
		if page.Items == nil {
			return result, ErrInvalidPage
		}
		for _, item := range page.Items {
			if matches(item) {
				if found {
					return result, ErrAmbiguous
				}
				result, found = item, true
			}
		}
		if (endpoint != "agents" && endpoint != "loops") || string(page.Next) == "null" {
			break
		}
		if json.Unmarshal(page.Next, &cursor) != nil || cursor == "" || seen[cursor] {
			return result, ErrInvalidPage
		}
		seen[cursor] = true
	}
	if !found {
		return result, ErrNoMatch
	}
	return result, nil
}

func (c *Client) Agent(ctx context.Context, handle string) (Agent, error) {
	return lookup(ctx, c, "agents", func(a Agent) bool { return a.Handle == handle })
}

func (c *Client) Loop(ctx context.Context, name string) (Loop, error) {
	return lookup(ctx, c, "loops", func(l Loop) bool { return l.Name == name })
}

func (c *Client) Rig(ctx context.Context, name string) (Rig, error) {
	return lookup(ctx, c, "rigs", func(r Rig) bool { return r.Name == name })
}

func (c *Client) Environment(ctx context.Context, name string) (Environment, error) {
	return lookup(ctx, c, "environments", func(e Environment) bool { return e.Name == name })
}

func (c *Client) Runner(ctx context.Context, name string) (Runner, error) {
	return lookup(ctx, c, "runners", func(r Runner) bool { return r.Name == name })
}

func (c *Client) Plugin(ctx context.Context, name string) (Plugin, error) {
	return lookup(ctx, c, "plugins", func(p Plugin) bool { return p.Name == name })
}
