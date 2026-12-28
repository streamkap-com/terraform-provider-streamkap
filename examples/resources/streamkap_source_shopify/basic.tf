variable "shopify_client_secret" {
  type      = string
  sensitive = true
}

resource "streamkap_source_shopify" "example" {
  name          = "shopify"
  shop          = "acme-store"
  client_id     = "0123456789abcdef0123456789abcdef"
  client_secret = var.shopify_client_secret
  resources     = ["orders", "customers", "products"]
}
