// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// TestMain clears BONEZ_URL, BONEZ_WORKSPACE_ID and the client credentials so that a developer's shell cannot affect the tests.
func TestMain(m *testing.M) {
	os.Unsetenv("BONEZ_URL")
	os.Unsetenv("BONEZ_WORKSPACE_ID")
	os.Unsetenv("BONEZ_CLIENT_ID")
	os.Unsetenv("BONEZ_CLIENT_SECRET")
	os.Exit(m.Run())
}

// TestSchemasAreDescribed keeps the generated registry reference complete.
func TestSchemasAreDescribed(t *testing.T) {
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || len(resp.Diagnostics) != 0 {
		t.Fatalf("GetProviderSchema() = %v %v", resp.Diagnostics, err)
	}
	var missing []string
	var walk func(string, []*tfprotov6.SchemaAttribute)
	walk = func(prefix string, attributes []*tfprotov6.SchemaAttribute) {
		for _, a := range attributes {
			if strings.TrimSpace(a.Description) == "" {
				missing = append(missing, prefix+"."+a.Name)
			}
			if a.NestedType != nil {
				walk(prefix+"."+a.Name, a.NestedType.Attributes)
			}
		}
	}
	var block func(string, *tfprotov6.SchemaBlock)
	block = func(prefix string, b *tfprotov6.SchemaBlock) {
		if strings.TrimSpace(b.Description) == "" {
			missing = append(missing, prefix)
		}
		walk(prefix, b.Attributes)
		for _, nested := range b.BlockTypes {
			block(prefix+"."+nested.TypeName, nested.Block)
		}
	}
	block("provider", resp.Provider.Block)
	for name, schema := range resp.ResourceSchemas {
		block("resource."+name, schema.Block)
	}
	for name, schema := range resp.DataSourceSchemas {
		block("data."+name, schema.Block)
	}
	if len(missing) != 0 {
		slices.Sort(missing)
		t.Fatalf("%d without a description:\n%s", len(missing), strings.Join(missing, "\n"))
	}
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

func TestMetadataReportsVersion(t *testing.T) {
	var resp provider.MetadataResponse
	New("1.2.3")().Metadata(context.Background(), provider.MetadataRequest{}, &resp)
	if resp.TypeName != "bonez" || resp.Version != "1.2.3" {
		t.Fatalf("Metadata() = %q %q, want bonez 1.2.3", resp.TypeName, resp.Version)
	}
}

// configureProviderWith runs the provider's Configure with the given attribute values; missing attributes are null.
func configureProviderWith(t *testing.T, values map[string]tftypes.Value) provider.ConfigureResponse {
	t.Helper()
	ctx := context.Background()
	p := New("test")()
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
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertClient(t, configureProvider(t, nullString(), nullString()))
}

func TestConfigureRejectsRenamedURLVariable(t *testing.T) {
	setEnv(t, "BONEZ_URL", "https://qa.gateway.bonez.io", false)
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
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
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertClient(t, configureProvider(t, nullString(), stringValue("")))
}

func TestConfigureRequiresToken(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "", true)

	resp := configureProvider(t, nullString(), nullString())
	d := onlyError(t, resp.Diagnostics)
	if d.Summary() != "Invalid Bonez configuration" {
		t.Fatalf("summary = %q", d.Summary())
	}
	const wantDetail = "Set token (or BONEZ_TOKEN) or client_id and client_secret (or BONEZ_CLIENT_ID and BONEZ_CLIENT_SECRET)."
	if d.Detail() != wantDetail {
		t.Fatalf("detail = %q, want %q", d.Detail(), wantDetail)
	}
}

func TestConfigureValidatesEnvURL(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "http://gateway.bonez.io", false)
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	assertOriginError(t, configureProvider(t, nullString(), nullString()))
}

func TestConfigureUsesBaseURLArgument(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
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
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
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
	t.Run("unknown organization_id", func(t *testing.T) {
		resp := configureProviderWith(t, map[string]tftypes.Value{"organization_id": unknown})
		if d := onlyError(t, resp.Diagnostics); d.Summary() != "Unknown Bonez configuration" {
			t.Fatalf("summary = %q", d.Summary())
		}
	})
}

