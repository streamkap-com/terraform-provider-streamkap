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

variable "freshdesk_api_key" {
  type      = string
  sensitive = true
}

resource "streamkap_source_freshdesk" "example" {
  name           = "freshdesk"
  domain         = "acme"
  api_key        = var.freshdesk_api_key
  resources      = ["tickets", "conversations", "contacts", "companies", "agents", "groups", "ticket_fields", "solution_articles"]
  backfill_start = "2026-01-01"
}

output "freshdesk_source_id" {
  value = streamkap_source_freshdesk.example.id
}
