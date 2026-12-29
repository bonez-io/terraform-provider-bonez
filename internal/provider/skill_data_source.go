// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

var _ datasource.DataSourceWithConfigure = &skillDataSource{}

type skillDataSource struct{ client *client.Client }

func (*skillDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_skill"
}

func (*skillDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{Description: "Read one organization skill by name, including repository-managed skills.", Attributes: map[string]schema.Attribute{
		"name":            schema.StringAttribute{Required: true, Validators: []validator.String{nameRule}, Description: "Skill name, matching `" + skillName.String() + "`."},
		"description":     schema.StringAttribute{Computed: true, Description: "Skill description."},
		"body":            schema.StringAttribute{Computed: true, Description: "Skill text."},
		"id":              schema.StringAttribute{Computed: true, Description: "ID of the skill."},
		"organization_id": schema.StringAttribute{Computed: true, Description: "ID of the organization the credentials selected for this lookup."},
		"read_only":       schema.BoolAttribute{Computed: true, Description: "Whether the skill is repository-managed."},
		"revision":        schema.Int64Attribute{Computed: true, Description: "Revision number of the skill."},
		"etag":            schema.StringAttribute{Computed: true, Description: "ETag of the skill as read."},
	}}
}

func (d *skillDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Invalid provider data", "Expected a Bonez client.")
		return
	}
	d.client = c
}

func (d *skillDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config skillModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundOrganization(ctx, d.client, &resp.Diagnostics)
	if skills == nil {
		return
	}
	skill, err := skills.Get(ctx, config.Name.ValueString())
	if err != nil {
		skillError(&resp.Diagnostics, "look up", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, skillState(skills.OrganizationID, skill))...)
}
