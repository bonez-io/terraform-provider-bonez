// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// TestMain clears BONEZ_URL so that a developer's shell cannot affect the tests.
func TestMain(m *testing.M) {
	os.Unsetenv("BONEZ_URL")
	os.Exit(m.Run())
}

// setEnv sets an environment variable for the duration of the test, or unsets it when unset is true.
func setEnv(t *testing.T, key, value string, unset bool) {
	t.Helper()
	t.Setenv(key, value)
	if unset {
		os.Unsetenv(key)
	}
}

func TestResolveBaseURL(t *testing.T) {
	cases := []struct {
		name       string
		baseURL    string
		baseUnset  bool
		configured types.String
		want       string
	}{
		{"default when unset", "", true, types.StringNull(), "https://gateway.bonez.io"},
		{"default when empty", "", false, types.StringNull(), "https://gateway.bonez.io"},
		{"environment", "http://127.0.0.1:8787", false, types.StringNull(), "http://127.0.0.1:8787"},
		{"argument wins", "http://127.0.0.1:8787", false, types.StringValue("http://127.0.0.1:9999"), "http://127.0.0.1:9999"},
		{"empty argument is not unset", "http://127.0.0.1:8787", false, types.StringValue(""), ""},
		{"whitespace argument is not unset", "", true, types.StringValue("  "), ""},
		{"whitespace environment defaults", " ", false, types.StringNull(), "https://gateway.bonez.io"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, "BONEZ_BASE_URL", tc.baseURL, tc.baseUnset)
			if got := resolveBaseURL(tc.configured); got != tc.want {
				t.Fatalf("resolveBaseURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

// configureProviderWith runs the provider's Configure with the given attribute values; missing attributes are null.
func configureProviderWith(t *testing.T, values map[string]tftypes.Value) provider.ConfigureResponse {
	t.Helper()
	ctx := context.Background()
	p := New()
	var schemaResp provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &schemaResp)

	attrTypes := map[string]tftypes.Type{}
	attrs := map[string]tftypes.Value{}
	for name := range schemaResp.Schema.Attributes {
		attrTypes[name] = tftypes.String
		attrs[name] = nullString()
	}
	for name, value := range values {
		attrs[name] = value
	}
	raw := tftypes.NewValue(tftypes.Object{AttributeTypes: attrTypes}, attrs)
	var resp provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{Config: tfsdk.Config{Raw: raw, Schema: schemaResp.Schema}}, &resp)
	return resp
}

// configureProvider runs the provider's Configure with the given base_url and token values.
func configureProvider(t *testing.T, baseURL, token tftypes.Value) provider.ConfigureResponse {
	t.Helper()
	return configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL, "token": token})
}

func nullString() tftypes.Value {
	return tftypes.NewValue(tftypes.String, nil)
}

func stringValue(s string) tftypes.Value {
	return tftypes.NewValue(tftypes.String, s)
}

// onlyError returns the single error diagnostic, failing the test if there is not exactly one.
func onlyError(t *testing.T, diags diag.Diagnostics) diag.Diagnostic {
	t.Helper()
	errs := diags.Errors()
	if len(errs) != 1 {
		t.Fatalf("want one error diagnostic, got %v", diags)
	}
	return errs[0]
}

func assertClient(t *testing.T, resp provider.ConfigureResponse) {
	t.Helper()
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected errors: %v", resp.Diagnostics)
	}
	if _, ok := resp.ResourceData.(*client.Client); !ok {
		t.Fatalf("ResourceData = %T, want *client.Client", resp.ResourceData)
	}
	if _, ok := resp.DataSourceData.(*client.Client); !ok {
		t.Fatalf("DataSourceData = %T, want *client.Client", resp.DataSourceData)
	}
}

// assertOriginError checks that a bad origin is reported against base_url and not the token.
func assertOriginError(t *testing.T, resp provider.ConfigureResponse) {
	t.Helper()
	if resp.ResourceData != nil {
		t.Fatalf("ResourceData = %T, want nil on error", resp.ResourceData)
	}
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != "Invalid Bonez configuration" {
		t.Fatalf("summary = %q", d.Summary())
	}
	if !strings.HasPrefix(d.Detail(), "Check base_url (or BONEZ_BASE_URL); it defaults to https://gateway.bonez.io: ") {
		t.Fatalf("detail = %q, want base_url detail", d.Detail())
	}
	if strings.Contains(d.Detail(), "BONEZ_TOKEN") {
		t.Fatalf("detail = %q, must not mention BONEZ_TOKEN", d.Detail())
	}
}

func TestConfigureDefaultsURL(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertClient(t, configureProvider(t, nullString(), nullString()))
}

