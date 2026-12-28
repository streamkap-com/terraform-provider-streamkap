variable "pendo_integration_key" {
  type      = string
  sensitive = true
}

resource "streamkap_source_pendo" "example" {
  name            = "pendo"
  region          = "us"
  integration_key = var.pendo_integration_key
  resources       = ["pages", "features", "guides", "visitors", "accounts"]
}
