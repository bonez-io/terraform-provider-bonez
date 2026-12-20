package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type skillModel struct {
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Body        types.String `tfsdk:"body"`
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Revision    types.Int64  `tfsdk:"revision"`
	ETag        types.String `tfsdk:"etag"`
	ReadOnly    types.Bool   `tfsdk:"read_only"`
}

func (s skillModel) spec() client.Spec {
	return client.Spec{Description: s.Description.ValueString(), Body: s.Body.ValueString()}
}

func skillState(workspaceID string, s client.Skill) skillModel {
	return skillModel{
		WorkspaceID: types.StringValue(workspaceID),
		Name:        types.StringValue(s.Name), Description: types.StringValue(s.Spec.Description),
		Body: types.StringValue(s.Spec.Body), ID: types.StringValue(s.ID),
		Revision: types.Int64Value(s.Revision), ETag: types.StringValue(s.ETag), ReadOnly: types.BoolValue(s.ReadOnly),
	}
}

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type stringRule struct {
	description string
	valid       func(string) bool
}

var nameRule = stringRule{"The skill name must match " + skillName.String(), skillName.MatchString}

func textRule(max int) stringRule {
	return stringRule{
		fmt.Sprintf("Use 1–%d characters without leading or trailing whitespace. Use trimspace() for files.", max),
		func(s string) bool { return s != "" && s == strings.TrimSpace(s) && utf8.RuneCountInString(s) <= max },
	}
}

func (r stringRule) Description(context.Context) string         { return r.description }
func (r stringRule) MarkdownDescription(context.Context) string { return r.description }

func (r stringRule) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	v := req.ConfigValue
	if !v.IsUnknown() && !v.IsNull() && !r.valid(v.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid skill attribute", r.description)
	}
}

// Only a new plan, import or data lookup may start without a workspace binding.
func boundSkills(ctx context.Context, c *client.Client, diags *diag.Diagnostics, expected ...types.String) *client.Skills {
	skills, err := c.Skills(ctx)
	if err != nil {
		detail := "Check the workspace URL and token."
		var problem *client.APIError
		if errors.As(err, &problem) {
			detail = fmt.Sprintf("Workspace API: HTTP %d. %s", problem.Status, detail)
		}
		diags.AddError("Cannot verify Bonez workspace", detail)
		return nil
	}
	for _, id := range expected {
		if id.ValueString() == "" {
			diags.AddError("Missing Bonez workspace binding", "Verify the workspace and reimport the skill by name before making changes.")
			return nil
		}
		if id.ValueString() != skills.WorkspaceID {
			diags.AddError("Bonez workspace changed", "The credential selects a different workspace than the plan or state. Restore the original workspace credentials and make a fresh plan.")
			return nil
		}
	}
	return skills
}

func skillNotFound(err error) bool {
	var problem *client.APIError
	return errors.As(err, &problem) && problem.Status == http.StatusNotFound && problem.Code == "skill_not_found"
}

func skillError(diags *diag.Diagnostics, operation string, err error) {
	// Avoid echoing transport errors, payloads, or server-provided text.
	detail := "No valid response received. The outcome may be unknown. Refresh and reconcile before retrying."
	var problem *client.APIError
	if errors.As(err, &problem) {
		detail = fmt.Sprintf("Workspace API: HTTP %d. ", problem.Status)
		switch problem.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			detail += "Check the workspace token and its permissions."
		case http.StatusNotFound:
			if skillNotFound(err) {
				detail += "Skill not found."
			} else {
				detail += "The gateway did not confirm skill absence. Check the API URL and routing."
			}
		case http.StatusConflict:
			detail += "Check whether the skill is managed in a repository."
		case http.StatusPreconditionFailed:
			detail += "The skill already exists or changed since planning. Make a fresh plan. Import an existing skill only after verifying its identity."
		default:
			detail += "Refresh and reconcile before retrying."
		}
	}
	diags.AddError("Cannot "+operation+" Bonez skill", detail)
}
