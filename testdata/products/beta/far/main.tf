# beta's root on the second test cloud: every contract variable, so each command runs it.
terraform {
  backend "s3" {}
}

variable "slug" { type = string }
variable "zone" { type = string }
# The cloud's account variables.
variable "bucket" { type = string }
variable "far_account" { type = string }
variable "ssh_sources" {
  type     = list(string)
  nullable = false
}
variable "power" {
  type    = string
  default = "on"
}
variable "deletion_protection" {
  type    = bool
  default = true
}
variable "secret_inputs_version" {
  type    = number
  default = 1
}
variable "secrets_export" {
  type      = map(string)
  sensitive = true
  default   = null
}
variable "restore_pending" {
  type    = bool
  default = false
}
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
  input = { power = var.power }
}

resource "terraform_data" "endpoint" {
  input = var.endpoint
}

resource "terraform_data" "firewall" {
  input = var.ssh_sources
}

resource "terraform_data" "credentials" {
  input            = "again"
  triggers_replace = [var.secret_inputs_version]
}

resource "terraform_data" "install" {
  input = { version = var.release_version, deletion_protection = var.deletion_protection }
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
      remake        = ["terraform_data.server", "terraform_data.install"]
    }
  }
}

output "endpoint_taken" {
  value = var.endpoint
}

output "inputs" {
  value = var.inputs
}

# What the unit's own cloud gives it, and where it is.
output "given" {
  value = {
    bucket   = var.bucket
    account  = var.far_account
    sources  = var.ssh_sources
    location = var.zone
  }
}

output "kits" {
  value = keys(var.app_kits)
}

output "credentials_id" {
  value = terraform_data.credentials.id
}

output "install_id" {
  value = terraform_data.install.id
}
