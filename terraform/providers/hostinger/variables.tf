variable "ssh_public_key" {
  description = "SSH public key for initial administrative access"
  type        = string
}

variable "admin_user" {
  description = "Non-root administrative user"
  type        = string
}

variable "admin_uid" {
  description = "Numeric UID for administrative user"
  type        = number
}

variable "nodes" {
  description = "Hostinger VPS definitions keyed by role (bright, handover)"
  type = map(object({
    plan           = string
    data_center_id = number
    template_id    = number
    hostname       = string
  }))
}
