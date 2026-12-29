# alpha's root on the second test cloud, given that cloud's location and account variables: the contract's backend, variables and `boxes` output, its
# resources terraform_data (the server, the install, the firewall).
terraform {
  backend "s3" {}
}

variable "slug" { type = string }
# A repeated instance's name: its box named after it.
variable "unit_name" {
  type    = string
  default = null
}
# A restore: each box's secrets export, and the restore pending until its backup is restored.
variable "secrets_export" {
  type      = map(string)
  sensitive = true
  default   = null
}
variable "restore_pending" {
  type    = bool
  default = false
}
variable "secret_inputs_version" {
  type    = number
  default = 1
}
variable "region" { type = string }
variable "far_account" { type = string }
# The cloud's account variable.
variable "bucket" {
  type    = string
  default = null
}
# The release's inputs (--input), never null.
variable "inputs" {
  type     = map(string)
  nullable = false
  default  = {}
}
variable "power" {
  type    = string
  default = "on"
}
variable "ssh_sources" {
  type     = list(string)
  nullable = false
}
variable "installers" { type = map(string) }
variable "release_version" { type = string }
variable "deletion_protection" {
  type    = bool
  default = true
}
# The stack's stack_ipv6 (null: not given), as a root passes it to the VM module.
variable "stack_ipv6" {
  type    = bool
  default = null
}
variable "size" {
  type    = string
  default = "small"
}
# A secret the root does not mark sensitive: OpenTofu would print it in a plan; the tool's log
# redacts it.
variable "alpha_token" {
  type    = string
  default = null
}
# Ephemeral: never in a plan or a state; given again at the apply of a saved plan.
variable "join_codes" {
  type      = map(string)
  ephemeral = true
  sensitive = true
  default   = {}
}
# Where the install proves it took its code (a hash of it, never the code).
variable "proof_dir" {
  type    = string
  default = null
}

resource "terraform_data" "server" {
  input = { power = var.power, size = var.size }
}

resource "terraform_data" "firewall" {
  input = var.ssh_sources
}

# Replaced when secret_inputs_version is raised (`credentials`).
resource "terraform_data" "credentials" {
  input            = { token = var.alpha_token }
  triggers_replace = [var.secret_inputs_version]
}

resource "terraform_data" "install" {
  input = { installer = var.installers["hub"], version = var.release_version, deletion_protection = var.deletion_protection }
  provisioner "local-exec" {
    command     = "test -z \"$PROOF\" || printf %s \"$CODE\" | sha256sum > \"$PROOF/hub.code.sha256\""
    environment = { CODE = lookup(var.join_codes, "hub", ""), PROOF = var.proof_dir == null ? "" : var.proof_dir }
  }
  provisioner "local-exec" {
    when    = destroy
    command = self.input.deletion_protection ? "echo 'hub: deletion protection is on' >&2; exit 1" : "true"
  }
}

output "boxes" {
  value = {
    hub = {
      made          = true
      address       = "192.0.2.10"
      user          = "ops"
      host_key_line = "192.0.2.10 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeFakeFakeFakeFakeFakeFakeFakeFakeFake"
      short_name    = "alpha"
      version       = var.release_version
      names         = [var.unit_name == null ? "hub.${var.slug}.example" : "${var.unit_name}.${var.slug}.example"]
      ctl_path      = "/opt/alpha/alpha-stow"
      server        = "terraform_data.server"
      remake        = ["terraform_data.server", "terraform_data.install"]
    }
  }
}

output "endpoint" {
  value = "https://hub.${var.slug}.example/analyze"
}

output "api_key" {
  value     = "hk-${var.slug}-sensitive"
  sensitive = true
}

# The credentials' record, replaced by `credentials`.
output "credentials_id" {
  value = terraform_data.credentials.id
}

output "inputs" {
  value = var.inputs
}

# What the unit's own cloud gives it, and where it is.
output "given" {
  value = {
    bucket   = var.bucket
    sources  = var.ssh_sources
    account  = var.far_account
    location = var.region
  }
}
