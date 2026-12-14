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

# Three of SharePoint's sign-ins: your Entra app with a client secret
# (auth_mode "app_secret", the default), with a certificate
# ("app_certificate"), and Connect with SharePoint as a user ("delegated").

variable "sharepoint_client_secret" {
  type      = string
  sensitive = true
}

variable "sharepoint_certificate" {
  type      = string
  sensitive = true
}

variable "sharepoint_certificate_password" {
  type      = string
  sensitive = true
}

locals {
  sharepoint_definitions = jsonencode([
    {
      name     = "orders"
      kind     = "list"
      site_url = "https://contoso.sharepoint.com/sites/Finance"
      list     = "Orders"
    },
    {
      name         = "contracts"
      kind         = "library"
      site_url     = "https://contoso.sharepoint.com/sites/Legal"
      list         = "Documents"
      contents     = "text"
      file_pattern = "*.docx"
    },
  ])
}

resource "streamkap_source_sharepoint" "example" {
  name               = "sharepoint"
  auth_mode          = "app_secret"
  cloud              = "global"
  tenant_id          = "contoso.onmicrosoft.com"
  client_id          = "11111111-2222-4333-8444-555555555555"
  client_secret      = var.sharepoint_client_secret
  sharepoint_sources = local.sharepoint_definitions
  resources          = ["sites", "lists", "list_orders", "library_contracts", "file_text_contracts"]
}

resource "streamkap_source_sharepoint" "certificate" {
  name                 = "sharepoint-certificate"
  auth_mode            = "app_certificate"
  tenant_id            = "contoso.onmicrosoft.com"
  client_id            = "11111111-2222-4333-8444-555555555555"
  certificate          = var.sharepoint_certificate
  certificate_password = var.sharepoint_certificate_password
  sharepoint_sources   = local.sharepoint_definitions
  resources            = ["list_orders", "library_contracts", "file_text_contracts"]
}

# Connect with SharePoint as a user (auth_mode "delegated"): get the grant with the Streamkap CLI right before applying (the
# "Get an OAuth grant" guide has the steps); Terraform cannot run the consent page.
resource "streamkap_source_sharepoint" "delegated" {
  name               = "sharepoint-delegated"
  auth_mode          = "delegated"
  tenant_id          = "contoso.onmicrosoft.com"
  client_id          = "11111111-2222-4333-8444-555555555555"
  client_secret      = var.sharepoint_client_secret
  oauth_grant_id     = var.sharepoint_oauth_grant_id
  sharepoint_sources = local.sharepoint_definitions
  resources          = ["list_orders", "library_contracts", "file_text_contracts"]
}

variable "sharepoint_oauth_grant_id" {
  type      = string
  sensitive = true
}

output "sharepoint_source_id" {
  value = streamkap_source_sharepoint.example.id
}