func TestConfigureTreatsWhitespaceTokenAsUnset(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)

	resp := configureProvider(t, nullString(), stringValue("  "))
	assertClient(t, resp)
}

func TestConfigureWhitespaceEnvTokenRequiresToken(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "  ", false)

	d := onlyError(t, configureProvider(t, nullString(), nullString()).Diagnostics)
	if d.Summary() != "Invalid Bonez configuration" {
		t.Fatalf("summary = %q", d.Summary())
	}
	const wantDetail = "Set token (or BONEZ_TOKEN) or client_id and client_secret (or BONEZ_CLIENT_ID and BONEZ_CLIENT_SECRET)."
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

func TestResolveOrganizationID(t *testing.T) {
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
			setEnv(t, "BONEZ_ORGANIZATION_ID", tc.env, tc.envUnset)
			if got := resolveOrganizationID(tc.configured); got != tc.want {
				t.Fatalf("resolveOrganizationID() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRenamedWorkspaceVariable checks that BONEZ_WORKSPACE_ID cannot silently skip the organization check, and that a conflict fails before any request.
func TestRenamedWorkspaceVariable(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_TOKEN", "fixture-admin", false)
	server, requests := workspaceServer(t, http.StatusOK, "org-123")
	baseURL := stringValue(server.URL)

	cases := []struct {
		name         string
		env          map[string]string // absent keys are unset
		arg          tftypes.Value
		wantErr      bool
		wantRequests int32
	}{
		{"only the renamed variable fails", map[string]string{"BONEZ_WORKSPACE_ID": "org-123"}, nullString(), true, 0},
		{"renamed variable differing from the new one fails", map[string]string{"BONEZ_WORKSPACE_ID": "org-123", "BONEZ_ORGANIZATION_ID": "org-456"}, nullString(), true, 0},
		{"blank new variable does not match the renamed one", map[string]string{"BONEZ_WORKSPACE_ID": "org-123", "BONEZ_ORGANIZATION_ID": " "}, nullString(), true, 0},
		{"both variables equal pass", map[string]string{"BONEZ_WORKSPACE_ID": "org-123", "BONEZ_ORGANIZATION_ID": "org-123"}, nullString(), false, 1},
		{"argument wins over the renamed variable", map[string]string{"BONEZ_WORKSPACE_ID": "org-456"}, stringValue("org-123"), false, 1},
		{"argument wins over both variables", map[string]string{"BONEZ_WORKSPACE_ID": "org-456", "BONEZ_ORGANIZATION_ID": "org-789"}, stringValue("org-123"), false, 1},
		{"whitespace renamed variable is unset", map[string]string{"BONEZ_WORKSPACE_ID": "  "}, nullString(), false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"BONEZ_WORKSPACE_ID", "BONEZ_ORGANIZATION_ID"} {
				value, ok := tc.env[key]
				setEnv(t, key, value, !ok)
			}
			requests.Store(0)
			resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL, "organization_id": tc.arg})
			if tc.wantErr {
				d := onlyError(t, resp.Diagnostics)
				if d.Summary() != "Invalid Bonez configuration" || !strings.Contains(d.Detail(), "BONEZ_WORKSPACE_ID was renamed to BONEZ_ORGANIZATION_ID. It is not used") {
					t.Fatalf("diagnostic = %q: %q", d.Summary(), d.Detail())
				}
				if strings.Contains(d.Detail(), "org-") {
					t.Fatalf("detail %q must not print a value", d.Detail())
				}
				if resp.ResourceData != nil || resp.DataSourceData != nil {
					t.Fatal("client configured despite the error")
				}
			} else {
				assertClient(t, resp)
			}
			if n := requests.Load(); n != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", n, tc.wantRequests)
			}
		})
	}
}

