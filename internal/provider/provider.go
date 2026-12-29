// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const defaultBaseURL = "https://gateway.bonez.io"

type bonezProvider struct{ version string }

// New returns a factory for the provider built as the given version.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &bonezProvider{version: version} }
}

func resolveBaseURL(configured types.String) string {
	if !configured.IsNull() {
		return strings.TrimSpace(configured.ValueString())
	}
	if env := strings.TrimSpace(os.Getenv("BONEZ_BASE_URL")); env != "" {
		return env
	}
	return defaultBaseURL
}

// onlyRenamedURLSet reports whether BONEZ_URL is the only origin configured.
// Ignoring it would send the token to the default gateway instead.
func onlyRenamedURLSet(configured types.String) bool {
	return configured.IsNull() &&
		strings.TrimSpace(os.Getenv("BONEZ_BASE_URL")) == "" &&
		strings.TrimSpace(os.Getenv("BONEZ_URL")) != ""
}

// renamedWorkspaceConflict reports whether BONEZ_WORKSPACE_ID is set while organization_id is blank and BONEZ_ORGANIZATION_ID is unset or differs.
// The old variable is not read, so ignoring it would send the token without the check the environment asked for.
func renamedWorkspaceConflict(configured types.String) bool {
	renamed := strings.TrimSpace(os.Getenv("BONEZ_WORKSPACE_ID"))
	return configuredValue(configured) == "" && renamed != "" && renamed != strings.TrimSpace(os.Getenv("BONEZ_ORGANIZATION_ID"))
}

// resolveSetting returns the configured value, else the environment variable, with blank values treated as unset.
func resolveSetting(configured types.String, env string) string {
	if value := strings.TrimSpace(configured.ValueString()); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv(env))
}

func resolveToken(configured types.String) string {
	return resolveSetting(configured, "BONEZ_TOKEN")
}

func configuredValue(configured types.String) string {
	return strings.TrimSpace(configured.ValueString())
}

// credentials is either a static token or a service account pair.
type credentials struct {
	token, clientID, clientSecret string
}

// resolveCredentials applies the provider block before the environment, and a token before a client pair within one level.
func resolveCredentials(token, clientID, clientSecret types.String) (credentials, error) {
	// A null argument is omitted; a set but blank one must not fall through to the environment.
	if !clientID.IsNull() && configuredValue(clientID) == "" {
		return credentials{}, errors.New("client_id is blank. Set a service account ID or remove the argument.")
	}
	if !clientSecret.IsNull() && configuredValue(clientSecret) == "" {
		return credentials{}, errors.New("client_secret is blank. Set the secret or remove the argument.")
	}
	blockToken := configuredValue(token) != ""
	blockPair := configuredValue(clientID) != "" || configuredValue(clientSecret) != ""
	switch {
	case blockToken && blockPair:
		return credentials{}, errors.New("Set either token or client_id and client_secret, not both.")
	case blockToken:
		return credentials{token: configuredValue(token)}, nil
	case blockPair:
		return resolvePair(clientID, clientSecret)
	case resolveToken(types.StringNull()) != "":
		return credentials{token: resolveToken(types.StringNull())}, nil
	case resolveSetting(types.StringNull(), "BONEZ_CLIENT_ID") != "" || resolveSetting(types.StringNull(), "BONEZ_CLIENT_SECRET") != "":
		return resolvePair(clientID, clientSecret)
	}
	return credentials{}, errors.New("Set token (or BONEZ_TOKEN) or client_id and client_secret (or BONEZ_CLIENT_ID and BONEZ_CLIENT_SECRET).")
}

func resolvePair(clientID, clientSecret types.String) (credentials, error) {
	creds := credentials{clientID: resolveSetting(clientID, "BONEZ_CLIENT_ID"), clientSecret: resolveSetting(clientSecret, "BONEZ_CLIENT_SECRET")}
	switch {
	case creds.clientID == "":
		return credentials{}, errors.New("Set client_id (or BONEZ_CLIENT_ID).")
	case creds.clientSecret == "":
		return credentials{}, errors.New("Set client_secret (or BONEZ_CLIENT_SECRET).")
	}
	return creds, nil
}

func resolveOrganizationID(configured types.String) string {
	return resolveSetting(configured, "BONEZ_ORGANIZATION_ID")
}

func (p *bonezProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "bonez"
	resp.Version = p.version
}

