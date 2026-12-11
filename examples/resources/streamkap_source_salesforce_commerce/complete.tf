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

variable "salesforce_commerce_client_secret" {
  type      = string
  sensitive = true
}

variable "salesforce_commerce_ocapi_client_secret" {
  type      = string
  sensitive = true
}

variable "salesforce_commerce_bm_user_password" {
  type      = string
  sensitive = true
}

resource "streamkap_source_salesforce_commerce" "example" {
  name            = "salesforce-commerce"
  short_code      = "kv7kzm78"
  organization_id = "f_ecom_zzte_053"
  client_id       = "00000000-0000-0000-0000-000000000001"
  client_secret   = var.salesforce_commerce_client_secret

  # The Open Commerce API (OCAPI) client, for the resources read through it.
  # The three fields come together.
  ocapi_client_id     = "00000000-0000-0000-0000-000000000002"
  ocapi_client_secret = var.salesforce_commerce_ocapi_client_secret
  instance_hostname   = "abcd-001.dx.commercecloud.salesforce.com"

  # Only for order_notes: a Business Manager user, with the OCAPI client above.
  bm_user_login    = "streamkap-reader@example.com"
  bm_user_password = var.salesforce_commerce_bm_user_password

  site_ids            = ["RefArch"]
  customer_list_ids   = ["RefArchCustomers"]
  custom_object_types = ["LoyaltyTier"]
  inventory_list_ids  = ["inventory"]
  resources = [
    "orders",
    "order_product_items",
    "order_notes",
    "customers",
    "customer_groups",
    "products",
    "catalogs",
    "categories",
    "promotions",
    "custom_objects",
    "inventory_lists",
    "inventory_list_records",
    "sites",
  ]
  backfill_start = "2026-01-01"
}

output "salesforce_commerce_source_id" {
  value = streamkap_source_salesforce_commerce.example.id
}
