# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

terraform {
  required_providers {
    bonez = { source = "bonez-io/bonez" }
  }
}

provider "bonez" {}

resource "bonez_skill" "review" {
  name        = "review-proposal"
  description = "Review an engineering proposal"
  body        = trimspace(file("${path.module}/review.md"))
}

data "bonez_skill" "saved" {
  name = bonez_skill.review.name
}

output "revision" {
  value = data.bonez_skill.saved.revision
}
