// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ resource.ResourceWithConfigure = &rigResource{}
var _ resource.ResourceWithModifyPlan = &rigResource{}
var _ resource.ResourceWithImportState = &rigResource{}
var _ resource.ResourceWithValidateConfig = &rigResource{}
var _ resource.ResourceWithUpgradeState = &rigResource{}

type rigResource struct{ workspaceResource }

type rigModel struct {
	ID             types.String `tfsdk:"rig_id"`
	Spec           types.String `tfsdk:"spec_json"`
	OrganizationID types.String `tfsdk:"organization_id"`
	ETag           types.String `tfsdk:"etag"`
	Ready          types.Bool   `tfsdk:"ready"`
	BlockedModels  types.List   `tfsdk:"blocked_models"`
}

func (*rigResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_rig"
}

func (*rigResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{Version: 1, Description: "An organization-owned model rig, imported by rig ID.", Attributes: map[string]schema.Attribute{
		"rig_id":          schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{immutableKey{}}, Description: "Rig ID: 1–63 lowercase letters or digits, with single hyphens between groups. It cannot change once the rig is in state."},
		"spec_json":       schema.StringAttribute{Required: true, Description: "RigSpec object encoded with `jsonencode()`. It needs `name` and `main.model`. JSON formatting, key order and omitted slot defaults cause no change; array order does."},
		"organization_id": schema.StringAttribute{Computed: true, Description: "Organization ID pinned at plan or import."},
		"etag":            schema.StringAttribute{Computed: true, Description: "ETag of the rig. Updates and deletes send the saved value. Any organization settings write expires it."},
		"ready":           schema.BoolAttribute{Computed: true, Description: "Whether the API reports the rig as ready."},
		"blocked_models":  schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Models that the API reports as blocked for this rig."},
	}}
}

const rigIDHelp = "Use the rig ID (1–63 lowercase letters or digits, with single hyphens between groups)."

func (*rigResource) UpgradeState(context.Context) map[int64]resource.StateUpgrader {
	return map[int64]resource.StateUpgrader{0: {PriorSchema: rigSchemaV0(), StateUpgrader: upgradeOrganization}}
}

// rigSchemaV0 is the frozen version 0 shape. Validators and plan modifiers do not affect how saved state is decoded, so they are omitted.
func rigSchemaV0() *schema.Schema {
	return &schema.Schema{Attributes: map[string]schema.Attribute{
		"rig_id":         schema.StringAttribute{Required: true},
		"spec_json":      schema.StringAttribute{Required: true, Description: "RigSpec object encoded with jsonencode()."},
		"workspace_id":   schema.StringAttribute{Computed: true},
		"etag":           schema.StringAttribute{Computed: true},
		"ready":          schema.BoolAttribute{Computed: true},
		"blocked_models": schema.ListAttribute{Computed: true, ElementType: types.StringType},
	}}
}

func (*rigResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config rigModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !config.ID.IsUnknown() && !client.ValidRigID(config.ID.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("rig_id"), "Invalid rig ID", rigIDHelp)
	}
	if !config.Spec.IsUnknown() && normalizedRig(config.Spec.ValueString()) == nil {
		resp.Diagnostics.AddAttributeError(path.Root("spec_json"), "Invalid rig JSON", "Supply a RigSpec object with name and main.model.")
	}
}

// The API materializes optional slot defaults. Compare without dropping unknown
// keys or reordering arrays: helper and fallback order is meaningful.
func normalizedRig(raw string) map[string]any {
	var spec map[string]any
	if json.Unmarshal([]byte(raw), &spec) != nil {
		return nil
	}
	name, _ := spec["name"].(string)
	main, _ := spec["main"].(map[string]any)
	model, _ := main["model"].(string)
	if name == "" || model == "" {
		return nil
	}
	defaults := func(obj map[string]any, values map[string]any) {
		for key, value := range values {
			if _, present := obj[key]; !present {
				obj[key] = value
			}
		}
	}
	defaults(spec, map[string]any{"description": nil, "helpers": []any{}, "effort_rules": []any{}})
	slot := map[string]any{"fallback": []any{}, "effort": "auto", "on_unavailable": "fallback", "timeout_seconds": nil}
	defaults(main, slot)
	helpers, _ := spec["helpers"].([]any)
	for _, helper := range helpers {
		if h, ok := helper.(map[string]any); ok {
			defaults(h, slot)
		}
	}
	return spec
}

func (r *rigResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	api := r.planOrganization(ctx, req, resp)
	if api == nil || resp.Diagnostics.HasError() {
		return
	}
	var plan, prior rigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	}
	if resp.Diagnostics.HasError() || plan.ID.IsUnknown() || plan.Spec.IsUnknown() {
		return
	}
	if plan.ID.Equal(prior.ID) && reflect.DeepEqual(normalizedRig(plan.Spec.ValueString()), normalizedRig(prior.Spec.ValueString())) {
		resp.Diagnostics.Append(resp.Plan.Set(ctx, prior)...)
		return
	}
	detail, err := api.ValidateRig(ctx, plan.ID.ValueString(), plan.Spec.ValueString())
	if err != nil {
		rigError(&resp.Diagnostics, "validate", err)
		return
	}
	checkWritable(detail, &resp.Diagnostics)
}

