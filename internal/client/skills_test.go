// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestSkillLifecycle(t *testing.T) {
	if os.Getenv("BONEZ_TEST") != "1" {
		t.Skip("set BONEZ_TEST=1 against a disposable workspace")
	}
	api, err := New(os.Getenv("BONEZ_BASE_URL"), os.Getenv("BONEZ_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c, err := api.BindOrganization(ctx)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("provider-test-%d", time.Now().UnixNano())
	check := func(err error, status int) {
		t.Helper()
		var problem *APIError
		if !errors.As(err, &problem) || problem.Status != status {
			t.Fatalf("want %d got %v", status, err)
		}
	}
	spec := Spec{"Review an issue", "Check its dependencies."}
	first, err := c.Create(ctx, name, spec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Create(ctx, name, spec)
	check(err, 412)
	read, err := c.Get(ctx, name)
	if err != nil || !reflect.DeepEqual(read, first) {
		t.Fatalf("import mismatch: %v", err)
	}
	same, err := c.Update(ctx, name, read.ETag, spec)
	if err != nil || !reflect.DeepEqual(same, read) {
		t.Fatalf("non-idempotent: %v", err)
	}
	spec.Body = "Review the change."
	next, err := c.Update(ctx, name, first.ETag, spec)
	if err != nil || next.Revision != first.Revision+1 || next.ETag == first.ETag || next.ID != first.ID {
		t.Fatalf("revision: %v", err)
	}
	_, err = c.Update(ctx, name, first.ETag, first.Spec)
	check(err, 412)
	check(c.Delete(ctx, name, first.ETag), 412)
	if err = c.Delete(ctx, name, next.ETag); err != nil {
		t.Fatal(err)
	}
	_, err = c.Get(ctx, name)
	check(err, 404)
}
