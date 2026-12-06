terraform {
  required_version = ">= 1.11.0"

  # Root contract rule 1: an empty backend block of the cloud's kind; stowage-deploy gives the
  # rest (with STATE_STORE=local, its own backend_override.tf in the unit's working copy). The
  # state's encryption comes through TF_ENCRYPTION (rule 2).
  backend "s3" {}

  required_providers {
    # Pinned exactly, with their checksums (linux and darwin, amd64 and arm64) in
    # .terraform.lock.hcl.
    truenas = {
      source  = "truenas/truenas"
      version = "1.9.3"
    }
    # In no registry: stowage-deploy installs its signed release into its provider mirror.
    stowage = {
      source  = "norvexlabs/stowage"
      version = "0.14.0"
    }
  }
}

# The host's endpoint and API key come from the environment (TRUENAS_ENDPOINT, TRUENAS_API_KEY),
# which stowage-deploy gives OpenTofu from its .env; the module's steps read the same two.
provider "truenas" {
  insecure = var.insecure
}

# The release registry's pull account and keys (contract variables), and the site's mirror the
# box installs from (the product's .env keys, through the descriptor's env).
provider "stowage" {
  username    = var.registry_pull_user
  password    = var.registry_pull_password
  public_keys = [for f in var.release_public_key_files : file(pathexpand(f))]
  registry    = var.registry
  registry_ca = var.registry_ca_base64 == null ? null : base64decode(var.registry_ca_base64)
}