func (r *rigResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !client.ValidRigID(req.ID) {
		resp.Diagnostics.AddError("Invalid rig import ID", rigIDHelp)
		return
	}
	r.importBinding(ctx, path.Root("rig_id"), req, resp)
}

func checkWritable(detail client.RigDetail, diags *diag.Diagnostics) {
	if *detail.Builtin || *detail.ReadOnly {
		diags.AddError("Read-only Bonez rig", "Use the bonez_rig data source for built-in or read-only rigs.")
	}
}

func saveRig(ctx context.Context, state *tfsdk.State, diags *diag.Diagnostics, model rigModel, detail client.RigDetail) {
	checkWritable(detail, diags)
	if diags.HasError() {
		return
	}
	remote := normalizedRig(string(detail.Spec))
	if remote == nil {
		diags.AddError("Invalid rig response", "The API returned an invalid rig specification. Refresh before retrying.")
		return
	}
	if !reflect.DeepEqual(normalizedRig(model.Spec.ValueString()), remote) {
		model.Spec = types.StringValue(string(detail.Spec))
	}
	model.ETag = types.StringValue(detail.ETag)
	model.Ready = types.BoolValue(*detail.Ready)
	blocked, d := types.ListValueFrom(ctx, types.StringType, detail.BlockedModels)
	diags.Append(d...)
	model.BlockedModels = blocked
	diags.Append(state.Set(ctx, model)...)
}

func (r *rigResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior rigModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	api := boundOrganization(ctx, r.client, &resp.Diagnostics, prior.OrganizationID)
	if api == nil {
		return
	}
	detail, err := api.GetRig(ctx, prior.ID.ValueString())
	if rigNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		rigError(&resp.Diagnostics, "read", err)
		return
	}
	saveRig(ctx, &resp.State, &resp.Diagnostics, prior, detail)
}

// rigMatchesPlan reports whether a rig read back after an uncertain create can be saved as that create.
func rigMatchesPlan(saved client.RigDetail, plan rigModel) bool {
	return !*saved.Builtin && !*saved.ReadOnly &&
		reflect.DeepEqual(normalizedRig(plan.Spec.ValueString()), normalizedRig(string(saved.Spec)))
}

func (r *rigResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan rigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	api := boundOrganization(ctx, r.client, &resp.Diagnostics, plan.OrganizationID)
	if api == nil {
		return
	}
	id := plan.ID.ValueString()
	_, before := api.GetRig(ctx, id)
	detail, err := api.CreateRig(ctx, id, plan.Spec.ValueString())
	if err == nil && normalizedRig(string(detail.Spec)) == nil {
		err = errors.New("invalid rig specification in the create response")
	}
	if rigNotFound(before) && canRecover(err) {
		saved, readErr := readBack(ctx, readBackWaits, rigNotFound, func() (client.RigDetail, error) { return api.GetRig(ctx, id) })
		if readErr == nil && rigMatchesPlan(saved, plan) {
			detail, err = saved, nil
			createRecovered(&resp.Diagnostics, "rig")
		}
	}
	if err != nil {
		rigError(&resp.Diagnostics, "create", err)
		return
	}
	saveRig(ctx, &resp.State, &resp.Diagnostics, plan, detail)
}

func (r *rigResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var prior, plan rigModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	api := boundOrganization(ctx, r.client, &resp.Diagnostics, prior.OrganizationID, plan.OrganizationID)
	if api == nil {
		return
	}
	detail, err := api.UpdateRig(ctx, prior.ID.ValueString(), plan.Spec.ValueString(), prior.ETag.ValueString())
	if err != nil {
		rigError(&resp.Diagnostics, "update", err)
		return
	}
	saveRig(ctx, &resp.State, &resp.Diagnostics, plan, detail)
}

func (r *rigResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var prior rigModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	api := boundOrganization(ctx, r.client, &resp.Diagnostics, prior.OrganizationID)
	if api == nil {
		return
	}
	if err := api.DeleteRig(ctx, prior.ID.ValueString(), prior.ETag.ValueString()); err != nil && !rigNotFound(err) {
		rigError(&resp.Diagnostics, "delete", err)
	}
}

func rigNotFound(err error) bool {
	var problem *client.APIError
	return errors.As(err, &problem) && problem.Status == http.StatusNotFound && problem.Code == "rig_not_found"
}

func rigError(diags *diag.Diagnostics, operation string, err error) {
	if authError(diags, err) {
		return
	}
	detail := "No valid response received. " + reconcileHint("rig", operation, err)
	var problem *client.APIError
	if errors.As(err, &problem) {
		detail = fmt.Sprintf("Workspace API: HTTP %d. ", problem.Status)
		switch problem.Status {
		case http.StatusConflict, http.StatusPreconditionFailed:
			detail += "Check rig ownership, existing references and concurrent settings changes. Make a fresh plan; do not force the write."
		case http.StatusUnprocessableEntity:
			detail += "Check the rig specification and model routes."
		case http.StatusUnauthorized:
			detail += "Check the token and permissions."
		case http.StatusForbidden:
			detail += "Check the token and permissions. Writes need a terraform key or a service account with the workspace.terraform grant."
		default:
			detail += reconcileHint("rig", operation, err)
		}
	}
	diags.AddError("Cannot "+operation+" Bonez rig", detail)
}
