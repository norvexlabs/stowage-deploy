# A root whose box lacks a field of the contract (ctl_path).
terraform {
  backend "local" {}
}

resource "terraform_data" "server" {}

output "boxes" {
  value = {
    hub = {
      made    = true, address = "192.0.2.40", user = "ops", host_key_line = "", short_name = "alpha"
      version = "2026.12.0", names = [], server = "terraform_data.server"
      remake  = ["terraform_data.server"]
    }
  }
}
