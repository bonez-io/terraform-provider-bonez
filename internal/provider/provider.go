package provider

import (
	"context"
	"os"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type bonezProvider struct{}

func New() provider.Provider { return &bonezProvider{} }

func (*bonezProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "bonez"
	resp.Version = "dev"
}

func (*bonezProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{Attributes: map[string]schema.Attribute{
		"url":   schema.StringAttribute{Optional: true, Description: "Workspace API origin. Defaults to BONEZ_URL."},
		"token": schema.StringAttribute{Optional: true, Sensitive: true, Description: "Bearer token. Prefer BONEZ_TOKEN."},
	}}
}

func (*bonezProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config struct {
		URL   types.String `tfsdk:"url"`
		Token types.String `tfsdk:"token"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.URL.IsUnknown() || config.Token.IsUnknown() {
		resp.Diagnostics.AddError("Unknown Bonez configuration", "The workspace URL and token must be known before planning.")
		return
	}
	origin, token := config.URL.ValueString(), config.Token.ValueString()
	if config.URL.IsNull() {
		origin = os.Getenv("BONEZ_URL")
	}
	if config.Token.IsNull() {
		token = os.Getenv("BONEZ_TOKEN")
	}
	c, err := client.New(origin, token)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Bonez configuration", "Set BONEZ_URL and BONEZ_TOKEN or configure url and token: "+err.Error())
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
