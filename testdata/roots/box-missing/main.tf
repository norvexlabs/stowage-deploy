# alpha's root that forgot its box: `boxes` holds another.
terraform {
  backend "local" {}
}

resource "terraform_data" "server" {}

output "boxes" {
  value = {
    other = {
      made    = true, address = "192.0.2.30", user = "ops", host_key_line = "", short_name = "alpha"
      version = "2026.12.0", names = [], ctl_path = "", server = "terraform_data.server"
      remake  = ["terraform_data.server"]
    }
  }
}
