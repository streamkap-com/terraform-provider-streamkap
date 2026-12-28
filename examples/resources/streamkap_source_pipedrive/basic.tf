variable "pipedrive_api_token" {
  type      = string
  sensitive = true
}

resource "streamkap_source_pipedrive" "example" {
  name      = "pipedrive"
  api_token = var.pipedrive_api_token
  resources = ["deals", "persons", "organizations"]
}
