variable "google_search_console_service_account_key" {
  type      = string
  sensitive = true
}

resource "streamkap_source_google_search_console" "example" {
  name                = "google-search-console"
  auth_mode           = "service_account"
  service_account_key = var.google_search_console_service_account_key
  site_urls           = ["sc-domain:example.com"]
  resources           = ["search_analytics_by_date", "sites", "sitemaps"]
}
