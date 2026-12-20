package provider

import (
	"context"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ resource.ResourceWithConfigure = &skillResource{}
var _ resource.ResourceWithImportState = &skillResource{}
var _ resource.ResourceWithModifyPlan = &skillResource{}

type skillResource struct{ client *client.Client }

func (*skillResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_skill"
}

func (*skillResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{Attributes: map[string]schema.Attribute{
		"name": schema.StringAttribute{
			Required: true, Validators: []validator.String{nameRule},
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
		},
		"description":  schema.StringAttribute{Required: true, Validators: []validator.String{textRule(1000)}},
		"body":         schema.StringAttribute{Required: true, Validators: []validator.String{textRule(50000)}},
		"id":           schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"workspace_id": schema.StringAttribute{Computed: true, Description: "Authenticated workspace ID pinned at plan or import."},
		"read_only":    schema.BoolAttribute{Computed: true, PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}},
		"revision":     schema.Int64Attribute{Computed: true},
		"etag":         schema.StringAttribute{Computed: true},
	}}
}

func (r *skillResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Invalid provider data", "Expected a Bonez client.")
		return
	}
	r.client = c
}

func (r *skillResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Pin even creates, which have no prior state to check when applying a saved plan.
	var expected []types.String
	if !req.State.Raw.IsNull() {
		var prior types.String
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
		expected = append(expected, prior)
	}
	skills := boundSkills(ctx, r.client, &resp.Diagnostics, expected...)
	if skills == nil || req.Plan.Raw.IsNull() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("workspace_id"), skills.WorkspaceID)...)
}

func (r *skillResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !nameRule.valid(req.ID) {
		resp.Diagnostics.AddError("Import by skill name", nameRule.description)
		return
	}
	skills := boundSkills(ctx, r.client, &resp.Diagnostics)
	if skills == nil {
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), skills.WorkspaceID)...)
}

// Name is the lookup key, not the identity. Only create and import start without an ID.
func saveManaged(ctx context.Context, state *tfsdk.State, diags *diag.Diagnostics, workspaceID, priorID string, skill client.Skill) {
	if priorID != "" && priorID != skill.ID {
		diags.AddError("Bonez skill was replaced", "The same name now has a different ID. Verify the workspace and replacement before removing the old state binding and reimporting by name.")
		return
	}
	if skill.ReadOnly {
		diags.AddError("Read-only Bonez skill", "Use the bonez_skill data source for a repository-managed skill and edit it in Git.")
		return
	}
	diags.Append(state.Set(ctx, skillState(workspaceID, skill))...)
}

func (r *skillResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan skillModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundSkills(ctx, r.client, &resp.Diagnostics, plan.WorkspaceID)
	if skills == nil {
		return
	}
	skill, err := skills.Create(ctx, plan.Name.ValueString(), plan.spec())
	if err != nil {
		skillError(&resp.Diagnostics, "create", err)
		return
	}
	saveManaged(ctx, &resp.State, &resp.Diagnostics, skills.WorkspaceID, "", skill)
}

func (r *skillResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundSkills(ctx, r.client, &resp.Diagnostics, prior.WorkspaceID)
	if skills == nil {
		return
	}
	skill, err := skills.Get(ctx, prior.Name.ValueString())
	if skillNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		skillError(&resp.Diagnostics, "read", err)
		return
	}
	saveManaged(ctx, &resp.State, &resp.Diagnostics, skills.WorkspaceID, prior.ID.ValueString(), skill)
}

func (r *skillResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var prior, plan skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundSkills(ctx, r.client, &resp.Diagnostics, prior.WorkspaceID, plan.WorkspaceID)
	if skills == nil {
		return
	}
	// This is the ETag observed at planning time, even when applying a saved plan.
	skill, err := skills.Update(ctx, prior.Name.ValueString(), prior.ETag.ValueString(), plan.spec())
	if err != nil {
		skillError(&resp.Diagnostics, "update", err)
		return
	}
	saveManaged(ctx, &resp.State, &resp.Diagnostics, skills.WorkspaceID, prior.ID.ValueString(), skill)
}

func (r *skillResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundSkills(ctx, r.client, &resp.Diagnostics, prior.WorkspaceID)
	if skills == nil {
		return
	}
	if err := skills.Delete(ctx, prior.Name.ValueString(), prior.ETag.ValueString()); err != nil && !skillNotFound(err) {
		skillError(&resp.Diagnostics, "delete", err)
	}
}
