// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLookupRequiredFields(t *testing.T) {
	ctx := context.Background()
	find := func(c *Client, resource string) (any, error) {
		switch resource {
		case "agents":
			return c.Agent(ctx, "b")
		case "loops":
			return c.Loop(ctx, "b")
		case "rigs":
			return c.Rig(ctx, "b")
		case "environments":
			return c.Environment(ctx, "b")
		case "runners":
			return c.Runner(ctx, "b")
		default:
			return c.Plugin(ctx, "b")
		}
	}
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
	for _, kind := range []struct {
		resource, schema, key string
		// item is valid and holds zero values where the type allows them.
		item map[string]any
		want any
	}{
		{"agents", "WorkspaceAgentSummary", "handle", map[string]any{"handle": "b", "display_name": "", "version": 0}, Agent{Handle: "b"}},
		{"loops", "WorkspaceLoopSummary", "name", map[string]any{"name": "b", "state": "", "revision": nil}, Loop{Name: "b"}},
		{"rigs", "WorkspaceRig", "name", map[string]any{"id": "", "name": "b", "builtin": false, "ready": false}, Rig{Name: "b"}},
		{"environments", "WorkspaceEnvironment", "name", map[string]any{"name": "b", "state": "", "enabled": false, "shared": false}, Environment{Name: "b"}},
		{"runners", "WorkspaceRunner", "name", map[string]any{"id": "", "name": "b", "tag": "", "status": ""}, Runner{Name: "b"}},
		{"plugins", "WorkspacePlugin", "name", map[string]any{"name": "b", "active": false, "version_count": 0}, Plugin{Name: "b"}},
	} {
		t.Run(kind.resource, func(t *testing.T) {
			required := contract.Components.Schemas[kind.schema].Required
			if len(required) != len(kind.item) {
				t.Fatalf("contract requires %v, item has %v", required, kind.item)
			}
			encode := func(item map[string]any) string {
				data, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			lookup := func(items ...string) (any, error) {
				c, _ := listClient(t, kind.resource, "", fixed(map[string]reply{"": page("null", items...)}))
				return find(c, kind.resource)
			}
			valid := encode(kind.item)
			unrelated := []string{`null`, `"x"`, `{}`, `{"` + kind.key + `":"a"}`, `{"` + kind.key + `":7}`,
				`{"` + kind.key + `":"a","version":"x","state":7,"ready":"x","enabled":"x","status":7,"active":"x"}`}
			if got, err := lookup(append(slices.Clone(unrelated), valid)...); err != nil || got != kind.want {
				t.Errorf("lookup = %#v, %v, want %#v", got, err, kind.want)
			}
			zero := reflect.Zero(reflect.TypeOf(kind.want)).Interface()
			// Field names are case-sensitive. A variant follows the exact keys, where a
			// case-insensitive decoder would let it win; a Go map would sort an upper-case one first.
			appendKey := func(object, key string, value any) string {
				return strings.TrimSuffix(object, "}") + "," + strings.TrimPrefix(encode(map[string]any{key: value}), "{")
			}
			for _, field := range required {
				other, wrong := any(9), any("x")
				switch kind.item[field].(type) {
				case string:
					other, wrong = "z", 7
				case bool:
					other = true
				}
				without := maps.Clone(kind.item)
				delete(without, field)
				variants := []string{strings.ToUpper(field), strings.ToUpper(field[:1]) + field[1:]}
				if folded := strings.Replace(field, "s", "\u017f", 1); folded != field {
					variants = append(variants, folded) // long s folds to s
				}
				for _, variant := range variants {
					for _, value := range []any{other, wrong, nil} {
						if got, err := lookup(appendKey(valid, variant, value)); err != nil || got != kind.want {
							t.Errorf("extra %s %#v: lookup = %#v, %v, want %#v", variant, value, got, err, kind.want)
						}
					}
					got, err := lookup(appendKey(encode(without), variant, other))
					var missing *MissingFieldError
					var reported bool
					switch field {
					case kind.key:
						reported = errors.Is(err, ErrNoMatch)
					case "revision":
						reported = errors.Is(err, ErrNoRevision)
					default:
						reported = errors.As(err, &missing) && missing.Field == field
					}
					if !reported || got != zero {
						t.Errorf("only %s: lookup = %#v, %v, want %s reported missing", variant, got, err, field)
					}
				}
				if field == kind.key {
					continue
				}
				broken := map[string]map[string]any{"missing": {}, "null": {}, "wrong type": {}}
				for k, v := range kind.item {
					if k != field {
						broken["missing"][k], broken["null"][k], broken["wrong type"][k] = v, v, v
					}
				}
				broken["null"][field] = nil
				broken["wrong type"][field] = "x"
				if _, ok := kind.item[field].(string); ok {
					broken["wrong type"][field] = 7
				}
				for name, item := range broken {
					if field == "revision" && name == "null" {
						continue // null means unpublished
					}
					got, err := lookup(encode(item))
					if err == nil || got != zero {
						t.Errorf("%s %s: lookup = %#v, %v, want a zero value and an error", name, field, got, err)
					}
					var missing *MissingFieldError
					if name == "wrong type" {
						// Any error will do: the decoder reports it.
					} else if field == "revision" {
						if !errors.Is(err, ErrNoRevision) {
							t.Errorf("%s %s: error = %v", name, field, err)
						}
					} else if !errors.As(err, &missing) || missing.Field != field {
						t.Errorf("%s %s: error = %v", name, field, err)
					}
					if _, err := lookup(encode(item), valid); !errors.Is(err, ErrAmbiguous) {
						t.Errorf("%s %s with a duplicate: error = %v, want ErrAmbiguous", name, field, err)
					}
				}
			}
		})
	}
	// The first missing field in the order the caller passes is named.
	c, _ := listClient(t, "rigs", "", fixed(map[string]reply{"": page("null", `{"name":"b","ready":false}`)}))
	var missing *MissingFieldError
	if _, err := c.Rig(ctx, "b"); !errors.As(err, &missing) || missing.Field != "id" {
		t.Errorf("rig without id and builtin: error = %v, want a missing id", err)
	}
}