func TestConfigureRejectsRenamedURLVariable(t *testing.T) {
	setEnv(t, "BONEZ_URL", "https://qa.gateway.bonez.io", false)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	for name, baseEnv := range map[string]string{"unset": "", "whitespace": "  "} {
		t.Run("BONEZ_BASE_URL "+name, func(t *testing.T) {
			setEnv(t, "BONEZ_BASE_URL", baseEnv, baseEnv == "")
			resp := configureProvider(t, nullString(), nullString())
			if d := onlyError(t, resp.Diagnostics); !strings.Contains(d.Detail(), "BONEZ_URL was renamed to BONEZ_BASE_URL") {
				t.Fatalf("detail = %q, want the rename", d.Detail())
			}
			if resp.ResourceData != nil || resp.DataSourceData != nil {
				t.Fatal("client configured despite the error")
			}
		})
	}
	t.Run("BONEZ_BASE_URL set", func(t *testing.T) {
		setEnv(t, "BONEZ_BASE_URL", "http://127.0.0.1:8787", false)
		assertClient(t, configureProvider(t, nullString(), nullString()))
	})
	t.Run("base_url set", func(t *testing.T) {
		setEnv(t, "BONEZ_BASE_URL", "", true)
		assertClient(t, configureProvider(t, stringValue("http://127.0.0.1:9999"), nullString()))
	})
}

func TestConfigureTreatsEmptyTokenAsUnset(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertClient(t, configureProvider(t, nullString(), stringValue("")))
}

func TestConfigureRequiresToken(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "", true)

	resp := configureProvider(t, nullString(), nullString())
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != "Invalid Bonez configuration" {
		t.Fatalf("summary = %q", d.Summary())
	}
	const wantDetail = "Set BONEZ_TOKEN or configure token."
	if d.Detail() != wantDetail {
		t.Fatalf("detail = %q, want %q", d.Detail(), wantDetail)
	}
}

func TestConfigureValidatesEnvURL(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "http://gateway.bonez.io", false)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertOriginError(t, configureProvider(t, nullString(), nullString()))
}

func TestConfigureUsesBaseURLArgument(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	t.Run("plain HTTP non-loopback is rejected", func(t *testing.T) {
		assertOriginError(t, configureProvider(t, stringValue("http://gateway.bonez.io"), nullString()))
	})
	for _, empty := range []string{"", "  "} {
		t.Run(fmt.Sprintf("empty %q is rejected", empty), func(t *testing.T) {
			assertOriginError(t, configureProvider(t, stringValue(empty), nullString()))
		})
	}
	t.Run("loopback is accepted", func(t *testing.T) {
		assertClient(t, configureProvider(t, stringValue("http://127.0.0.1:9999"), nullString()))
	})
}

func TestConfigureRejectsUnknownValues(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)
	unknown := tftypes.NewValue(tftypes.String, tftypes.UnknownValue)

	t.Run("unknown base_url", func(t *testing.T) {
		resp := configureProvider(t, unknown, nullString())
		if d := onlyError(t, resp.Diagnostics); d.Summary() != "Unknown Bonez configuration" {
			t.Fatalf("summary = %q", d.Summary())
		}
	})
	t.Run("unknown token", func(t *testing.T) {
		resp := configureProvider(t, nullString(), unknown)
		if d := onlyError(t, resp.Diagnostics); d.Summary() != "Unknown Bonez configuration" {
			t.Fatalf("summary = %q", d.Summary())
		}
	})
	t.Run("unknown workspace_id", func(t *testing.T) {
		resp := configureProviderWith(t, map[string]tftypes.Value{"workspace_id": unknown})
		if d := onlyError(t, resp.Diagnostics); d.Summary() != "Unknown Bonez configuration" {
			t.Fatalf("summary = %q", d.Summary())
		}
	})
}

func TestConfigureTreatsWhitespaceTokenAsUnset(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	resp := configureProvider(t, nullString(), stringValue("  "))
	assertClient(t, resp)
}

func TestConfigureWhitespaceEnvTokenRequiresToken(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "  ", false)

	d := onlyError(t, configureProvider(t, nullString(), nullString()).Diagnostics)
	if d.Summary() != "Invalid Bonez configuration" {
		t.Fatalf("summary = %q", d.Summary())
	}
	const wantDetail = "Set BONEZ_TOKEN or configure token."
	if d.Detail() != wantDetail {
		t.Fatalf("detail = %q, want %q", d.Detail(), wantDetail)
	}
}

