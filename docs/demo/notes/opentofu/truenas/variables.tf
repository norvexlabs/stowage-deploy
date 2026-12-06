# The root contract's variables (rule 3), by its names; TrueNAS's account variables; the
# descriptor's location variable (pool); the product's own (address, the mirror).

variable "slug" {
  description = "The deployment's slug: the VM's name on TrueNAS is it without its dashes."
  type        = string
}

variable "pool" {
  description = "The location variable (the descriptor's location_var): the pool the VM's zvol is made in."
  type        = string
}

# The host's account variables (stowage-deploy's TrueNAS provider gives them; its endpoint and key
# come from the environment).

variable "parent_dataset" {
  type = string
}

variable "attach" {
  description = "The bridge the VM's NIC attaches to."
  type        = string
}

variable "gateway" {
  type = string
}

variable "dns" {
  type = list(string)
}

variable "insecure" {
  description = "The host's certificate is self-signed."
  type        = bool
  default     = false
}

variable "power" {
  type    = string
  default = "on"
}

variable "ssh_sources" {
  type = list(string)
}

variable "ssh_key_file" {
  type    = string
  default = "~/.ssh/id_ed25519"
}

variable "user" {
  type    = string
  default = "ops"
}

variable "deletion_protection" {
  type    = bool
  default = true
}

variable "installers" {
  description = "Box name → installer by digest."
  type        = map(string)
}

variable "release_version" {
  type    = string
  default = null
}

variable "secret_inputs_version" {
  type    = number
  default = null
}

variable "backup" {
  type = object({
    recipients     = list(string)
    destination    = optional(string)
    keep_local     = optional(number)
    retention_days = optional(number)
    schedule       = optional(string)
    profile        = optional(string)
  })
  default = null
}

variable "secrets_export" {
  description = "Box name → its decrypted secrets export, at a restore only."
  type        = map(string)
  default     = null
  sensitive   = true
  ephemeral   = true
}

variable "restore_pending" {
  type    = bool
  default = false
}

variable "registry_pull_user" {
  type    = string
  default = null
}

variable "registry_pull_password" {
  type      = string
  default   = null
  sensitive = true
}

variable "release_public_key_files" {
  type = list(string)
}

variable "disk_dir" {
  type    = string
  default = "~/.cache/terraform-stowage-vm/disks"
}

variable "inputs" {
  description = "The release's inputs (--input, a template's inputs)."
  type        = map(string)
  default     = {}
}

# ---------------------------------------------------------------- the product's own

variable "address" {
  description = "The create option --address: the VM's static IPv4 address with its prefix, out of every DHCP pool."
  type        = string
}

variable "registry" {
  description = "The site's mirror prefix the box installs from (.env NOTES_REGISTRY); null: the release's registry."
  type        = string
  default     = null
}

variable "registry_ca_base64" {
  description = "The mirror's certificate authority, PEM, base64 (.env NOTES_REGISTRY_CA_FILE, given as its content)."
  type        = string
  default     = null
}
