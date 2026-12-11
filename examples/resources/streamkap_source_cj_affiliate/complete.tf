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

variable "cj_affiliate_access_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_cj_affiliate" "example" {
  name           = "cj-affiliate"
  access_token   = var.cj_affiliate_access_token
  company_id     = "1234567"
  company_ids    = ["2345678", "3456789"]
  resources      = ["advertiser_commissions", "publisher_commissions"]
  backfill_start = "2026-01-01"
}

output "cj_affiliate_source_id" {
  value = streamkap_source_cj_affiliate.example.id
}
