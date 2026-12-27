// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"io"
	"strings"
	"testing"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
)

func TestNameNotChecked(t *testing.T) {
	for _, tc := range []struct {
		cause string
		err   error
	}{
		{"No valid response received.", io.EOF},
		{"Workspace API: HTTP 503.", &client.APIError{Status: 503}},
		{"The gateway did not issue a token.", &client.TokenError{}},
	} {
		detail := nameNotChecked(tc.err)
		// Other changes may already be applied, so the text must not say that nothing changed.
		if !strings.HasPrefix(detail, tc.cause) || !strings.Contains(detail, "still conditional") || strings.Contains(detail, "Nothing was changed") {
			t.Errorf("%v: %s", tc.err, detail)
		}
	}
}