// upgradeV0 runs the version 0 upgrader of r over saved values; attributes that saved leaves out are null.
func upgradeV0(t *testing.T, r resource.Resource, saved map[string]tftypes.Value) map[string]tftypes.Value {
	t.Helper()
	ctx := context.Background()
	upgrader := r.(resource.ResourceWithUpgradeState).UpgradeState(ctx)[0]
	var current resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &current)
	prior := upgrader.PriorSchema.Type().TerraformType(ctx).(tftypes.Object)
	values := map[string]tftypes.Value{}
	for name, typ := range prior.AttributeTypes {
		values[name] = tftypes.NewValue(typ, nil)
	}
	for name, v := range saved {
		values[name] = v
	}
	req := resource.UpgradeStateRequest{State: &tfsdk.State{Schema: *upgrader.PriorSchema, Raw: tftypes.NewValue(prior, values)}}
	resp := resource.UpgradeStateResponse{State: tfsdk.State{Schema: current.Schema}}
	upgrader.StateUpgrader(ctx, req, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("upgrade diagnostics: %v", resp.Diagnostics)
	}
	var out map[string]tftypes.Value
	if err := resp.State.Raw.As(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// withValue returns a copy of values with name set to value.
func withValue(values map[string]tftypes.Value, name string, value tftypes.Value) map[string]tftypes.Value {
	out := map[string]tftypes.Value{name: value}
	for key, v := range values {
		if key != name {
			out[key] = v
		}
	}
	return out
}

func assertSameState(t *testing.T, got, want map[string]tftypes.Value) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("upgraded attributes = %v, want %v", got, want)
	}
	for name, v := range want {
		if g, ok := got[name]; !ok || !g.Equal(v) {
			t.Fatalf("%s = %v, want %v", name, g, v)
		}
	}
}

// TestUpgradeStateV0 checks that the saved binding moves to organization_id and nothing else changes.
func TestUpgradeStateV0(t *testing.T) {
	skill := map[string]tftypes.Value{
		"name": stringValue("review"), "description": stringValue("Reviewed"), "body": stringValue("Body"),
		"id": stringValue("skill-1"), "read_only": tftypes.NewValue(tftypes.Bool, false),
		"revision": tftypes.NewValue(tftypes.Number, 3), "etag": stringValue(`"v3"`),
	}
	rig := map[string]tftypes.Value{
		"rig_id": stringValue("review-rig"), "spec_json": stringValue("{}"), "etag": stringValue(`"v1"`),
		"ready":          tftypes.NewValue(tftypes.Bool, true),
		"blocked_models": tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, []tftypes.Value{stringValue("gpt")}),
	}
	resources := []struct {
		name  string
		res   resource.Resource
		saved map[string]tftypes.Value
	}{{"skill", &skillResource{}, skill}, {"rig", &rigResource{}, rig}}
	for _, r := range resources {
		t.Run(r.name+" keeps the binding and other values", func(t *testing.T) {
			saved := withValue(r.saved, "workspace_id", stringValue("org_saved"))
			assertSameState(t, upgradeV0(t, r.res, saved), withValue(r.saved, "organization_id", stringValue("org_saved")))
		})
		t.Run(r.name+" keeps a null binding null", func(t *testing.T) {
			saved := withValue(r.saved, "workspace_id", nullString())
			assertSameState(t, upgradeV0(t, r.res, saved), withValue(r.saved, "organization_id", nullString()))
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
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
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
		assertClient(t, configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL, "organization_id": stringValue("ws-123")}))
		if n := requests.Load(); n != 1 {
			t.Fatalf("requests = %d, want 1", n)
		}
	})
	t.Run("mismatched argument is attributed to organization_id", func(t *testing.T) {
		requests.Store(0)
		resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL, "organization_id": stringValue("ws-456")})
		if resp.ResourceData != nil || resp.DataSourceData != nil {
			t.Fatalf("data set on mismatch: %T, %T", resp.ResourceData, resp.DataSourceData)
		}
		d := onlyError(t, resp.Diagnostics)
		if d.Summary() != "Bonez organization mismatch" {
			t.Fatalf("summary = %q", d.Summary())
		}
		pd, ok := d.(diag.DiagnosticWithPath)
		if !ok || !pd.Path().Equal(path.Root("organization_id")) {
			t.Fatalf("diagnostic path = %v, want organization_id", d)
		}
		if strings.Contains(d.Detail(), "ws-123") {
			t.Fatalf("detail %q must not echo the server workspace", d.Detail())
		}
		if n := requests.Load(); n != 1 {
			t.Fatalf("requests = %d, want 1", n)
		}
	})
	t.Run("mismatched environment alone is rejected", func(t *testing.T) {
		setEnv(t, "BONEZ_ORGANIZATION_ID", "ws-456", false)
		resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL})
		if d := onlyError(t, resp.Diagnostics); d.Summary() != "Bonez organization mismatch" {
			t.Fatalf("summary = %q", d.Summary())
		}
	})
	t.Run("argument wins over mismatched environment", func(t *testing.T) {
		setEnv(t, "BONEZ_ORGANIZATION_ID", "ws-456", false)
		assertClient(t, configureProviderWith(t, map[string]tftypes.Value{"base_url": baseURL, "organization_id": stringValue("ws-123")}))
	})
	t.Run("unauthorized lookup is not a mismatch", func(t *testing.T) {
		unauthorized, _ := workspaceServer(t, http.StatusUnauthorized, "")
		resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": stringValue(unauthorized.URL), "organization_id": stringValue("ws-123")})
		if resp.ResourceData != nil {
			t.Fatalf("ResourceData = %T, want nil on error", resp.ResourceData)
		}
		d := onlyError(t, resp.Diagnostics)
		if d.Summary() != "Cannot verify Bonez organization" {
			t.Fatalf("summary = %q", d.Summary())
		}
		if !strings.Contains(d.Detail(), "HTTP 401") {
			t.Fatalf("detail = %q, want HTTP 401", d.Detail())
		}
	})
}

