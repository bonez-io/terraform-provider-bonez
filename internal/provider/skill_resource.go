// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"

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
var _ resource.ResourceWithUpgradeState = &skillResource{}

type skillResource struct{ workspaceResource }

func (*skillResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_skill"
}

func (*skillResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{Version: 1, Description: "An editable organization skill, imported by name. Repository-managed skills are read-only: read them with the `bonez_skill` data source.", Attributes: map[string]schema.Attribute{
		"name": schema.StringAttribute{
			Required: true, Validators: []validator.String{nameRule},
			PlanModifiers: []planmodifier.String{immutableKey{}},
			Description:   "Skill name, matching `" + skillName.String() + "`. It cannot change once the skill is in state.",
		},
		"description":     schema.StringAttribute{Required: true, Validators: []validator.String{textRule(1000)}, Description: "Skill description: 1–1,000 characters without leading or trailing whitespace."},
		"body":            schema.StringAttribute{Required: true, Validators: []validator.String{textRule(50000)}, Description: "Skill text: 1–50,000 characters without leading or trailing whitespace. Use `trimspace()` for files."},
		"id":              schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}, Description: "ID of the skill. If the same name gets a different ID, the provider reports that the skill was replaced."},
		"organization_id": schema.StringAttribute{Computed: true, Description: "Organization ID pinned at plan or import."},
		"read_only":       schema.BoolAttribute{Computed: true, PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}, Description: "Whether the skill is repository-managed. This resource rejects such skills."},
		"revision":        schema.Int64Attribute{Computed: true, Description: "Revision number of the skill."},
		"etag":            schema.StringAttribute{Computed: true, Description: "ETag of the skill. Updates and deletes send the saved value, so they fail if the skill changed since."},
	}}
}

func (*skillResource) UpgradeState(context.Context) map[int64]resource.StateUpgrader {
	return map[int64]resource.StateUpgrader{0: {PriorSchema: skillSchemaV0(), StateUpgrader: upgradeOrganization}}
}

// skillSchemaV0 is the frozen version 0 shape. Validators and plan modifiers do not affect how saved state is decoded, so they are omitted.
func skillSchemaV0() *schema.Schema {
	return &schema.Schema{Attributes: map[string]schema.Attribute{
		"name":         schema.StringAttribute{Required: true},
		"description":  schema.StringAttribute{Required: true},
		"body":         schema.StringAttribute{Required: true},
		"id":           schema.StringAttribute{Computed: true},
		"workspace_id": schema.StringAttribute{Computed: true, Description: "Authenticated workspace ID pinned at plan or import."},
		"read_only":    schema.BoolAttribute{Computed: true},
		"revision":     schema.Int64Attribute{Computed: true},
		"etag":         schema.StringAttribute{Computed: true},
	}}
}

func (r *skillResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	skills := r.planOrganization(ctx, req, resp)
	if skills == nil || resp.Diagnostics.HasError() || !req.State.Raw.IsNull() {
		return
	}
	var name types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("name"), &name)...)
	if resp.Diagnostics.HasError() || name.IsUnknown() {
		return
	}
	skill, err := skills.Get(ctx, name.ValueString())
	switch {
	case skillNotFound(err):
	case err != nil:
		resp.Diagnostics.AddAttributeWarning(path.Root("name"), "Bonez skill name not checked", nameNotChecked(err))
	case *skill.ReadOnly:
		// Terraform sends identical requests at plan and apply, so a saved plan's organization cannot be compared here.
		detail := fmt.Sprintf("A repository-managed skill has this name in organization %s, which the credentials select. If you are applying a saved plan that was made for another organization, restore the original credentials. Otherwise edit the skill in Git, or read it with the bonez_skill data source.", skills.OrganizationID)
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Bonez skill is managed in a repository", detail)
	default:
		detail := fmt.Sprintf("An editable skill with this name exists in organization %s, so the apply fails with HTTP 412 unless this run deletes that skill first. To adopt it, verify the skill and who manages it, then import it by name. If another block already manages it, remove the new block. If the skill is tainted and being replaced, this warning is expected. If only the address changed, stop and add a moved block: without one, the old skill can be deleted and not recreated. If that is the wrong organization, stop and check the credentials.", skills.OrganizationID)
		resp.Diagnostics.AddAttributeWarning(path.Root("name"), "Bonez skill already exists", detail)
	}
}

func (r *skillResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !nameRule.valid(req.ID) {
		resp.Diagnostics.AddError("Import by skill name", nameRule.description)
		return
	}
	r.importBinding(ctx, path.Root("name"), req, resp)
}

// Name is the lookup key, not the identity. Only create and import start without an ID.
func saveManaged(ctx context.Context, state *tfsdk.State, diags *diag.Diagnostics, organizationID, priorID string, skill client.Skill) {
	if priorID != "" && priorID != skill.ID {
		diags.AddError("Bonez skill was replaced", "The same name now has a different ID. Verify the organization and replacement before removing the old state binding and reimporting by name.")
		return
	}
	if *skill.ReadOnly {
		diags.AddError("Read-only Bonez skill", "Use the bonez_skill data source for a repository-managed skill and edit it in Git.")
		return
	}
	diags.Append(state.Set(ctx, skillState(organizationID, skill))...)
}

// skillMatchesPlan reports whether a skill read back after an uncertain create can be saved as that create.
func skillMatchesPlan(saved client.Skill, plan skillModel) bool {
	return !*saved.ReadOnly && saved.Revision == 1 && saved.Spec == plan.spec()
}

func (r *skillResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan skillModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundOrganization(ctx, r.client, &resp.Diagnostics, plan.OrganizationID)
	if skills == nil {
		return
	}
	name := plan.Name.ValueString()
	_, before := skills.Get(ctx, name)
	skill, err := skills.Create(ctx, name, plan.spec())
	if skillNotFound(before) && canRecover(err) {
		saved, readErr := readBack(ctx, readBackWaits, skillNotFound, func() (client.Skill, error) { return skills.Get(ctx, name) })
		if readErr == nil && skillMatchesPlan(saved, plan) {
			skill, err = saved, nil
			createRecovered(&resp.Diagnostics, "skill")
		}
	}
	if err != nil {
		skillError(&resp.Diagnostics, "create", err)
		return
	}
	saveManaged(ctx, &resp.State, &resp.Diagnostics, skills.OrganizationID, "", skill)
}

func (r *skillResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundOrganization(ctx, r.client, &resp.Diagnostics, prior.OrganizationID)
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
	saveManaged(ctx, &resp.State, &resp.Diagnostics, skills.OrganizationID, prior.ID.ValueString(), skill)
}

func (r *skillResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var prior, plan skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundOrganization(ctx, r.client, &resp.Diagnostics, prior.OrganizationID, plan.OrganizationID)
	if skills == nil {
		return
	}
	// This is the ETag observed at planning time, even when applying a saved plan.
	skill, err := skills.Update(ctx, prior.Name.ValueString(), prior.ETag.ValueString(), plan.spec())
	if err != nil {
		skillError(&resp.Diagnostics, "update", err)
		return
	}
	saveManaged(ctx, &resp.State, &resp.Diagnostics, skills.OrganizationID, prior.ID.ValueString(), skill)
}

func (r *skillResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior skillModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	skills := boundOrganization(ctx, r.client, &resp.Diagnostics, prior.OrganizationID)
	if skills == nil {
		return
	}
	if err := skills.Delete(ctx, prior.Name.ValueString(), prior.ETag.ValueString()); err != nil && !skillNotFound(err) {
		skillError(&resp.Diagnostics, "delete", err)
	}
}
