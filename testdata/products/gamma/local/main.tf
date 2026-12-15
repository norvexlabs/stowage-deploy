# gamma's root: the hub always made; the edge made once its kit is given (an instance named in
# edge_kits: a path at the apply that takes it, then "" on every later apply). Each install
# refuses destroy and replace while deletion_protection is true (a destroy-time provisioner).
terraform {
  backend "local" {}
}

variable "slug" { type = string }
variable "zone" { type = string }
# The release's inputs (--input): given on every run, never null.
variable "inputs" {
  type     = map(string)
  nullable = false
}
variable "power" {
  type    = string
  default = "on"
}
variable "ssh_sources" {
  type     = list(string)
  nullable = false
}
# Raised by credentials: a unit it applies.
variable "secret_inputs_version" {
  type    = number
  default = 1
}
variable "installers" { type = map(string) }
variable "release_version" { type = string }
variable "deletion_protection" {
  type    = bool
  default = true
}
variable "size" {
  type    = string
  default = "small"
}
# A generated secret, kept in an operator file, taken from the exports by a restore.
variable "admin_password" {
  type      = string
  sensitive = true
  default   = null
}
variable "tags" {
  type    = list(string)
  default = []
}
# A map option: labels → a JSON object.
variable "labels" {
  type    = map(string)
  default = {}
}
variable "join_key" {
  type      = string
  sensitive = true
  default   = null
}
variable "edge_kits" {
  type    = map(string)
  default = {}
}
variable "edge_codes" {
  type      = map(string)
  ephemeral = true
  sensitive = true
  default   = {}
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
# Given, the hub's record is replaced with its server: what a restore must refuse (contract rule 7).
variable "hub_record" {
  type    = string
  default = ""
}
# The stack's stack_ipv6, read by the hub's seed once, when it is made: a change later is refused
# at plan, as the VM module refuses it.
variable "stack_ipv6" {
  type    = bool
  default = null
}
variable "proof_dir" {
  type    = string
  default = null
}

locals {
  edge_made = contains(keys(var.edge_kits), "edge")
  proof     = var.proof_dir == null ? "" : var.proof_dir
}

resource "terraform_data" "hub_server" {
  input = { power = var.power, size = var.size }
}

resource "terraform_data" "hub_seed" {
  input = { stack_ipv6 = var.stack_ipv6 }
  lifecycle {
    ignore_changes = [input]
  }
}

resource "terraform_data" "hub_install" {
  input = { installer = var.installers["hub"], deletion_protection = var.deletion_protection }
  lifecycle {
    precondition {
      condition     = terraform_data.hub_seed.input.stack_ipv6 == var.stack_ipv6
      error_message = "stack_ipv6: the hub was made with another"
    }
  }
  provisioner "local-exec" {
    when    = destroy
    command = self.input.deletion_protection ? "echo 'hub: deletion protection is on' >&2; exit 1" : "true"
  }
}

# Outside every remake: a restore's -replace of the hub server replaces it too when hub_record is
# given.
resource "terraform_data" "hub_record" {
  triggers_replace = var.hub_record == "" ? "none" : terraform_data.hub_server.id
}

resource "terraform_data" "edge_server" {
  count = local.edge_made ? 1 : 0
  input = var.power
}

resource "terraform_data" "edge_install" {
  count = local.edge_made ? 1 : 0
  input = { installer = var.installers["edge"], deletion_protection = var.deletion_protection }
  provisioner "local-exec" {
    command     = "test -z \"$KIT\" || test -z \"$P\" || { sha256sum < \"$KIT\" > \"$P/edge.kit.sha256\" && printf %s \"$CODE\" | sha256sum > \"$P/edge.code.sha256\" && stat -c '%a' \"$KIT\" \"$(dirname \"$KIT\")\" | tr '\\n' ' ' > \"$P/edge.kit.mode\"; }"
    environment = { KIT = var.edge_kits["edge"], CODE = lookup(var.edge_codes, "edge", ""), P = local.proof }
  }
  provisioner "local-exec" {
    when    = destroy
    command = self.input.deletion_protection ? "echo 'edge: deletion protection is on' >&2; exit 1" : "true"
  }
}

output "boxes" {
  value = {
    hub = {
      made          = true
      address       = "192.0.2.50"
      user          = "ops"
      host_key_line = "192.0.2.50 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGammaHubGammaHubGammaHubGammaHubGamma"
      short_name    = "gamma"
      version       = var.release_version
      names         = ["core.${var.slug}.example"]
      ctl_path      = "/opt/gamma/gamma-stow"
      server        = "terraform_data.hub_server"
      remake        = ["terraform_data.hub_server", "terraform_data.hub_seed", "terraform_data.hub_install"]
    }
    edge = {
      made          = local.edge_made
      address       = "192.0.2.51"
      user          = local.edge_made ? "ops" : null
      host_key_line = local.edge_made ? "192.0.2.51 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGammaEdgeGammaEdgeGammaEdgeGammaEdgeGamma" : null
      short_name    = local.edge_made ? "gamma" : null
      version       = local.edge_made ? var.release_version : null
      names         = ["edge.${var.slug}.example"]
      ctl_path      = local.edge_made ? "/opt/gamma/gamma-stow" : null
      server        = local.edge_made ? "terraform_data.edge_server[0]" : null
      remake        = local.edge_made ? ["terraform_data.edge_server[0]", "terraform_data.edge_install[0]"] : []
    }
  }
}

# What a restore replaced, and what it kept.
output "ids" {
  value = { hub_server = terraform_data.hub_server.id, hub_install = terraform_data.hub_install.id }
}
# Whether the hub's install is protected (what a restore lifts).
output "protected" {
  value = terraform_data.hub_install.input.deletion_protection
}
output "restore" {
  value = { pending = var.restore_pending, exported = nonsensitive(var.secrets_export == null ? [] : sort(keys(var.secrets_export))) }
}

output "labels" {
  value = var.labels
}

# What the root was given as its admin password, hashed ("" when none).
output "admin_sha" {
  value = nonsensitive(var.admin_password == null ? "" : sha256(var.admin_password))
}

output "inputs" {
  value = var.inputs
}
