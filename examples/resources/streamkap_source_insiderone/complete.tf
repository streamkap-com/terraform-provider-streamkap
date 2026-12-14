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

variable "insiderone_request_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_insiderone" "example" {
  name          = "insider-one"
  partner_name  = "acme"
  request_token = var.insiderone_request_token
  resources     = ["profiles", "events"]
  segment_id    = 12345
  event_selection = jsonencode([{
    event_name = "purchase"
    params     = ["currency", "custom.order_id"]
  }])
  export_window_days  = 7
  event_lookback_days = 14
  api_version         = "v2"
  backfill_start      = "2026-01-01"
}

output "insiderone_source_id" {
  value = streamkap_source_insiderone.example.id
}
