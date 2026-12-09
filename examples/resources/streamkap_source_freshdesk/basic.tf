variable "freshdesk_api_key" {
  type      = string
  sensitive = true
}

resource "streamkap_source_freshdesk" "example" {
  name      = "freshdesk"
  domain    = "acme"
  api_key   = var.freshdesk_api_key
  resources = ["tickets", "contacts", "companies"]
}
