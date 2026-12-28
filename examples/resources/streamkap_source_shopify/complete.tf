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

# The Dev Dashboard app (auth_mode "client_credentials", the default) and, below,
# a legacy custom app created in the Shopify admin before January 1, 2026.

variable "shopify_client_secret" {
  type      = string
  sensitive = true
}

variable "shopify_access_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_shopify" "example" {
  name           = "shopify"
  shop           = "acme-store"
  auth_mode      = "client_credentials"
  client_id      = "0123456789abcdef0123456789abcdef"
  client_secret  = var.shopify_client_secret
  api_version    = "2026-10"
  resources      = ["orders", "order_line_items", "customers", "products", "product_variants", "inventory_levels", "locations"]
  backfill_start = "2026-01-01"
}

resource "streamkap_source_shopify" "legacy" {
  name         = "shopify-legacy"
  shop         = "acme-legacy-store"
  auth_mode    = "access_token"
  access_token = var.shopify_access_token
  resources    = ["orders", "customers"]
}

output "shopify_source_id" {
  value = streamkap_source_shopify.example.id
}
