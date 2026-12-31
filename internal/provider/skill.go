// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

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
	Name           types.String `tfsdk:"name"`
	Description    types.String `tfsdk:"description"`
	Body           types.String `tfsdk:"body"`
	ID             types.String `tfsdk:"id"`
	OrganizationID types.String `tfsdk:"organization_id"`
	Revision       types.Int64  `tfsdk:"revision"`
	ETag           types.String `tfsdk:"etag"`
	ReadOnly       types.Bool   `tfsdk:"read_only"`
}

func (s skillModel) spec() client.Spec {
	return client.Spec{Description: s.Description.ValueString(), Body: s.Body.ValueString()}
}

func skillState(organizationID string, s client.Skill) skillModel {
	return skillModel{
		OrganizationID: types.StringValue(organizationID),
		Name:           types.StringValue(s.Name), Description: types.StringValue(s.Spec.Description),
		Body: types.StringValue(s.Spec.Body), ID: types.StringValue(s.ID),
		Revision: types.Int64Value(s.Revision), ETag: types.StringValue(s.ETag), ReadOnly: types.BoolValue(*s.ReadOnly),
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

func skillNotFound(err error) bool {
	var problem *client.APIError
	return errors.As(err, &problem) && problem.Status == http.StatusNotFound && problem.Code == "skill_not_found"
}

func missingSkillField(err *client.MissingFieldError) string {
	return "The API returned the skill without the required `" + err.Field + "` field."
}

// nameNotChecked explains a failed name lookup before a create. It is only a warning: Terraform sends the same requests
// at plan and apply, and an error during apply can leave a replaced skill deleted or its state misplaced.
func nameNotChecked(err error) string {
	cause := "No valid response received."
	var auth diag.Diagnostics
	var problem *client.APIError
	var missing *client.MissingFieldError
	switch {
	case authError(&auth, err):
		cause = auth[0].Detail()
	case errors.As(err, &missing):
		cause = missingSkillField(missing)
	case errors.As(err, &problem):
		cause = fmt.Sprintf("Workspace API: HTTP %d.", problem.Status)
	}
	return cause + " The lookup of this skill name failed, so a name that is already taken would not show up here. The create is still conditional: it fails without changing the existing skill if the name is taken."
}

func skillError(diags *diag.Diagnostics, operation string, err error) {
	if authError(diags, err) {
		return
	}
	// Avoid echoing transport errors, payloads, or server-provided text.
	detail := "No valid response received. The outcome may be unknown. " + reconcileHint("skill", operation, err)
	var missing *client.MissingFieldError
	if errors.As(err, &missing) {
		detail = missingSkillField(missing)
		// A read cannot change anything, so only a write is reported as uncertain.
		if operation == "create" || operation == "update" {
			detail += " The write may have succeeded. " + reconcileHint("skill", operation, err)
		}
	}
	var problem *client.APIError
	if errors.As(err, &problem) {
		detail = fmt.Sprintf("Workspace API: HTTP %d. ", problem.Status)
		switch problem.Status {
		case http.StatusUnauthorized:
			detail += "Check the token and its permissions."
		case http.StatusForbidden:
			detail += "Check the token and its permissions. Writes need a terraform key or a service account with the workspace.terraform grant."
		case http.StatusNotFound:
			if skillNotFound(err) {
				detail += "Skill not found."
			} else {
				detail += "The gateway did not confirm skill absence. Check base_url (or BONEZ_BASE_URL) and routing."
			}
		case http.StatusConflict:
			detail += "Check whether the skill is managed in a repository."
		case http.StatusPreconditionFailed:
			detail += "The skill already exists or changed since planning. Make a fresh plan. Import an existing skill only after verifying its identity."
		default:
			detail += reconcileHint("skill", operation, err)
		}
	}
	diags.AddError("Cannot "+operation+" Bonez skill", detail)
}
