// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package main

import (
	"context"
	"log"

	"github.com/bonez-io/terraform-provider-bonez/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
)

func main() {
	err := providerserver.Serve(context.Background(), provider.New, providerserver.ServeOpts{
		Address: "registry.terraform.io/bonez-io/bonez",
	})
	if err != nil {
		log.Fatal(err)
	}
}
