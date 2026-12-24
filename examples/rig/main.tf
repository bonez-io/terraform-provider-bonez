# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

terraform {
  required_providers {
    bonez = { source = "bonez-io/bonez" }
  }
}

provider "bonez" {}

resource "bonez_rig" "review" {
  rig_id = "review-rig"
  spec_json = jsonencode({
    name = "Review"
    main = {
      model    = "fixture/primary"
      fallback = ["fixture/backup"]
    }
  })
}
