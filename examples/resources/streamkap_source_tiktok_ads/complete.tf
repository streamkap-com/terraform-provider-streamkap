terraform {
  required_providers {
    streamkap = {
      source = "streamkap-com/streamkap"
      # Set version to the release matching this documentation.
      # Beta releases require an exact prerelease version; omission selects stable.
    }
  }
  required_version = ">= 1.5.0"
}

provider "streamkap" {}

# Two of TikTok Ads' sign-ins: the long-term access token of your own TikTok
# developer app (auth_mode "access_token"), and Connect with TikTok through
# Streamkap's app (auth_mode "streamkap_app").

variable "tiktok_ads_access_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_tiktok_ads" "example" {
  name                    = "tiktok-ads"
  auth_mode               = "access_token"
  access_token            = var.tiktok_ads_access_token
  advertiser_id           = "7012345678901234567"
  advertiser_ids          = ["7012345678901234568"]
  resources               = ["advertisers", "campaigns", "ad_groups", "ads", "ads_reports_daily", "custom_spend_by_country"]
  attribution_window_days = 28
  environment             = "production"
  custom_reports = jsonencode([{
    name       = "spend_by_country"
    data_level = "AUCTION_CAMPAIGN"
    dimensions = ["campaign_id", "stat_time_day", "country_code"]
    metrics    = ["spend", "impressions", "clicks"]
  }])
  backfill_start = "2026-01-01"
}

# Connect with TikTok through Streamkap's app (auth_mode "streamkap_app"): get the grant with the Streamkap CLI right before applying (the
# "Get an OAuth grant" guide has the steps); Terraform cannot run the consent page.
variable "tiktok_ads_oauth_grant_id" {
  type      = string
  sensitive = true
}

resource "streamkap_source_tiktok_ads" "connect" {
  name           = "tiktok-ads-connect"
  auth_mode      = "streamkap_app"
  oauth_grant_id = var.tiktok_ads_oauth_grant_id
  advertiser_id  = "7012345678901234567"
  resources      = ["advertisers", "campaigns", "ads_reports_daily"]
}

output "tiktok_ads_source_id" {
  value = streamkap_source_tiktok_ads.example.id
}
