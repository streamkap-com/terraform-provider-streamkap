variable "ada_api_key" {
  type      = string
  sensitive = true
}

resource "streamkap_source_ada" "example" {
  name          = "ada"
  instance_host = "acme.ada.support"
  api_key       = var.ada_api_key
  resources     = ["conversations", "messages"]
}
