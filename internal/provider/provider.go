package provider

import (
	"context"
	"os"
	"strings"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const defaultBaseURL = "https://gateway.bonez.io"

type bonezProvider struct{}

func New() provider.Provider { return &bonezProvider{} }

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

func resolveToken(configured types.String) string {
	if token := strings.TrimSpace(configured.ValueString()); token != "" {
		return token
	}
	return strings.TrimSpace(os.Getenv("BONEZ_TOKEN"))
}

func (*bonezProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "bonez"
	resp.Version = "dev"
}

func (*bonezProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{Attributes: map[string]schema.Attribute{
		"base_url": schema.StringAttribute{Optional: true, Description: "The base URL for the Bonez API. Defaults to `https://gateway.bonez.io`. Can also be set with the `BONEZ_BASE_URL` environment variable."},
		"token":    schema.StringAttribute{Optional: true, Sensitive: true, Description: "Bearer token. Prefer BONEZ_TOKEN."},
	}}
}

func (*bonezProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config struct {
		BaseURL types.String `tfsdk:"base_url"`
		Token   types.String `tfsdk:"token"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.BaseURL.IsUnknown() || config.Token.IsUnknown() {
		resp.Diagnostics.AddError("Unknown Bonez configuration", "The base_url and token must be known before planning.")
		return
	}
	if onlyRenamedURLSet(config.BaseURL) {
		resp.Diagnostics.AddError("Invalid Bonez configuration", "BONEZ_URL was renamed to BONEZ_BASE_URL and is no longer read. Set BONEZ_BASE_URL or configure base_url, or unset BONEZ_URL to use "+defaultBaseURL+".")
		return
	}
	origin := resolveBaseURL(config.BaseURL)
	token := resolveToken(config.Token)
	if token == "" {
		resp.Diagnostics.AddError("Invalid Bonez configuration", "Set BONEZ_TOKEN or configure token.")
		return
	}
	c, err := client.New(origin, token)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Bonez configuration", "Check base_url (or BONEZ_BASE_URL); it defaults to https://gateway.bonez.io: "+err.Error())
		return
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
	return append(discoverySources(), func() datasource.DataSource { return &skillDataSource{} })
}
