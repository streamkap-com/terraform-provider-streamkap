variable "google_sheets_service_account_key" {
  type      = string
  sensitive = true
}

resource "streamkap_source_google_sheets" "example" {
  name                = "google-sheets"
  auth_mode           = "service_account"
  service_account_key = var.google_sheets_service_account_key
  sheets = jsonencode([{
    name        = "orders"
    spreadsheet = "https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit"
    sheet       = "Orders"
  }])
  resources = ["sheet_orders"]
}