func (*bonezProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{Description: "Manage Bonez skills and model rigs, and read workspace objects.", Attributes: map[string]schema.Attribute{
		"base_url":        schema.StringAttribute{Optional: true, Description: "The base URL for the Bonez API. Defaults to `https://gateway.bonez.io`. Can also be set with the `BONEZ_BASE_URL` environment variable."},
		"token":           schema.StringAttribute{Optional: true, Sensitive: true, Description: "Bearer token. Can also be set with the `BONEZ_TOKEN` environment variable. Cannot be combined with client_id or client_secret."},
		"client_id":       schema.StringAttribute{Optional: true, Description: "Service account ID (`svc_` followed by 32 lowercase hex digits) for client credentials. Can also be set with the `BONEZ_CLIENT_ID` environment variable."},
		"client_secret":   schema.StringAttribute{Optional: true, Sensitive: true, Description: "Service account secret for client credentials. Can also be set with the `BONEZ_CLIENT_SECRET` environment variable."},
		"organization_id": schema.StringAttribute{Optional: true, Description: "Organization ID the credentials must belong to, for example `org_example`. Can also be set with the `BONEZ_ORGANIZATION_ID` environment variable. The credentials choose the organization; this setting only checks it."},
	}}
}

func (*bonezProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config struct {
		BaseURL        types.String `tfsdk:"base_url"`
		Token          types.String `tfsdk:"token"`
		ClientID       types.String `tfsdk:"client_id"`
		ClientSecret   types.String `tfsdk:"client_secret"`
		OrganizationID types.String `tfsdk:"organization_id"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.BaseURL.IsUnknown() || config.Token.IsUnknown() || config.ClientID.IsUnknown() || config.ClientSecret.IsUnknown() || config.OrganizationID.IsUnknown() {
		resp.Diagnostics.AddError("Unknown Bonez configuration", "The base_url, token, client_id, client_secret and organization_id must be known before planning.")
		return
	}
	if onlyRenamedURLSet(config.BaseURL) {
		resp.Diagnostics.AddError("Invalid Bonez configuration", "BONEZ_URL was renamed to BONEZ_BASE_URL and is no longer read. Set BONEZ_BASE_URL or configure base_url, or unset BONEZ_URL to use "+defaultBaseURL+".")
		return
	}
	if renamedWorkspaceConflict(config.OrganizationID) {
		resp.Diagnostics.AddError("Invalid Bonez configuration", "BONEZ_WORKSPACE_ID was renamed to BONEZ_ORGANIZATION_ID. It is not used, and BONEZ_ORGANIZATION_ID is unset or differs. Set BONEZ_ORGANIZATION_ID to the intended organization or configure organization_id, then unset BONEZ_WORKSPACE_ID.")
		return
	}
	origin := resolveBaseURL(config.BaseURL)
	creds, err := resolveCredentials(config.Token, config.ClientID, config.ClientSecret)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Bonez configuration", err.Error())
		return
	}
	var c *client.Client
	if creds.token != "" {
		c, err = client.New(origin, creds.token)
	} else {
		c, err = client.NewClientCredentials(origin, creds.clientID, creds.clientSecret)
	}
	if err != nil {
		if errors.Is(err, client.ErrInvalidClientID) || errors.Is(err, client.ErrMissingSecret) {
			resp.Diagnostics.AddError("Invalid Bonez configuration", err.Error())
			return
		}
		resp.Diagnostics.AddError("Invalid Bonez configuration", "Check base_url (or BONEZ_BASE_URL); it defaults to https://gateway.bonez.io: "+err.Error())
		return
	}
	id := resolveOrganizationID(config.OrganizationID)
	if id != "" {
		c.ExpectOrganization(id)
	}
	// Client credentials always verify the organization, because no token has been seen yet.
	if id != "" || creds.token == "" {
		if _, err := c.Workspace(ctx); err != nil {
			organizationAttributeError(&resp.Diagnostics, err, path.Root("organization_id"))
			return
		}
	}
	resp.ResourceData = c
	resp.DataSourceData = c
}

func (*bonezProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		func() resource.Resource { return &skillResource{} },
		func() resource.Resource { return &rigResource{} },
	}
}

func (*bonezProvider) DataSources(context.Context) []func() datasource.DataSource {
	sources := append(discoverySources(), inventorySources()...)
	return append(sources, func() datasource.DataSource { return &skillDataSource{} })
}
