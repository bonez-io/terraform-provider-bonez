// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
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

func TestSkillRequiredText(t *testing.T) {
	raw, err := os.ReadFile("../../openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Components struct {
			Schemas map[string]struct{ Required []string }
		}
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	// Both objects are valid, and the text holds empty strings, which the contract allows.
	text := map[string]any{"description": "", "body": ""}
	item := map[string]any{"id": "skill-1", "name": "review", "revision": 1, "read_only": false, "spec": text}
	for schema, object := range map[string]map[string]any{"WorkspaceSkill": item, "StoredSkillSpec": text} {
		required := slices.Sorted(slices.Values(contract.Components.Schemas[schema].Required))
		if fields := slices.Sorted(maps.Keys(object)); !slices.Equal(required, fields) {
			t.Fatalf("contract requires %v of %s, the cases have %v", required, schema, fields)
		}
	}

	var response []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("ETag", `"skill-1:1"`)
		w.Write(response)
	}))
	t.Cleanup(server.Close)
	api, err := New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	c := &BoundClient{client: api, OrganizationID: "ws-123"}
	ctx := context.Background()
	withSpec := func(spec any) map[string]any {
		reply := maps.Clone(item)
		reply["spec"] = spec
		return reply
	}
	noSpec := maps.Clone(item)
	delete(noSpec, "spec")
	encode := func(reply map[string]any) []byte {
		data, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for method, call := range map[string]func() (Skill, error){
		"Get":    func() (Skill, error) { return c.Get(ctx, "review") },
		"Create": func() (Skill, error) { return c.Create(ctx, "review", Spec{"d", "b"}) },
		"Update": func() (Skill, error) { return c.Update(ctx, "review", `"skill-1:1"`, Spec{"d", "b"}) },
	} {
		t.Run(method, func(t *testing.T) {
			reject := func(name, field string, reply map[string]any) {
				response = encode(reply)
				got, err := call()
				var missing *MissingFieldError
				if !errors.As(err, &missing) || missing.Field != field || got != (Skill{}) {
					t.Errorf("%s %s: skill = %#v, error = %v, want %s reported missing", name, field, got, err, field)
				}
			}
			reject("omitted", "spec", noSpec)
			reject("null", "spec", withSpec(nil))
			for _, key := range contract.Components.Schemas["StoredSkillSpec"].Required {
				without, null := maps.Clone(text), maps.Clone(text)
				delete(without, key)
				null[key] = nil
				reject("omitted", "spec."+key, withSpec(without))
				reject("null", "spec."+key, withSpec(null))
			}
			for _, want := range []Spec{{}, {"Review an issue", "Check its dependencies."}} {
				response = encode(withSpec(want))
				if got, err := call(); err != nil || got.Spec != want {
					t.Errorf("skill = %#v, %v, want spec %#v", got, err, want)
				}
			}
		})
	}
}
