# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

terraform {
  required_providers {
    bonez = { source = "bonez-io/bonez" }
  }
}

provider "bonez" {}

# List every agent and loop visible to the credentials.
data "bonez_agents" "all" {}

data "bonez_loops" "all" {}

output "inventory" {
  value = {
    organization_id = data.bonez_agents.all.organization_id
    agents          = { for a in data.bonez_agents.all.agents : a.handle => a }
    loops           = { for l in data.bonez_loops.all.loops : l.name => l }
  }
}
