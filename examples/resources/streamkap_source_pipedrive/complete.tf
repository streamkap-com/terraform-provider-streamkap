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

variable "pipedrive_api_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_pipedrive" "example" {
  name           = "pipedrive"
  api_token      = var.pipedrive_api_token
  resources      = ["deals", "archived_deals", "persons", "organizations", "activities", "products", "notes", "leads", "pipelines", "stages", "users"]
  backfill_start = "2026-01-01"
}

output "pipedrive_source_id" {
  value = streamkap_source_pipedrive.example.id
}
