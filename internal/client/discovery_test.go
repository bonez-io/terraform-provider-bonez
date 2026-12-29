// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type listKind struct {
	resource string
	// item returns a valid item with the given key.
	item func(key string) string
	// invalid lists items that break one requirement each.
	invalid []string
	// keys lists the resource and returns the keys, or nil if the client returned no slice.
	keys func(context.Context, *BoundClient) ([]string, error)
	// find looks one item up by key and returns the key of the result.
	find func(context.Context, *Client, string) (string, error)
}

func keysOf[T any](items []T, key func(T) string) []string {
	if items == nil {
		return nil
	}
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, key(item))
	}
	return keys
}

var listKinds = []listKind{
	{
		resource: "agents",
		item: func(key string) string {
			return `{"handle":"` + key + `","display_name":"Example","version":1}`
		},
		invalid: []string{
			`null`,
			`{"handle":"","display_name":"Example","version":1}`,
			`{"handle":"z","display_name":"","version":1}`,
			`{"handle":"z","display_name":"Example","version":0}`,
		},
		keys: func(ctx context.Context, c *BoundClient) ([]string, error) {
			items, err := c.Agents(ctx)
			return keysOf(items, func(a Agent) string { return a.Handle }), err
		},
		find: func(ctx context.Context, c *Client, key string) (string, error) {
			a, err := c.Agent(ctx, key)
			return a.Handle, err
		},
	},
	{
		resource: "loops",
		item: func(key string) string {
			return `{"name":"` + key + `","state":"draft","revision":null}`
		},
		invalid: []string{
			`null`,
			`{"name":"","state":"draft","revision":null}`,
			`{"name":"z","state":"","revision":null}`,
		},
		keys: func(ctx context.Context, c *BoundClient) ([]string, error) {
			items, err := c.Loops(ctx)
			return keysOf(items, func(l Loop) string { return l.Name }), err
		},
		find: func(ctx context.Context, c *Client, key string) (string, error) {
			l, err := c.Loop(ctx, key)
			return l.Name, err
		},
	},
}

type reply struct {
	status int
	body   string
}

func page(next string, items ...string) reply {
	return reply{http.StatusOK, `{"items":[` + strings.Join(items, ",") + `],"next_cursor":` + next + `}`}
}

