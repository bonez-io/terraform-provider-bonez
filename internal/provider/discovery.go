// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func discoverySources() []func() datasource.DataSource {
	text := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Description: description}
	}
	flag := func(description string) schema.BoolAttribute {
		return schema.BoolAttribute{Computed: true, Description: description}
	}
	number := func(description string) schema.Int64Attribute {
		return schema.Int64Attribute{Computed: true, Description: description}
	}
	return []func() datasource.DataSource{
		discovery("workspace", "", map[string]schema.Attribute{
			"id":   text("The `id` returned by `GET /workspace`. The provider uses it as the organization ID."),
			"slug": text("The `slug` returned by `GET /workspace`."),
		}, func(c *client.Client, ctx context.Context, _ string) (client.Workspace, error) {
			return c.Workspace(ctx)
		}),
		discovery("agent", "handle", map[string]schema.Attribute{
			"display_name": text("Display name of the agent."), "version": number("Version of the agent."),
		}, (*client.Client).Agent),
		discovery("loop", "name", map[string]schema.Attribute{
			"state": text("State of the loop, as the API returns it."), "revision": number("Revision of the loop. Null for unpublished loops."),
		}, (*client.Client).Loop),
		discovery("rig", "name", map[string]schema.Attribute{
			"id": text("Rig ID."), "builtin": flag("Whether the rig is built in."), "ready": flag("Whether the API reports the rig as ready."),
		}, (*client.Client).Rig),
		discovery("environment", "name", map[string]schema.Attribute{
			"state": text("State of the environment, as the API returns it."), "enabled": flag("The `enabled` value the API returns."), "shared": flag("The `shared` value the API returns."),
		}, (*client.Client).Environment),
		discovery("runner", "name", map[string]schema.Attribute{
			"id": text("Runner ID."), "status": text("Status of the runner, as the API returns it. Removed registrations are included in lookups."), "tag": text("Tag of the runner."),
		}, (*client.Client).Runner),
		discovery("plugin", "name", map[string]schema.Attribute{
			"active": flag("Whether the plugin is active."), "version_count": number("Number of retained versions."),
		}, (*client.Client).Plugin),
	}
}

type discoverySource[T any] struct {
	kind, key string
	schema    schema.Schema
	read      func(*client.Client, context.Context, string) (T, error)
	client    *client.Client
}

func discovery[T any](kind, key string, fields map[string]schema.Attribute, read func(*client.Client, context.Context, string) (T, error)) func() datasource.DataSource {
	description := "Read the workspace selected by the provider credentials."
	if key != "" {
		description = fmt.Sprintf("Read one visible %s by exact, case-sensitive %s.", kind, key)
		fields[key] = schema.StringAttribute{Required: true, Description: fmt.Sprintf("Exact, case-sensitive %s of the %s.", key, kind)}
	}
	return func() datasource.DataSource {
		return &discoverySource[T]{kind: kind, key: key, read: read, schema: schema.Schema{Description: description, Attributes: fields}}
	}
}

func (d *discoverySource[T]) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.kind
}

func (d *discoverySource[T]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = d.schema
}

func (d *discoverySource[T]) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Invalid provider data", "Expected a Bonez client.")
		return
	}
	d.client = c
}

func (d *discoverySource[T]) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var selector types.String
	if d.key != "" {
		p := path.Root(d.key)
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, p, &selector)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if strings.TrimSpace(selector.ValueString()) == "" {
			resp.Diagnostics.AddAttributeError(p, "Invalid lookup", "Supply a nonblank "+d.key+".")
			return
		}
	}
	result, err := d.read(d.client, ctx, selector.ValueString())
	if err != nil {
		discoveryError(&resp.Diagnostics, d.kind, d.key, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, result)...)
}

// discoveryError reports a failed data source read. key is empty for a source without a lookup argument.
func discoveryError(diags *diag.Diagnostics, kind, key string, err error) {
	if authError(diags, err) {
		return
	}
	var problem *client.APIError
	var missing *client.MissingFieldError
	detail := "The workspace API did not return a valid response."
	switch {
	case errors.Is(err, client.ErrNoMatch):
		detail = "No visible match. Check the organization, permissions and exact " + key + "."
	case errors.Is(err, client.ErrAmbiguous):
		detail = "Multiple visible matches. The " + key + " must be unique."
	case errors.Is(err, client.ErrInvalidPage):
		detail = "Invalid discovery page or repeated cursor."
	case errors.Is(err, client.ErrPageLimit):
		detail = "Stopped at the limit of 1,000 pages without reaching the last page."
	case errors.Is(err, client.ErrNoRevision):
		detail = "The API returned a loop without the required `revision` field."
	case errors.As(err, &missing):
		detail = fmt.Sprintf("The API returned the %s without the required `%s` field.", kind, missing.Field)
	case errors.As(err, &problem):
		detail = fmt.Sprintf("Workspace API: HTTP %d. Check the organization and token permissions.", problem.Status)
		if problem.Status == http.StatusForbidden {
			detail += " Service accounts need the workspace.read or workspace.terraform grant."
		}
	}
	diags.AddError("Cannot read Bonez "+kind, detail)
}
