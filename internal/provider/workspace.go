// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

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

// authError reports a failed credential exchange, renewal or workspace match and returns false for other errors.
func authError(diags *diag.Diagnostics, err error) bool {
	var token *client.TokenError
	var renewal *client.RenewalError
	switch {
	case errors.As(err, &token):
		switch token.Status {
		case http.StatusUnauthorized:
			diags.AddError("Cannot authenticate to Bonez", "The gateway rejected the client ID and secret pair. Check that they match, that the secret is not revoked, and that base_url is the issuing gateway.")
		case http.StatusBadRequest:
			diags.AddError("Cannot authenticate to Bonez", "The gateway refused to issue a token. Check that the workspace is active and enabled for the workspace API, and that the account has the workspace.read or workspace.terraform grant.")
		case 0, http.StatusTooManyRequests:
			diags.AddError("Cannot authenticate to Bonez", "The gateway did not issue a token. Try again.")
		case http.StatusOK:
			diags.AddError("Cannot authenticate to Bonez", "The gateway returned an invalid token response.")
		default:
			if token.Status >= http.StatusInternalServerError {
				diags.AddError("Cannot authenticate to Bonez", "The gateway is unavailable. Try again.")
				break
			}
			diags.AddError("Cannot authenticate to Bonez", "Check base_url (or BONEZ_BASE_URL); this gateway may not serve client credentials.")
		}
	case errors.Is(err, client.ErrWorkspaceMismatch):
		diags.AddError("Bonez workspace mismatch", "The token selects a different workspace than workspace_id (or BONEZ_WORKSPACE_ID) in the provider configuration.")
	case errors.Is(err, client.ErrWorkspaceChanged):
		diags.AddError("Bonez workspace changed", "The renewed token selects a different workspace than the first token. Restore the original credentials and make a fresh plan.")
	case errors.As(err, &renewal):
		detail := "Authentication or the workspace check failed, so the request was not accepted. Check the provider credentials and workspace, then try again."
		var problem *client.APIError
		if errors.As(renewal, &problem) {
			// The status belongs to the workspace check, not to the request that needed the token.
			detail = fmt.Sprintf("The workspace check returned HTTP %d, so the request was not accepted. ", problem.Status)
			switch {
			case problem.Status >= http.StatusInternalServerError || problem.Status == http.StatusTooManyRequests:
				detail += "The gateway is unavailable. Try again."
			case problem.Status == http.StatusForbidden:
				detail += "Service accounts need the workspace.read or workspace.terraform grant."
			default:
				detail += "Check base_url (or BONEZ_BASE_URL) and the provider credentials."
			}
		}
		diags.AddError("Cannot authenticate to Bonez", detail)
	default:
		return false
	}
	return true
}

// uncertainOutcome reports whether a failed write may still have been applied.
func uncertainOutcome(err error) bool {
	var token *client.TokenError
	var renewal *client.RenewalError
	var unsent *client.NotSentError
	var problem *client.APIError
	switch {
	case err == nil, errors.As(err, &token), errors.As(err, &renewal), errors.As(err, &unsent), errors.Is(err, client.ErrWorkspaceMismatch), errors.Is(err, client.ErrWorkspaceChanged):
		return false
	case errors.As(err, &problem):
		return problem.Status < http.StatusMultipleChoices || problem.Status >= http.StatusInternalServerError
	}
	return true
}

// canRecover reports whether reading the object back is enough evidence that a failed create was applied.
// A hidden attempt is not: the server may have refused it, so a matching object could belong to someone else.
func canRecover(err error) bool {
	var hidden *client.HiddenAttemptError
	return uncertainOutcome(err) && !errors.As(err, &hidden)
}

// readBackWaits gives a write that is still in progress a few seconds to land.
var readBackWaits = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}

// readBack reads an object after an uncertain create. It reads again only while the object is confirmed absent.
func readBack[T any](ctx context.Context, waits []time.Duration, notFound func(error) bool, get func() (T, error)) (T, error) {
	for _, wait := range waits {
		out, err := get()
		if !notFound(err) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(wait):
		}
	}
	return get()
}

// reconcileHint says what to do after a failure. Refresh cannot find a created object that is not in state.
func reconcileHint(kind, operation string, err error) string {
	if operation == "create" && uncertainOutcome(err) {
		return "The " + kind + " may exist now or appear shortly. Check the workspace before retrying. If the " + kind + " exists, verify it and import it."
	}
	return "Refresh and reconcile before retrying."
}

func createRecovered(diags *diag.Diagnostics, kind string) {
	diags.AddWarning("Bonez "+kind+" create confirmed by reading it back", "The create did not return a usable response. The "+kind+" was read back, matches the plan and is saved to state.")
}

// workspaceError reports a failed workspace lookup.
func workspaceError(diags *diag.Diagnostics, err error) {
	if authError(diags, err) {
		return
	}
	detail := "Check base_url (or BONEZ_BASE_URL) and provider credentials."
	var problem *client.APIError
	if errors.As(err, &problem) {
		detail = fmt.Sprintf("Workspace API: HTTP %d. %s", problem.Status, detail)
		if problem.Status == http.StatusForbidden {
			detail += " Service accounts need the workspace.read or workspace.terraform grant."
		}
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