// listClient serves the pages of one resource by cursor and records each cursor requested.
func listClient(t *testing.T, resource, expected string, pageFor func(cursor string) reply) (*Client, *[]string) {
	t.Helper()
	requests := &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1alpha1/workspace":
			_, _ = w.Write([]byte(`{"id":"ws-123","slug":"example"}`))
		case "/api/v1alpha1/" + resource:
			if r.URL.Query().Has("limit") {
				t.Errorf("unexpected limit in %q", r.URL.RawQuery)
			}
			cursor := r.URL.Query().Get("cursor")
			*requests = append(*requests, cursor)
			response := pageFor(cursor)
			if strings.HasPrefix(response.body, "<") {
				w.Header().Set("Content-Type", "text/html")
			}
			w.WriteHeader(response.status)
			_, _ = w.Write([]byte(response.body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	c, err := New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	c.ExpectOrganization(expected)
	return c, requests
}

func fixed(pages map[string]reply) func(string) reply {
	return func(cursor string) reply {
		if response, ok := pages[cursor]; ok {
			return response
		}
		return reply{http.StatusUnprocessableEntity, `{"code":"invalid_cursor"}`}
	}
}

func bind(t *testing.T, c *Client) *BoundClient {
	t.Helper()
	bound, err := c.BindOrganization(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return bound
}

const cursor = "next+2&more=true"

func TestList(t *testing.T) {
	ctx := context.Background()
	for _, kind := range listKinds {
		t.Run(kind.resource, func(t *testing.T) {
			t.Run("empty is not nil", func(t *testing.T) {
				c, _ := listClient(t, kind.resource, "", fixed(map[string]reply{"": page("null")}))
				keys, err := kind.keys(ctx, bind(t, c))
				if err != nil || keys == nil || len(keys) != 0 {
					t.Fatalf("list = %#v, %v", keys, err)
				}
			})
			t.Run("pages are followed and sorted", func(t *testing.T) {
				c, requests := listClient(t, kind.resource, "ws-123", fixed(map[string]reply{
					"":     page(`"`+cursor+`"`, kind.item("c"), kind.item("a")),
					cursor: page("null", kind.item("b"), kind.item("B")),
				}))
				keys, err := kind.keys(ctx, bind(t, c))
				if want := []string{"B", "a", "b", "c"}; err != nil || !slices.Equal(keys, want) {
					t.Fatalf("list = %v, %v, want %v", keys, err, want)
				}
				if want := []string{"", cursor}; !slices.Equal(*requests, want) {
					t.Fatalf("requested %q, want %q", *requests, want)
				}
			})

			first := page(`"`+cursor+`"`, kind.item("a"))
			for _, denied := range []struct {
				name   string
				status int
				pages  map[string]reply
			}{
				{"401", 401, map[string]reply{"": {401, `{"code":"unauthenticated"}`}}},
				{"403", 403, map[string]reply{"": {403, `{"code":"forbidden"}`}}},
				{"404", 404, map[string]reply{"": {404, `{"code":"unknown_path"}`}}},
				{"403 on page two", 403, map[string]reply{"": first, cursor: {403, `{"code":"forbidden"}`}}},
			} {
				t.Run(denied.name, func(t *testing.T) {
					c, _ := listClient(t, kind.resource, "", fixed(denied.pages))
					keys, err := kind.keys(ctx, bind(t, c))
					var problem *APIError
					if !errors.As(err, &problem) || problem.Status != denied.status || keys != nil {
						t.Fatalf("list = %#v, %v, want nil and HTTP %d", keys, err, denied.status)
					}
				})
			}

			invalid := map[string]map[string]reply{
				"missing items":       {"": {200, `{"next_cursor":null}`}},
				"null items":          {"": {200, `{"items":null,"next_cursor":null}`}},
				"missing next_cursor": {"": {200, `{"items":[]}`}},
				"empty cursor":        {"": page(`""`)},
				"repeated cursor":     {"": first, cursor: page(`"` + cursor + `"`)},
				"duplicate key":       {"": first, cursor: page("null", kind.item("a"))},
			}
			for _, item := range kind.invalid {
				invalid["item "+item] = map[string]reply{"": first, cursor: page("null", item)}
			}
			for name, pages := range invalid {
				t.Run(name, func(t *testing.T) {
					c, _ := listClient(t, kind.resource, "", fixed(pages))
					keys, err := kind.keys(ctx, bind(t, c))
					if !errors.Is(err, ErrInvalidPage) || keys != nil {
						t.Fatalf("list = %#v, %v, want nil and ErrInvalidPage", keys, err)
					}
				})
			}
			t.Run("HTML with status 200", func(t *testing.T) {
				c, _ := listClient(t, kind.resource, "", fixed(map[string]reply{"": {200, "<html></html>"}}))
				keys, err := kind.keys(ctx, bind(t, c))
				if err == nil || keys != nil {
					t.Fatalf("list = %#v, %v, want nil and an error", keys, err)
				}
			})
			t.Run("endless cursors stop at the page limit", func(t *testing.T) {
				served := 0
				c, requests := listClient(t, kind.resource, "", func(string) reply {
					served++
					return page(fmt.Sprintf(`"cursor-%d"`, served))
				})
				keys, err := kind.keys(ctx, bind(t, c))
				if !errors.Is(err, ErrPageLimit) || keys != nil || len(*requests) != maxPages {
					t.Fatalf("list = %#v, %v after %d requests, want ErrPageLimit after %d", keys, err, len(*requests), maxPages)
				}
			})
			t.Run("endless cursors stop a lookup at the page limit", func(t *testing.T) {
				served := 0
				c, requests := listClient(t, kind.resource, "", func(string) reply {
					served++
					return page(fmt.Sprintf(`"cursor-%d"`, served))
				})
				if _, err := kind.find(ctx, c, "a"); !errors.Is(err, ErrPageLimit) || len(*requests) != maxPages {
					t.Fatalf("lookup error = %v after %d requests, want ErrPageLimit after %d", err, len(*requests), maxPages)
				}
			})
			t.Run("the last page may be the page limit", func(t *testing.T) {
				served := 0
				c, requests := listClient(t, kind.resource, "", func(string) reply {
					served++
					if served == maxPages {
						return page("null", kind.item("a"))
					}
					return page(fmt.Sprintf(`"cursor-%d"`, served))
				})
				keys, err := kind.keys(ctx, bind(t, c))
				if err != nil || !slices.Equal(keys, []string{"a"}) || len(*requests) != maxPages {
					t.Fatalf("list = %v, %v after %d requests, want [a] after %d", keys, err, len(*requests), maxPages)
				}
				served, *requests = 0, nil
				if key, err := kind.find(ctx, c, "a"); err != nil || key != "a" || len(*requests) != maxPages {
					t.Fatalf("lookup = %q, %v after %d requests, want a after %d", key, err, len(*requests), maxPages)
				}
			})
			t.Run("wrong organization cannot bind, so cannot list", func(t *testing.T) {
				c, requests := listClient(t, kind.resource, "ws-456", fixed(map[string]reply{"": page("null")}))
				if _, err := c.BindOrganization(ctx); !errors.Is(err, ErrOrganizationMismatch) || len(*requests) != 0 {
					t.Fatalf("BindOrganization() error = %v after %d list requests", err, len(*requests))
				}
			})
			t.Run("lookup finds a match on a later page", func(t *testing.T) {
				c, _ := listClient(t, kind.resource, "", fixed(map[string]reply{
					"": first, cursor: page("null", kind.item("b")),
				}))
				if key, err := kind.find(ctx, c, "b"); err != nil || key != "b" {
					t.Fatalf("lookup = %q, %v", key, err)
				}
			})
			t.Run("lookup detects a duplicate across pages", func(t *testing.T) {
				c, _ := listClient(t, kind.resource, "", fixed(map[string]reply{
					"": first, cursor: page("null", kind.item("a")),
				}))
				if _, err := kind.find(ctx, c, "a"); !errors.Is(err, ErrAmbiguous) {
					t.Fatalf("lookup error = %v, want ErrAmbiguous", err)
				}
			})
			t.Run("lookup fails when a later page is denied", func(t *testing.T) {
				c, _ := listClient(t, kind.resource, "", fixed(map[string]reply{
					"": first, cursor: {403, `{"code":"forbidden"}`},
				}))
				_, err := kind.find(ctx, c, "a")
				var problem *APIError
				if !errors.As(err, &problem) || problem.Status != 403 {
					t.Fatalf("lookup error = %v, want HTTP 403", err)
				}
			})
		})
	}
}

func TestLoopRevision(t *testing.T) {
	ctx := context.Background()
	const (
		missing = `{"name":"b","state":"draft"}`
		null    = `{"name":"b","state":"draft","revision":null}`
		four    = `{"name":"b","state":"active","revision":4}`
	)
	revision := int64(4)
	// The loop under test is on page two, after a valid loop "a".
	client := func(t *testing.T, item string) *Client {
		c, _ := listClient(t, "loops", "", fixed(map[string]reply{
			"":     page(`"`+cursor+`"`, `{"name":"a","state":"draft","revision":null}`),
			cursor: page("null", item),
		}))
		return c
	}
	t.Run("missing on a later page fails the list", func(t *testing.T) {
		loops, err := bind(t, client(t, missing)).Loops(ctx)
		if !errors.Is(err, ErrNoRevision) || loops != nil {
			t.Fatalf("Loops() = %#v, %v, want nil and ErrNoRevision", loops, err)
		}
	})
	t.Run("missing on the requested loop fails the lookup", func(t *testing.T) {
		if _, err := client(t, missing).Loop(ctx, "b"); !errors.Is(err, ErrNoRevision) {
			t.Fatalf("Loop() error = %v, want ErrNoRevision", err)
		}
	})
	t.Run("missing on another loop does not fail the lookup", func(t *testing.T) {
		if l, err := client(t, missing).Loop(ctx, "a"); err != nil || l.Name != "a" {
			t.Fatalf("Loop() = %#v, %v", l, err)
		}
	})
	for _, known := range []struct {
		name, item string
		want       *int64
	}{{"null", null, nil}, {"number", four, &revision}} {
		t.Run(known.name, func(t *testing.T) {
			c := client(t, known.item)
			loops, err := bind(t, c).Loops(ctx)
			if err != nil || len(loops) != 2 || !reflect.DeepEqual(loops[1].Revision, known.want) {
				t.Fatalf("Loops() = %#v, %v", loops, err)
			}
			if l, err := c.Loop(ctx, "b"); err != nil || !reflect.DeepEqual(l.Revision, known.want) {
				t.Fatalf("Loop() = %#v, %v", l, err)
			}
		})
	}
}
