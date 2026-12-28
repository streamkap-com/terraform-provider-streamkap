terraform {
  required_providers {
    streamkap = {
      source  = "streamkap-com/streamkap"
      version = "3.6.0"
    }
  }
}

provider "streamkap" {}
