# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

terraform {
  required_providers {
    bonez = { source = "bonez-io/bonez" }
  }
}

provider "bonez" {}

# Read one workspace baseline in a single plan. These are fixture selectors.
data "bonez_workspace" "current" {}

data "bonez_agent" "reviewer" {
  handle = "reviewer"
}

data "bonez_loop" "review" {
  name = "demo-review"
}

data "bonez_rig" "standard" {
  name = "Standard"
}

data "bonez_environment" "dev" {
  name = "dev"
}

data "bonez_runner" "build" {
  name = "Runner"
}

data "bonez_plugin" "review" {
  name = "review"
}

output "baseline" {
  value = {
    workspace = data.bonez_workspace.current
    agent     = data.bonez_agent.reviewer
    loop      = data.bonez_loop.review
    rig       = data.bonez_rig.standard
    env       = data.bonez_environment.dev
    runner    = data.bonez_runner.build
    plugin    = data.bonez_plugin.review
  }
}
