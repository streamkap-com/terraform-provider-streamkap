variable "insiderone_request_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_insiderone" "example" {
  name          = "insider-one"
  partner_name  = "acme"
  request_token = var.insiderone_request_token
  resources     = ["profiles"]
  segment_id    = 12345
}
