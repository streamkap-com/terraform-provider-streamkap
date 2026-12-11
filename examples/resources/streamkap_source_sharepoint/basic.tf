variable "sharepoint_client_secret" {
  type      = string
  sensitive = true
}

resource "streamkap_source_sharepoint" "example" {
  name          = "sharepoint"
  tenant_id     = "contoso.onmicrosoft.com"
  client_id     = "11111111-2222-4333-8444-555555555555"
  client_secret = var.sharepoint_client_secret
  sharepoint_sources = jsonencode([{
    name     = "orders"
    kind     = "list"
    site_url = "https://contoso.sharepoint.com/sites/Finance"
    list     = "Orders"
  }])
  resources = ["list_orders"]
}
