// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// workspaceClient returns a client whose server reports serverID and that expects expected (empty means no check).
func workspaceClient(t *testing.T, serverID, expected string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1alpha1/workspace" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"` + serverID + `","slug":"example"}`))
	}))
	t.Cleanup(server.Close)
	c, err := New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	c.ExpectOrganization(expected)
	return c
}

func TestWorkspaceExpectation(t *testing.T) {
	t.Run("empty expectation means no check", func(t *testing.T) {
		w, err := workspaceClient(t, "ws-456", "").Workspace(context.Background())
		if err != nil || w.ID != "ws-456" {
			t.Fatalf("Workspace() = %+v, %v", w, err)
		}
		if _, err := workspaceClient(t, "ws-456", "").BindOrganization(context.Background()); err != nil {
			t.Fatalf("BindOrganization() error = %v", err)
		}
	})
	t.Run("matching id passes", func(t *testing.T) {
		c := workspaceClient(t, "ws-123", "ws-123")
		if _, err := c.Workspace(context.Background()); err != nil {
			t.Fatalf("Workspace() error = %v", err)
		}
		if _, err := c.BindOrganization(context.Background()); err != nil {
			t.Fatalf("BindOrganization() error = %v", err)
		}
	})
	t.Run("wrong id is a mismatch", func(t *testing.T) {
		c := workspaceClient(t, "ws-123", "ws-456")
		if _, err := c.Workspace(context.Background()); !errors.Is(err, ErrOrganizationMismatch) {
			t.Fatalf("Workspace() error = %v, want ErrOrganizationMismatch", err)
		}
		if _, err := c.BindOrganization(context.Background()); !errors.Is(err, ErrOrganizationMismatch) {
			t.Fatalf("BindOrganization() error = %v, want ErrOrganizationMismatch", err)
		}
	})
}
