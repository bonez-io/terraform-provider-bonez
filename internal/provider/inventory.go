// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/bonez-io/terraform-provider-bonez/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
)

func inventorySources() []func() datasource.DataSource {
	text := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Description: description}
	}
	number := func(description string) schema.Int64Attribute {
		return schema.Int64Attribute{Computed: true, Description: description}
	}
	return []func() datasource.DataSource{
		inventory("agents", "handle", map[string]schema.Attribute{
			"handle": text("Handle of the agent."), "display_name": text("Display name of the agent."), "version": number("Version of the agent."),
		}, (*client.BoundClient).Agents),
		inventory("loops", "name", map[string]schema.Attribute{
			"name": text("Name of the loop."), "state": text("State of the loop, as the API returns it."), "revision": number("Revision of the loop. Null for unpublished loops."),
		}, (*client.BoundClient).Loops),
	}
}

// inventorySource lists one kind of object. The list attribute is named after the kind.
type inventorySource[T any] struct {
	kind   string
	schema schema.Schema
	list   func(*client.BoundClient, context.Context) ([]T, error)
	client *client.Client
}

func inventory[T any](kind, key string, fields map[string]schema.Attribute, list func(*client.BoundClient, context.Context) ([]T, error)) func() datasource.DataSource {
	attributes := map[string]schema.Attribute{
		"organization_id": schema.StringAttribute{Computed: true, Description: "Organization ID the credentials select."},
		kind: schema.ListNestedAttribute{
			Computed:     true,
			Description:  fmt.Sprintf("Visible %s, sorted by %s. Empty when there are none.", kind, key),
			NestedObject: schema.NestedAttributeObject{Attributes: fields},
		},
	}
	description := fmt.Sprintf("List every %s visible to the provider credentials.", strings.TrimSuffix(kind, "s"))
	return func() datasource.DataSource {
		return &inventorySource[T]{kind: kind, list: list, schema: schema.Schema{Description: description, Attributes: attributes}}
	}
}

func (d *inventorySource[T]) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.kind
}

func (d *inventorySource[T]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = d.schema
}

func (d *inventorySource[T]) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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

func (d *inventorySource[T]) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	bound := boundOrganization(ctx, d.client, &resp.Diagnostics)
	if bound == nil {
		return
	}
	items, err := d.list(bound, ctx)
	if err != nil {
		discoveryError(&resp.Diagnostics, d.kind, "", err)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), bound.OrganizationID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(d.kind), items)...)
}
