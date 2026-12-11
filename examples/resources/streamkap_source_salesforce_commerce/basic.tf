variable "salesforce_commerce_client_secret" {
  type      = string
  sensitive = true
}

resource "streamkap_source_salesforce_commerce" "example" {
  name            = "salesforce-commerce"
  short_code      = "kv7kzm78"
  organization_id = "f_ecom_zzte_053"
  client_id       = "00000000-0000-0000-0000-000000000001"
  client_secret   = var.salesforce_commerce_client_secret
  resources       = ["orders", "customers", "products"]
}
