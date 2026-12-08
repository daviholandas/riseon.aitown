variable "domain" {
  description = "Primary public base domain (e.g., example.com)"
  type        = string
  default     = "example.com"
}

variable "enable_hostinger" {
  description = "Enable Hostinger VPS provisioning module (requires HOSTINGER_API_TOKEN)"
  type        = bool
  default     = false
}

variable "enable_cloudflare_dns" {
  description = "Enable Cloudflare DNS module (requires CLOUDFLARE_API_TOKEN)"
  type        = bool
  default     = false
}

variable "cloudflare_zone_id" {
  description = "Cloudflare Zone ID for the primary domain"
  type        = string
  default     = ""
}

variable "hub_ipv4" {
  description = "Public IPv4 address of the Hub VPS (used when enable_hostinger = false)"
  type        = string
  default     = ""
}

variable "hub_ipv6" {
  description = "Optional public IPv6 address of the Hub VPS"
  type        = string
  default     = ""
}

variable "spoke_ipv4" {
  description = "Public IPv4 address of the Spoke VPS (used when enable_hostinger = false)"
  type        = string
  default     = ""
}

variable "spoke_ipv6" {
  description = "Optional public IPv6 address of the Spoke VPS"
  type        = string
  default     = ""
}

variable "ssh_public_key" {
  description = "SSH public key for initial administrative access"
  type        = string

  validation {
    condition     = can(regex("^ssh-(ed25519|rsa|ecdsa-[^ ]+) [A-Za-z0-9+/=]+( .*)?$", trimspace(var.ssh_public_key)))
    error_message = "ssh_public_key must contain a single valid SSH public key."
  }
}

variable "admin_user" {
  description = "Non-root administrative Unix user"
  type        = string
  default     = "admin"

  validation {
    condition     = can(regex("^[a-z_][a-z0-9_-]*[$]?$", var.admin_user))
    error_message = "admin_user must be a safe Unix username without spaces or shell metacharacters."
  }
}

variable "admin_uid" {
  description = "Numeric UID for the administrative user"
  type        = number
  default     = 1000

  validation {
    condition     = var.admin_uid > 0
    error_message = "admin_uid must be a positive integer."
  }
}

variable "hostinger_nodes" {
  description = "Optional map of Hostinger VPS definitions keyed by role (hub, spoke)"
  type = map(object({
    plan           = string
    data_center_id = number
    template_id    = number
    hostname       = string
  }))
  default = {
    hub = {
      plan           = "KVM 2"
      data_center_id = 24
      template_id    = 1214
      hostname       = "aitown-hub"
    }
    spoke = {
      plan           = "KVM 4"
      data_center_id = 24
      template_id    = 1214
      hostname       = "aitown-spoke"
    }
  }
}