func TestResolveToken(t *testing.T) {
	cases := []struct {
		name       string
		env        string
		envUnset   bool
		configured types.String
		want       string
	}{
		{"environment when argument is null", "fixture-admin", false, types.StringNull(), "fixture-admin"},
		{"whitespace argument falls back to environment", "fixture-admin", false, types.StringValue("  "), "fixture-admin"},
		{"empty argument falls back to environment", "fixture-admin", false, types.StringValue(""), "fixture-admin"},
		{"argument wins over environment", "fixture-admin", false, types.StringValue("other-token"), "other-token"},
		{"whitespace environment is unset", "  ", false, types.StringNull(), ""},
		{"nothing set", "", true, types.StringNull(), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, "BONEZ_TOKEN", tc.env, tc.envUnset)
			if got := resolveToken(tc.configured); got != tc.want {
				t.Fatalf("resolveToken() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveWorkspaceID(t *testing.T) {
	cases := []struct {
		name       string
		env        string
		envUnset   bool
		configured types.String
		want       string
	}{
		{"unset when argument and environment are null", "", true, types.StringNull(), ""},
		{"environment when argument is null", "ws-123", false, types.StringNull(), "ws-123"},
		{"whitespace argument falls back to environment", "ws-123", false, types.StringValue("  "), "ws-123"},
		{"empty argument falls back to environment", "ws-123", false, types.StringValue(""), "ws-123"},
		{"argument wins over environment", "ws-456", false, types.StringValue("ws-123"), "ws-123"},
		{"whitespace environment is unset", "  ", false, types.StringNull(), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, "BONEZ_WORKSPACE_ID", tc.env, tc.envUnset)
			if got := resolveWorkspaceID(tc.configured); got != tc.want {
				t.Fatalf("resolveWorkspaceID() = %q, want %q", got, tc.want)
			}
		})
	}
}

// workspaceServer answers the workspace endpoint with the given status and ID and counts requests.
func workspaceServer(t *testing.T, status int, id string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"code":"unauthenticated"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"` + id + `","slug":"example"}`))
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func TestConfigurePinsWorkspace(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)
	setEnv(t, "BONEZ_WORKSPACE_ID", "", true)
	server, requests := workspaceServer(t, http.StatusOK, "ws-123")
	baseURL := stringValue(server.URL)

	t.Run("unset makes no workspace request", func(t *testing.T) {
		requests.Store(0)
		assertClient(t, configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL}))
		if n := requests.Load(); n != 0 {
			t.Fatalf("requests = %d, want 0", n)
		}
	})
	t.Run("matching argument passes", func(t *testing.T) {
		requests.Store(0)
		assertClient(t, configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL, "workspace_id": stringValue("ws-123")}))
		if n := requests.Load(); n != 1 {
			t.Fatalf("requests = %d, want 1", n)
		}
	})
	t.Run("mismatched argument is attributed to workspace_id", func(t *testing.T) {
		requests.Store(0)
		resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL, "workspace_id": stringValue("ws-456")})
		if resp.ResourceData != nil || resp.DataSourceData != nil {
			t.Fatalf("data set on mismatch: %T, %T", resp.ResourceData, resp.DataSourceData)
		}
		d := onlyError(t, resp.Diagnostics)
		if d.Summary() != "Bonez workspace mismatch" {
			t.Fatalf("summary = %q", d.Summary())
		}
		pd, ok := d.(diag.DiagnosticWithPath)
		if !ok || !pd.Path().Equal(path.Root("workspace_id")) {
			t.Fatalf("diagnostic path = %v, want workspace_id", d)
		}
		if strings.Contains(d.Detail(), "ws-123") {
			t.Fatalf("detail %q must not echo the server workspace", d.Detail())
		}
		if n := requests.Load(); n != 1 {
			t.Fatalf("requests = %d, want 1", n)
		}
	})
	t.Run("mismatched environment alone is rejected", func(t *testing.T) {
		setEnv(t, "BONEZ_WORKSPACE_ID", "ws-456", false)
		resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL})
		if d := onlyError(t, resp.Diagnostics); d.Summary() != "Bonez workspace mismatch" {
			t.Fatalf("summary = %q", d.Summary())
		}
	})
	t.Run("argument wins over mismatched environment", func(t *testing.T) {
		setEnv(t, "BONEZ_WORKSPACE_ID", "ws-456", false)
		assertClient(t, configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL, "workspace_id": stringValue("ws-123")}))
	})
	t.Run("unauthorized lookup is not a mismatch", func(t *testing.T) {
		unauthorized, _ := workspaceServer(t, http.StatusUnauthorized, "")
		resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": stringValue(unauthorized.URL), "workspace_id": stringValue("ws-123")})
		if resp.ResourceData != nil {
			t.Fatalf("ResourceData = %T, want nil on error", resp.ResourceData)
		}
		d := onlyError(t, resp.Diagnostics)
		if d.Summary() != "Cannot verify Bonez workspace" {
			t.Fatalf("summary = %q", d.Summary())
		}
		if !strings.Contains(d.Detail(), "HTTP 401") {
			t.Fatalf("detail = %q, want HTTP 401", d.Detail())
		}
	})
}
