// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
)

var (
	ErrNoMatch     = errors.New("no visible match")
	ErrAmbiguous   = errors.New("multiple visible matches")
	ErrInvalidPage = errors.New("invalid discovery page or repeated cursor")
	ErrPageLimit   = errors.New("discovery page limit reached")
	ErrNoRevision  = errors.New("loop without a revision field")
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
	// noRevision means that the response omitted revision, which is not the same as null.
	noRevision bool
}

func (l *Loop) UnmarshalJSON(data []byte) error {
	type plain Loop
	if err := json.Unmarshal(data, (*plain)(l)); err != nil {
		return err
	}
	var raw struct{ Revision json.RawMessage }
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	l.noRevision = raw.Revision == nil
	return nil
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

// maxPages stops an endpoint that keeps returning new cursors.
// The provider message and docs name this number.
const maxPages = 1000

// pages reads an endpoint and calls visit with the items of each page.
func pages[T any](ctx context.Context, c *Client, endpoint string, visit func([]T) error) error {
	seen := make(map[string]bool)
	cursor := ""
	for range maxPages {
		var page struct {
			Items []T             `json:"items"`
			Next  json.RawMessage `json:"next_cursor"`
		}
		if err := c.read(ctx, endpoint, cursor, &page); err != nil {
			return err
		}
		if page.Items == nil {
			return ErrInvalidPage
		}
		if err := visit(page.Items); err != nil {
			return err
		}
		if (endpoint != "agents" && endpoint != "loops") || string(page.Next) == "null" {
			return nil
		}
		if json.Unmarshal(page.Next, &cursor) != nil || cursor == "" || seen[cursor] {
			return ErrInvalidPage
		}
		seen[cursor] = true
	}
	return ErrPageLimit
}

// Scan even after the first match: a later page may make the result ambiguous.
func lookup[T any](ctx context.Context, c *Client, endpoint string, matches func(T) bool) (T, error) {
	var result T
	found := false
	err := pages(ctx, c, endpoint, func(items []T) error {
		for _, item := range items {
			if matches(item) {
				if found {
					return ErrAmbiguous
				}
				result, found = item, true
			}
		}
		return nil
	})
	if err == nil && !found {
		err = ErrNoMatch
	}
	return result, err
}

// list returns every item sorted by key, or no items with an error: a partial list would look complete.
// key reports whether an item is valid.
func list[T any](ctx context.Context, c *Client, endpoint string, key func(T) (string, bool)) ([]T, error) {
	all := []T{} // not nil: an empty inventory is an empty list, not an unknown one
	seen := make(map[string]bool)
	err := pages(ctx, c, endpoint, func(items []T) error {
		for _, item := range items {
			k, valid := key(item)
			if !valid || seen[k] {
				return ErrInvalidPage
			}
			seen[k] = true
			all = append(all, item)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(all, func(a, b T) int {
		x, _ := key(a)
		y, _ := key(b)
		return cmp.Compare(x, y)
	})
	return all, nil
}

// Agents lists every agent visible in the bound organization.
func (c *BoundClient) Agents(ctx context.Context) ([]Agent, error) {
	return list(ctx, c.client, "agents", func(a Agent) (string, bool) {
		return a.Handle, a.Handle != "" && a.DisplayName != "" && a.Version >= 1
	})
}

// Loops lists every loop visible in the bound organization.
func (c *BoundClient) Loops(ctx context.Context) ([]Loop, error) {
	loops, err := list(ctx, c.client, "loops", func(l Loop) (string, bool) {
		return l.Name, l.Name != "" && l.State != ""
	})
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(loops, func(l Loop) bool { return l.noRevision }) {
		return nil, ErrNoRevision
	}
	return loops, nil
}

func (c *Client) Agent(ctx context.Context, handle string) (Agent, error) {
	return lookup(ctx, c, "agents", func(a Agent) bool { return a.Handle == handle })
}

func (c *Client) Loop(ctx context.Context, name string) (Loop, error) {
	loop, err := lookup(ctx, c, "loops", func(l Loop) bool { return l.Name == name })
	// Other loops are not checked because they cannot change the result.
	if err == nil && loop.noRevision {
		return Loop{}, ErrNoRevision
	}
	return loop, err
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
