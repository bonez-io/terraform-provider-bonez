// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

func TestUncertainOutcome(t *testing.T) {
	unsent := &client.NotSentError{Err: context.DeadlineExceeded}
	read := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
	renewal := &client.RenewalError{Err: context.Canceled}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"token", &client.TokenError{Status: 401}, false},
		{"wrapped token", fmt.Errorf("renew: %w", &client.TokenError{Status: 503}), false},
		{"renewal", renewal, false},
		{"wrapped renewal", fmt.Errorf("renew: %w", renewal), false},
		{"organization mismatch", client.ErrOrganizationMismatch, false},
		{"wrapped organization mismatch", fmt.Errorf("bind: %w", client.ErrOrganizationMismatch), false},
		{"organization changed", client.ErrOrganizationChanged, false},
		{"wrapped organization changed", fmt.Errorf("renew: %w", client.ErrOrganizationChanged), false},
		{"not sent", unsent, false},
		{"wrapped not sent", fmt.Errorf("send: %w", unsent), false},
		{"read", read, true},
		{"EOF", io.EOF, true},
		{"timeout", context.DeadlineExceeded, true},
		{"invalid response", errors.New("invalid skill response"), true},
		{"missing field", &client.MissingFieldError{Field: "spec.body"}, true},
		{"HTTP 201", &client.APIError{Status: 201}, true},
		{"HTTP 204", &client.APIError{Status: 204}, true},
		{"HTTP 401", &client.APIError{Status: 401}, false},
		{"HTTP 403", &client.APIError{Status: 403}, false},
		{"HTTP 409", &client.APIError{Status: 409}, false},
		{"HTTP 412", &client.APIError{Status: 412}, false},
		{"HTTP 500", &client.APIError{Status: 500}, true},
		{"HTTP 503", &client.APIError{Status: 503}, true},
		{"wrapped HTTP 412", fmt.Errorf("put: %w", &client.APIError{Status: 412}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := uncertainOutcome(tc.err); got != tc.want {
				t.Fatalf("uncertainOutcome(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

func TestHiddenAttemptIsNotRecovered(t *testing.T) {
	hidden := fmt.Errorf("send: %w", &client.HiddenAttemptError{Err: errors.New("connection refused")})
	if canRecover(hidden) {
		t.Error("a hidden attempt must not be recovered by reading back")
	}
	if !canRecover(io.EOF) || canRecover(&client.NotSentError{Err: io.EOF}) {
		t.Error("a lost response must be recovered, and an unsent request must not")
	}
	for kind, report := range map[string]func(*diag.Diagnostics, string, error){"skill": skillError, "rig": rigError} {
		var diags diag.Diagnostics
		report(&diags, "create", hidden)
		if len(diags) != 1 || !strings.Contains(diags[0].Detail(), "verify it and import it") {
			t.Errorf("%s: %v, want import guidance", kind, diags)
		}
	}
}

func TestReadBack(t *testing.T) {
	absent := &client.APIError{Status: 404, Code: "skill_not_found"}
	gateway := &client.APIError{Status: 404, Code: "unknown_path"}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name  string
		ctx   context.Context
		wait  time.Duration
		errs  []error // one per expected read
		found bool
	}{
		{"found at once", context.Background(), time.Hour, []error{nil}, true},
		{"found on the last read", context.Background(), 0, []error{absent, absent, nil}, true},
		{"never found", context.Background(), 0, []error{absent, absent, absent}, false},
		{"other error stops", context.Background(), 0, []error{absent, gateway}, false},
		{"cancelled while waiting", cancelled, time.Hour, []error{absent}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			_, err := readBack(tc.ctx, []time.Duration{tc.wait, tc.wait}, skillNotFound, func() (int, error) {
				if reads == len(tc.errs) {
					t.Fatal("unexpected extra read")
				}
				reads++
				return reads, tc.errs[reads-1]
			})
			if reads != len(tc.errs) || (err == nil) != tc.found {
				t.Fatalf("reads = %d, err = %v; want %d reads, found = %t", reads, err, len(tc.errs), tc.found)
			}
		})
	}
}
