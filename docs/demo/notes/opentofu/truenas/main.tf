# One box, `app`, of the fictional product notes on TrueNAS SCALE: the root stowage-deploy runs as
# the unit `notes` of docs/demo/record.sh's recording. The VM module is the package `ship` vendors at
# modules/vm (stowage.yaml's opentofu.modules), pinned by digest there.

module "app" {
  source = "../modules/vm/modules/truenas"

  # The address this call has in the root: every address in its box starts with it.
  self_address = "module.app"
  power        = var.power

  # The VM, its zvol and its staging dataset are named by the slug without its dashes.
  name           = var.slug
  pool           = var.pool
  parent_dataset = var.parent_dataset
  attach         = var.attach
  address        = var.address
  gateway        = var.gateway
  dns            = var.dns
  insecure       = var.insecure
  disk_dir       = var.disk_dir

  installer           = var.installers["app"]
  release_version     = var.release_version
  user                = var.user
  ssh_key_file        = var.ssh_key_file
  ssh_sources         = var.ssh_sources
  deletion_protection = var.deletion_protection

  tls = "internal"
  domains = {
    app = "app.notes.test"
    api = "api.notes.test"
  }
  inputs                = var.inputs
  secret_inputs_version = var.secret_inputs_version
  backup                = var.backup
  secrets_export        = var.secrets_export == null ? null : lookup(var.secrets_export, "app", null)
  restore_pending       = var.restore_pending
}