const testClientID = "svc_0123456789abcdef0123456789abcdef"

func TestResolveCredentials(t *testing.T) {
	cases := []struct {
		name                    string
		env                     map[string]string // absent keys are unset
		token, clientID, secret types.String
		want                    credentials
		wantErr                 string
	}{
		{"block token beats environment pair", map[string]string{"BONEZ_CLIENT_ID": testClientID, "BONEZ_CLIENT_SECRET": "s"}, types.StringValue("block"), types.StringNull(), types.StringNull(), credentials{token: "block"}, ""},
		{"block token with block client_id", nil, types.StringValue("block"), types.StringValue(testClientID), types.StringNull(), credentials{}, "Set either token or client_id and client_secret, not both."},
		{"block token with block client_secret", nil, types.StringValue("block"), types.StringNull(), types.StringValue("s"), credentials{}, "Set either token or client_id and client_secret, not both."},
		{"block pair", nil, types.StringNull(), types.StringValue(testClientID), types.StringValue("s"), credentials{clientID: testClientID, clientSecret: "s"}, ""},
		{"block client_id with environment secret", map[string]string{"BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringValue(testClientID), types.StringNull(), credentials{clientID: testClientID, clientSecret: "s"}, ""},
		{"block client_secret with environment id", map[string]string{"BONEZ_CLIENT_ID": testClientID}, types.StringNull(), types.StringNull(), types.StringValue("s"), credentials{clientID: testClientID, clientSecret: "s"}, ""},
		{"block client_id without any secret", nil, types.StringNull(), types.StringValue(testClientID), types.StringNull(), credentials{}, "Set client_secret (or BONEZ_CLIENT_SECRET)."},
		{"block client_id never falls back to stale BONEZ_TOKEN", map[string]string{"BONEZ_TOKEN": "stale"}, types.StringNull(), types.StringValue(testClientID), types.StringNull(), credentials{}, "Set client_secret (or BONEZ_CLIENT_SECRET)."},
		{"block pair beats stale BONEZ_TOKEN", map[string]string{"BONEZ_TOKEN": "stale"}, types.StringNull(), types.StringValue(testClientID), types.StringValue("s"), credentials{clientID: testClientID, clientSecret: "s"}, ""},
		{"environment token", map[string]string{"BONEZ_TOKEN": "env"}, types.StringNull(), types.StringNull(), types.StringNull(), credentials{token: "env"}, ""},
		{"environment token beats environment pair", map[string]string{"BONEZ_TOKEN": "env", "BONEZ_CLIENT_ID": testClientID, "BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringNull(), types.StringNull(), credentials{token: "env"}, ""},
		{"environment pair", map[string]string{"BONEZ_CLIENT_ID": testClientID, "BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringNull(), types.StringNull(), credentials{clientID: testClientID, clientSecret: "s"}, ""},
		{"environment id without secret", map[string]string{"BONEZ_CLIENT_ID": testClientID}, types.StringNull(), types.StringNull(), types.StringNull(), credentials{}, "Set client_secret (or BONEZ_CLIENT_SECRET)."},
		{"environment secret without id", map[string]string{"BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringNull(), types.StringNull(), credentials{}, "Set client_id (or BONEZ_CLIENT_ID)."},
		{"nothing set", nil, types.StringNull(), types.StringNull(), types.StringNull(), credentials{}, "Set token (or BONEZ_TOKEN) or client_id and client_secret (or BONEZ_CLIENT_ID and BONEZ_CLIENT_SECRET)."},
		{"whitespace block token is unset", map[string]string{"BONEZ_TOKEN": "env"}, types.StringValue("  "), types.StringNull(), types.StringNull(), credentials{token: "env"}, ""},
		{"whitespace block client_id is an error, not the environment", map[string]string{"BONEZ_CLIENT_ID": testClientID, "BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringValue(" "), types.StringNull(), credentials{}, "client_id is blank. Set a service account ID or remove the argument."},
		{"empty block client_id with environment pair", map[string]string{"BONEZ_CLIENT_ID": testClientID, "BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringValue(""), types.StringNull(), credentials{}, "client_id is blank. Set a service account ID or remove the argument."},
		{"blank block client_secret never falls to stale BONEZ_TOKEN", map[string]string{"BONEZ_TOKEN": "stale", "BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringValue(testClientID), types.StringValue("  "), credentials{}, "client_secret is blank. Set the secret or remove the argument."},
		{"blank block pair with BONEZ_TOKEN set", map[string]string{"BONEZ_TOKEN": "stale"}, types.StringNull(), types.StringValue(""), types.StringValue(" "), credentials{}, "client_id is blank. Set a service account ID or remove the argument."},
		{"blank block pair with environment pair", map[string]string{"BONEZ_CLIENT_ID": testClientID, "BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringValue(" "), types.StringValue(""), credentials{}, "client_id is blank. Set a service account ID or remove the argument."},
		{"null block client_secret is omitted", map[string]string{"BONEZ_CLIENT_SECRET": "s"}, types.StringNull(), types.StringValue(testClientID), types.StringNull(), credentials{clientID: testClientID, clientSecret: "s"}, ""},
		{"whitespace environment token is unset", map[string]string{"BONEZ_TOKEN": "  "}, types.StringNull(), types.StringNull(), types.StringNull(), credentials{}, "Set token (or BONEZ_TOKEN) or client_id and client_secret (or BONEZ_CLIENT_ID and BONEZ_CLIENT_SECRET)."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"BONEZ_TOKEN", "BONEZ_CLIENT_ID", "BONEZ_CLIENT_SECRET"} {
				value, ok := tc.env[key]
				setEnv(t, key, value, !ok)
			}
			got, err := resolveCredentials(tc.token, tc.clientID, tc.secret)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("resolveCredentials() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("resolveCredentials() = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

// tokenGateway serves the token route with the given status and body, and the workspace route for organizationID.
func tokenGateway(t *testing.T, status int, body, organizationID string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1alpha1/oauth/token":
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		case "/api/v1alpha1/workspace":
			_, _ = w.Write([]byte(`{"id":"` + organizationID + `","slug":"example"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestConfigureClientCredentials(t *testing.T) {
	setEnv(t, "BONEZ_BASE_URL", "", true)
	setEnv(t, "BONEZ_ORGANIZATION_ID", "", true)
	setEnv(t, "BONEZ_TOKEN", "", true)
	pair := map[string]tftypes.Value{"client_id": stringValue(testClientID), "client_secret": stringValue("secret")}

	t.Run("verifies the workspace", func(t *testing.T) {
		server := tokenGateway(t, http.StatusOK, `{"access_token":"bws_test","token_type":"Bearer","expires_in":3600,"scope":"workspace.terraform"}`, "ws-123")
		resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": stringValue(server.URL), "client_id": pair["client_id"], "client_secret": pair["client_secret"]})
		assertClient(t, resp)
	})
	t.Run("rejected pair is an authentication error", func(t *testing.T) {
		server := tokenGateway(t, http.StatusUnauthorized, `{"error":"invalid_client","ref":"r1"}`, "ws-123")
		resp := configureProviderWith(t, map[string]tftypes.Value{"base_url": stringValue(server.URL), "client_id": pair["client_id"], "client_secret": pair["client_secret"]})
		if resp.ResourceData != nil {
			t.Fatal("client configured despite the error")
		}
		d := onlyError(t, resp.Diagnostics)
		if d.Summary() != "Cannot authenticate to Bonez" || !strings.Contains(d.Detail(), "rejected the client ID and secret pair") {
			t.Fatalf("diagnostic = %q: %q", d.Summary(), d.Detail())
		}
		if strings.Contains(d.Detail(), "invalid_client") {
			t.Fatalf("detail %q echoes server text", d.Detail())
		}
	})
	t.Run("malformed client_id is rejected without echo", func(t *testing.T) {
		resp := configureProviderWith(t, map[string]tftypes.Value{"client_id": stringValue("svc_NOT-A-VALID-ID"), "client_secret": stringValue("secret")})
		d := onlyError(t, resp.Diagnostics)
		if d.Summary() != "Invalid Bonez configuration" || !strings.Contains(d.Detail(), "client_id must be a service account ID") || strings.Contains(d.Detail(), "NOT-A-VALID") {
			t.Fatalf("diagnostic = %q: %q", d.Summary(), d.Detail())
		}
	})
	t.Run("unknown client_secret", func(t *testing.T) {
		resp := configureProviderWith(t, map[string]tftypes.Value{"client_id": pair["client_id"], "client_secret": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)})
		if d := onlyError(t, resp.Diagnostics); d.Summary() != "Unknown Bonez configuration" {
			t.Fatalf("summary = %q", d.Summary())
		}
	})
	t.Run("token and pair in the block", func(t *testing.T) {
		resp := configureProviderWith(t, map[string]tftypes.Value{"token": stringValue("fixture-admin"), "client_id": pair["client_id"]})
		if d := onlyError(t, resp.Diagnostics); d.Summary() != "Invalid Bonez configuration" {
			t.Fatalf("summary = %q", d.Summary())
		}
	})
}

func TestAuthErrorMessages(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		summary string
		detail  string
	}{
		{"401", &client.TokenError{Status: 401}, "Cannot authenticate to Bonez", "the secret is not revoked"},
		{"400", &client.TokenError{Status: 400}, "Cannot authenticate to Bonez", "enabled for the workspace API"},
		{"400 grant", &client.TokenError{Status: 400}, "Cannot authenticate to Bonez", "workspace.terraform"},
		{"workspace check 401", &client.RenewalError{Err: &client.APIError{Status: 401}}, "Cannot authenticate to Bonez", "HTTP 401, so the request was not accepted. Check base_url"},
		{"workspace check 403", &client.RenewalError{Err: &client.APIError{Status: 403}}, "Cannot authenticate to Bonez", "HTTP 403, so the request was not accepted. Service accounts need"},
		{"workspace check 404", &client.RenewalError{Err: &client.APIError{Status: 404}}, "Cannot authenticate to Bonez", "HTTP 404, so the request was not accepted. Check base_url"},
		{"workspace check 503", &client.RenewalError{Err: &client.APIError{Status: 503}}, "Cannot authenticate to Bonez", "HTTP 503, so the request was not accepted. The gateway is unavailable."},
		{"no response", &client.TokenError{}, "Cannot authenticate to Bonez", "Try again."},
		{"429", &client.TokenError{Status: 429}, "Cannot authenticate to Bonez", "Try again."},
		{"503", &client.TokenError{Status: 503}, "Cannot authenticate to Bonez", "Try again."},
		{"malformed", &client.TokenError{Status: 200}, "Cannot authenticate to Bonez", "invalid token response"},
		{"redirect", &client.TokenError{Status: 302}, "Cannot authenticate to Bonez", "may not serve client credentials"},
		{"not found", &client.TokenError{Status: 404}, "Cannot authenticate to Bonez", "may not serve client credentials"},
		{"workspace changed", client.ErrOrganizationChanged, "Bonez organization changed", "fresh plan"},
		{"workspace mismatch", client.ErrOrganizationMismatch, "Bonez organization mismatch", "organization_id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var diags diag.Diagnostics
			if !authError(&diags, tc.err) {
				t.Fatalf("authError(%v) = false", tc.err)
			}
			d := onlyError(t, diags)
			if d.Summary() != tc.summary || !strings.Contains(d.Detail(), tc.detail) {
				t.Fatalf("diagnostic = %q: %q, want %q containing %q", d.Summary(), d.Detail(), tc.summary, tc.detail)
			}
		})
	}
	var diags diag.Diagnostics
	if authError(&diags, &client.APIError{Status: 401}) || diags.HasError() {
		t.Fatal("authError handled an API error")
	}
}

// probeGateway issues client credentials tokens. Tokens minted after probe is set fail the workspace check that way.
type probeGateway struct {
	server *httptest.Server

	mu        sync.Mutex
	lifetime  int64
	probe     string
	reject    bool
	minted    int
	tokens    map[string]bool
	poisoned  map[string]bool
	writes    int
	dropSkill bool
}

func newProbeGateway(t *testing.T, lifetime int64) *probeGateway {
	t.Helper()
	g := &probeGateway{lifetime: lifetime, tokens: map[string]bool{}, poisoned: map[string]bool{}}
	g.server = httptest.NewServer(g)
	t.Cleanup(g.server.Close)
	return g
}

func (g *probeGateway) set(change func(*probeGateway)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g)
}

func (g *probeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch r.URL.Path {
	case "/api/v1alpha1/oauth/token":
		g.minted++
		token = fmt.Sprintf("bws_%d", g.minted)
		g.tokens[token] = true
		g.poisoned[token] = g.probe != ""
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":%d}`, token, g.lifetime)
		return
	case "/api/v1alpha1/workspace":
		if !g.tokens[token] {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if g.poisoned[token] {
			switch g.probe {
			case "drop":
				conn, _, _ := w.(http.Hijacker).Hijack()
				_ = conn.Close()
			case "empty":
				_, _ = io.WriteString(w, `{}`)
			case "403":
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"code":"forbidden"}`)
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"code":"unavailable"}`)
			}
			return
		}
		_, _ = io.WriteString(w, `{"id":"ws-123","slug":"example"}`)
		return
	}
	if !g.tokens[token] {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if g.reject {
		g.reject = false
		delete(g.tokens, token)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if g.dropSkill {
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
		return
	}
	g.writes++
	_, _ = io.WriteString(w, `{}`)
}

// TestRenewalFailureIsNotReportedAsUnknownOutcome runs a failed renewal through the skill and rig error mapping.
func TestRenewalFailureIsNotReportedAsUnknownOutcome(t *testing.T) {
	ctx := context.Background()
	spec := client.Spec{Description: "Review", Body: "Check the change."}
	for _, mode := range []string{"drop", "empty", "403", "503"} {
		for _, path := range []string{"time-based before the first send", "after a 401"} {
			t.Run(mode+", "+path, func(t *testing.T) {
				t.Parallel()
				lifetime := int64(3600)
				if strings.HasPrefix(path, "time") {
					lifetime = 1
				}
				g := newProbeGateway(t, lifetime)
				c, err := client.NewClientCredentials(g.server.URL, testClientID, "secret")
				if err != nil {
					t.Fatal(err)
				}
				bound, err := c.BindOrganization(ctx)
				if err != nil {
					t.Fatal(err)
				}
				g.set(func(g *probeGateway) { g.probe, g.reject = mode, !strings.HasPrefix(path, "time") })
				if strings.HasPrefix(path, "time") {
					time.Sleep(1100 * time.Millisecond) // the first token expires, so the write renews before sending
				}
				_, err = bound.Create(ctx, "review", spec)
				if err == nil {
					t.Fatal("Create() succeeded")
				}
				g.mu.Lock()
				writes := g.writes
				g.mu.Unlock()
				if writes != 0 {
					t.Fatalf("accepted writes = %d, want 0", writes)
				}
				var skill, rig diag.Diagnostics
				skillError(&skill, "create", err)
				rigError(&rig, "create", err)
				errs := append(skill.Errors(), rig.Errors()...)
				if len(errs) != 2 {
					t.Fatalf("diagnostics = %v and %v, want one error each", skill, rig)
				}
				for _, d := range errs {
					if d.Summary() != "Cannot authenticate to Bonez" || !strings.Contains(d.Detail(), "not accepted") {
						t.Fatalf("diagnostic = %q: %q", d.Summary(), d.Detail())
					}
					if strings.Contains(d.Detail(), "may be unknown") {
						t.Fatalf("detail %q blames the write", d.Detail())
					}
					// Only the workspace check's own status is shown, and only when it answered with an error.
					status := mode == "403" || mode == "503"
					if strings.Contains(d.Detail(), "HTTP") != status || status && !strings.Contains(d.Detail(), "workspace check returned HTTP "+mode) {
						t.Fatalf("detail %q does not report the workspace check status correctly", d.Detail())
					}
				}
			})
		}
	}
}

// TestFirstSignInReportsWorkspaceStatus covers Configure, where the workspace check fails before any token is accepted.
func TestFirstSignInReportsWorkspaceStatus(t *testing.T) {
	for _, mode := range []string{"403", "503"} {
		t.Run(mode, func(t *testing.T) {
			g := newProbeGateway(t, 3600)
			g.set(func(g *probeGateway) { g.probe = mode })
			c, err := client.NewClientCredentials(g.server.URL, testClientID, "secret")
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.BindOrganization(context.Background())
			var diags diag.Diagnostics
			workspaceError(&diags, err)
			if d := onlyError(t, diags); !strings.Contains(d.Detail(), "workspace check returned HTTP "+mode) {
				t.Fatalf("detail = %q, want the workspace check status", d.Detail())
			}
		})
	}
}

// TestResendConnectionDropIsNotRenewalFailure checks that a connection lost after a renewal and a resend
// is reported as an outcome that may be unknown, not as a request that was not accepted.
func TestResendConnectionDropIsNotRenewalFailure(t *testing.T) {
	ctx := context.Background()
	spec := client.Spec{Description: "Review", Body: "Check the change."}
	g := newProbeGateway(t, 3600)
	c, err := client.NewClientCredentials(g.server.URL, testClientID, "secret")
	if err != nil {
		t.Fatal(err)
	}
	bound, err := c.BindOrganization(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g.set(func(g *probeGateway) { g.reject, g.dropSkill = true, true })
	_, err = bound.Create(ctx, "review", spec)
	if err == nil {
		t.Fatal("Create() succeeded")
	}
	var renewal *client.RenewalError
	if errors.As(err, &renewal) {
		t.Fatalf("resend drop reported as a renewal failure: %v", err)
	}
	var diags diag.Diagnostics
	skillError(&diags, "create", err)
	errs := diags.Errors()
	if len(errs) != 1 || !strings.Contains(errs[0].Detail(), "may be unknown") {
		t.Fatalf("diagnostics = %v, want an outcome that may be unknown", diags)
	}
}
