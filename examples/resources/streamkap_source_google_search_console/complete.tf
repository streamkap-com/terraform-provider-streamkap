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

# Three of Google Search Console's sign-ins: a service account key, a refresh
# token you minted with your own OAuth client, and Connect with Google through
# that client (auth_mode "oauth").

variable "google_search_console_service_account_key" {
  type      = string
  sensitive = true
}

variable "google_search_console_client_secret" {
  type      = string
  sensitive = true
}

variable "google_search_console_refresh_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_google_search_console" "example" {
  name                = "google-search-console"
  auth_mode           = "service_account"
  service_account_key = var.google_search_console_service_account_key
  all_sites           = true
  search_types        = ["web", "image"]
  data_state          = "final"
  lookback_days       = 7
  resources           = ["search_analytics_by_date", "search_analytics_by_country", "search_analytics_by_device", "custom_brand_queries", "sites", "sitemaps"]
  custom_reports = jsonencode([{
    name        = "brand_queries"
    dimensions  = ["query", "page"]
    search_type = "web"
  }])
  backfill_start = "2026-01-01"
}

resource "streamkap_source_google_search_console" "refresh_token" {
  name          = "google-search-console-refresh-token"
  auth_mode     = "refresh_token"
  client_id     = "1234567890-abc.apps.googleusercontent.com"
  client_secret = var.google_search_console_client_secret
  refresh_token = var.google_search_console_refresh_token
  site_urls     = ["sc-domain:example.com", "https://www.example.com/"]
  resources     = ["search_analytics_by_date", "sites"]
}

# Connect with Google through your own OAuth client (auth_mode "oauth"): get the grant with the Streamkap CLI right before applying (the
# "Get an OAuth grant" guide has the steps); Terraform cannot run the consent page.
variable "google_search_console_oauth_grant_id" {
  type      = string
  sensitive = true
}

resource "streamkap_source_google_search_console" "oauth" {
  name           = "google-search-console-oauth"
  auth_mode      = "oauth"
  client_id      = "1234567890-abc.apps.googleusercontent.com"
  client_secret  = var.google_search_console_client_secret
  oauth_grant_id = var.google_search_console_oauth_grant_id
  site_urls      = ["sc-domain:example.com"]
  resources      = ["search_analytics_by_date", "sites"]
}

output "google_search_console_source_id" {
  value = streamkap_source_google_search_console.example.id
}
