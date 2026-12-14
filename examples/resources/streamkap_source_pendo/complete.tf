terraform {
  required_providers {
    streamkap = {
      source = "streamkap-com/streamkap"
      # Set version to the release matching this documentation.
      # Beta releases require an exact prerelease version; omission selects stable.
    }
  }
  required_version = ">= 1.5.0"
}

provider "streamkap" {}

variable "pendo_integration_key" {
  type      = string
  sensitive = true
}

resource "streamkap_source_pendo" "example" {
  name                       = "pendo"
  region                     = "eu"
  integration_key            = var.pendo_integration_key
  app_ids                    = ["-323232", "4567890123"]
  include_anonymous_visitors = false
  resources                  = ["pages", "features", "guides", "visitors", "accounts", "events", "page_events", "feature_events"]
  backfill_start             = "2026-01-01"
}

output "pendo_source_id" {
  value = streamkap_source_pendo.example.id
}
