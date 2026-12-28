variable "tiktok_ads_access_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_tiktok_ads" "example" {
  name          = "tiktok-ads"
  access_token  = var.tiktok_ads_access_token
  advertiser_id = "7012345678901234567"
  resources     = ["advertisers", "campaigns", "ad_groups", "ads", "campaigns_reports_daily"]
}
