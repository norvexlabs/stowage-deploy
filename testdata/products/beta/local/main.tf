terraform {
  backend "local" {}
}

variable "slug" { type = string }
variable "zone" { type = string }
# The release's inputs (--input), never null.
variable "inputs" {
  type     = map(string)
  nullable = false
  default  = {}
}
variable "installers" { type = map(string) }
variable "release_version" { type = string }
# Wired from alpha, and held back (null) until analyzer_key is given: both or neither.
variable "endpoint" {
  type    = string
  default = null
}
# The kit alpha's hub issues for the app, taken at its first install.
variable "app_kits" {
  type    = map(string)
  default = {}
}
variable "app_codes" {
  type      = map(string)
  ephemeral = true
  sensitive = true
  default   = {}
}
variable "analyzer_key" {
  type      = string
  sensitive = true
  default   = null
}

resource "terraform_data" "server" {
  input = var.endpoint
}

resource "terraform_data" "analyzer" {
  input = var.analyzer_key == null ? "none" : sha256(var.analyzer_key)
}

output "boxes" {
  value = {
    app = {
      made          = true
      address       = "192.0.2.20"
      user          = "ops"
      host_key_line = "192.0.2.20 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeFakeFakeFakeFakeFakeFakeFakeFakeFake"
      short_name    = "beta"
      version       = var.release_version
      names         = ["app.${var.slug}.example"]
      ctl_path      = "/opt/beta/beta-stow"
      server        = "terraform_data.server"
      remake        = ["terraform_data.server"]
    }
  }
}

output "endpoint_taken" {
  value = var.endpoint
}

output "inputs" {
  value = var.inputs
}
