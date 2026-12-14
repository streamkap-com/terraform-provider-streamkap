variable "cj_affiliate_access_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_cj_affiliate" "example" {
  name         = "cj-affiliate"
  access_token = var.cj_affiliate_access_token
  company_id   = "1234567"
  resources    = ["advertiser_commissions"]
}
