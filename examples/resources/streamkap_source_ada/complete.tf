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

variable "ada_api_key" {
  type      = string
  sensitive = true
}

resource "streamkap_source_ada" "example" {
  name           = "ada"
  instance_host  = "acme.eu.ada.support"
  api_key        = var.ada_api_key
  resources      = ["conversations", "messages", "knowledge_articles", "knowledge_sources", "knowledge_tags"]
  backfill_start = "2026-01-01"
}

output "ada_source_id" {
  value = streamkap_source_ada.example.id
}
