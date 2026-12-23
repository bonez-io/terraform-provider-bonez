package provider

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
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

// configureProvider runs the provider's Configure with the given base_url and token values.
func configureProvider(t *testing.T, baseURL, token tftypes.Value) provider.ConfigureResponse {
	t.Helper()
	ctx := context.Background()
	p := New()
	var schemaResp provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &schemaResp)

	objType := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"base_url": tftypes.String, "token": tftypes.String}}
	raw := tftypes.NewValue(objType, map[string]tftypes.Value{
		"base_url": baseURL,
		"token":    token,
	})
	var resp provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{Config: tfsdk.Config{Raw: raw, Schema: schemaResp.Schema}}, &resp)
	return resp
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
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertClient(t, configureProvider(t, nullString(), nullString()))
}

func TestConfigureRejectsRenamedURLVariable(t *testing.T) {
	setEnv(t, "BONEZ_URL", "https://qa.gateway.bonez.io", false)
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
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertClient(t, configureProvider(t, nullString(), stringValue("")))
}

func TestConfigureRequiresToken(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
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
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertOriginError(t, configureProvider(t, nullString(), nullString()))
}

func TestConfigureUsesBaseURLArgument(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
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
}

func TestConfigureTreatsWhitespaceTokenAsUnset(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	resp := configureProvider(t, nullString(), stringValue("  "))
	assertClient(t, resp)
}

func TestConfigureWhitespaceEnvTokenRequiresToken(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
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
