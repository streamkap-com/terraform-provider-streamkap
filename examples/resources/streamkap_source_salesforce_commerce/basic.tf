variable "salesforce_commerce_client_secret" {
  type      = string
  sensitive = true
}

resource "streamkap_source_salesforce_commerce" "example" {
  name            = "salesforce-commerce"
  short_code      = "kv7kzm78"
  organization_id = "f_ecom_zzte_053"
  client_id       = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
  client_secret   = var.salesforce_commerce_client_secret
  resources       = ["orders", "customers", "products"]
}
