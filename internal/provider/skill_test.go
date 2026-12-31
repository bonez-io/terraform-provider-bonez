// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"io"
	"strings"
	"testing"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

func TestNameNotChecked(t *testing.T) {
	for _, tc := range []struct {
		cause string
		err   error
	}{
		{"No valid response received.", io.EOF},
		{"Workspace API: HTTP 503.", &client.APIError{Status: 503}},
		{"The gateway did not issue a token.", &client.TokenError{}},
		{"The API returned the skill without the required `spec.body` field.", &client.MissingFieldError{Field: "spec.body"}},
	} {
		detail := nameNotChecked(tc.err)
		// Other changes may already be applied, so the text must not say that nothing changed.
		if !strings.HasPrefix(detail, tc.cause) || !strings.Contains(detail, "still conditional") || strings.Contains(detail, "Nothing was changed") {
			t.Errorf("%v: %s", tc.err, detail)
		}
	}
}

func TestSkillErrorNamesMissingField(t *testing.T) {
	const missing = "The API returned the skill without the required `spec.body` field."
	const written = missing + " The write may have succeeded. "
	for operation, want := range map[string]string{
		"look up": missing,
		"read":    missing,
		"create":  written + "The skill may exist now or appear shortly. Check Bonez before retrying. If the skill exists, verify it and import it.",
		"update":  written + "Refresh and reconcile before retrying.",
	} {
		var diags diag.Diagnostics
		skillError(&diags, operation, &client.MissingFieldError{Field: "spec.body"})
		if len(diags) != 1 || diags[0].Summary() != "Cannot "+operation+" Bonez skill" || diags[0].Detail() != want {
			t.Errorf("%s: %v", operation, diags)
		}
	}
}
