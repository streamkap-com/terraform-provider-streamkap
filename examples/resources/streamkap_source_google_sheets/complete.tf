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

# Three of Google Sheets' sign-ins: a service account key, a refresh token you
# minted with your own OAuth client, and Connect with Google through that client
# (auth_mode "oauth").

variable "google_sheets_service_account_key" {
  type      = string
  sensitive = true
}

variable "google_sheets_client_secret" {
  type      = string
  sensitive = true
}

variable "google_sheets_refresh_token" {
  type      = string
  sensitive = true
}

locals {
  google_sheets_definitions = jsonencode([
    {
      name        = "orders"
      spreadsheet = "https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit"
      sheet       = "Orders"
      range       = "A1:F"
      key_columns = ["A"]
    },
    {
      name          = "customers"
      spreadsheet   = "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
      named_range   = "CustomerList"
      always_reread = true
    },
  ])
}

resource "streamkap_source_google_sheets" "example" {
  name                = "google-sheets"
  auth_mode           = "service_account"
  service_account_key = var.google_sheets_service_account_key
  sheets              = local.google_sheets_definitions
  resources           = ["spreadsheet_metadata", "sheet_metadata", "sheet_orders", "sheet_customers"]
}

resource "streamkap_source_google_sheets" "refresh_token" {
  name          = "google-sheets-refresh-token"
  auth_mode     = "refresh_token"
  client_id     = "1234567890-abc.apps.googleusercontent.com"
  client_secret = var.google_sheets_client_secret
  refresh_token = var.google_sheets_refresh_token
  sheets        = local.google_sheets_definitions
  resources     = ["sheet_orders", "sheet_customers"]
}

# Connect with Google through your own OAuth client (auth_mode "oauth"): get the grant with the Streamkap CLI right before applying (the
# "Get an OAuth grant" guide has the steps); Terraform cannot run the consent page.
variable "google_sheets_oauth_grant_id" {
  type      = string
  sensitive = true
}

resource "streamkap_source_google_sheets" "oauth" {
  name           = "google-sheets-oauth"
  auth_mode      = "oauth"
  client_id      = "1234567890-abc.apps.googleusercontent.com"
  client_secret  = var.google_sheets_client_secret
  oauth_grant_id = var.google_sheets_oauth_grant_id
  sheets         = local.google_sheets_definitions
  resources      = ["sheet_orders", "sheet_customers"]
}

# Connect with Google through Streamkap's app (auth_mode "streamkap_app") ends in
# a file picker that only the Streamkap UI runs: create that source in the UI,
# then import it (see import.sh) with oauth_grant_id left unset.

output "google_sheets_source_id" {
  value = streamkap_source_google_sheets.example.id
}
