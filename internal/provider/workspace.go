// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Replacing a key normally destroys the old object before the conditional create.
// Even a successful availability check at plan time cannot reserve the new key.
type immutableKey struct{}

func (immutableKey) Description(context.Context) string {
	return "An existing identifier must stay known and unchanged. Create or import the new object at a separate resource address, switch references, then remove the old object in a later apply."
}

func (m immutableKey) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }

func (m immutableKey) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	if req.PlanValue.IsUnknown() || !req.PlanValue.Equal(req.StateValue) {
		resp.Diagnostics.AddAttributeError(req.Path, "Cannot change Bonez identifier", m.Description(ctx))
	}
}

type workspaceResource struct{ client *client.Client }

func (r *workspaceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// workspaceError reports a failed workspace lookup.
func workspaceError(diags *diag.Diagnostics, err error) {
	if errors.Is(err, client.ErrWorkspaceMismatch) {
		diags.AddError("Bonez workspace mismatch", "The token selects a different workspace than workspace_id (or BONEZ_WORKSPACE_ID) in the provider configuration.")
		return
	}
	detail := "Check base_url (or BONEZ_BASE_URL) and token (or BONEZ_TOKEN)."
	var problem *client.APIError
	if errors.As(err, &problem) {
		detail = fmt.Sprintf("Workspace API: HTTP %d. %s", problem.Status, detail)
	}
	diags.AddError("Cannot verify Bonez workspace", detail)
}

// workspaceAttributeError is workspaceError with a mismatch attributed to p.
func workspaceAttributeError(diags *diag.Diagnostics, err error, p path.Path) {
	if errors.Is(err, client.ErrWorkspaceMismatch) {
		diags.AddAttributeError(p, "Bonez workspace mismatch", "The token selects a different workspace than workspace_id (or BONEZ_WORKSPACE_ID). Use a token for that workspace or correct the setting.")
		return
	}
	workspaceError(diags, err)
}

// Only a new plan, import or data lookup may start without a workspace binding.
func boundWorkspace(ctx context.Context, c *client.Client, diags *diag.Diagnostics, expected ...types.String) *client.BoundClient {
	bound, err := c.BindWorkspace(ctx)
	if err != nil {
		workspaceError(diags, err)
		return nil
	}
	for _, id := range expected {
		if id.ValueString() == "" {
			diags.AddError("Missing Bonez workspace binding", "Verify the workspace and reimport the resource before making changes.")
			return nil
		}
		if id.ValueString() != bound.WorkspaceID {
			diags.AddError("Bonez workspace changed", "The credential selects a different workspace than the plan or state. Restore the original workspace credentials and make a fresh plan.")
			return nil
		}
	}
	return bound
}

func (r *workspaceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	r.planWorkspace(ctx, req, resp)
}

func (r *workspaceResource) planWorkspace(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) *client.BoundClient {
	// Pin even creates, which have no prior state to check when applying a saved plan.
	var expected []types.String
	if !req.State.Raw.IsNull() {
		var prior types.String
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &prior)...)
		if resp.Diagnostics.HasError() {
			return nil
		}
		expected = append(expected, prior)
	}
	bound := boundWorkspace(ctx, r.client, &resp.Diagnostics, expected...)
	if bound == nil || req.Plan.Raw.IsNull() {
		return nil
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("workspace_id"), bound.WorkspaceID)...)
	return bound
}

func (r *workspaceResource) importBinding(ctx context.Context, key path.Path, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	bound := boundWorkspace(ctx, r.client, &resp.Diagnostics)
	if bound == nil {
		return
	}
	resource.ImportStatePassthroughID(ctx, key, req, resp)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), bound.WorkspaceID)...)
}
