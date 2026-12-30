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

variable "public_ingress_mode" {
  description = "Handover public <app>.<domain> ingress mode: tunnel (Cloudflare Tunnel, zero open ports) or direct (443/tcp direct)"
  type        = string
  default     = "tunnel"

  validation {
    condition     = contains(["tunnel", "direct"], var.public_ingress_mode)
    error_message = "public_ingress_mode must be 'tunnel' or 'direct'."
  }
}

variable "cloudflare_tunnel_id" {
  description = "Cloudflare Tunnel UUID for 1st-level <app>.<domain> proxied CNAMEs when public_ingress_mode = 'tunnel'"
  type        = string
  default     = ""
}

variable "public_app_subdomains" {
  description = "Explicit 1st-level public app subdomains (e.g., [\"app-demo\"]) for <app>.<domain>, compatible with Cloudflare Free Universal SSL"
  type        = list(string)
  default     = []

  validation {
    condition = alltrue([
      for s in var.public_app_subdomains :
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", s)) &&
      !contains(["headscale", "internal", "bright", "handover", "hub", "spoke"], s)
    ])
    error_message = "Each public_app_subdomains entry must be a valid 1st-level DNS label and must not use reserved names (headscale, internal, bright, handover, hub, spoke)."
  }
}

variable "expose_node_dns_records" {
  description = "Optional bootstrap-only toggle to publish bright.<domain> and handover.<domain> A/AAAA records publicly"
  type        = bool
  default     = false
}

variable "bright_ipv4" {
  description = "Public IPv4 address of the Bright VPS (used when enable_hostinger = false)"
  type        = string
  default     = ""
}

variable "bright_ipv6" {
  description = "Optional public IPv6 address of the Bright VPS"
  type        = string
  default     = ""
}

variable "handover_ipv4" {
  description = "Public IPv4 address of the Handover VPS (used when enable_hostinger = false)"
  type        = string
  default     = ""
}

variable "handover_ipv6" {
  description = "Optional public IPv6 address of the Handover VPS"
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
  default     = "ops"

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
  description = "Optional map of Hostinger VPS definitions keyed by role (bright, handover)"
  type = map(object({
    plan           = string
    data_center_id = number
    template_id    = number
    hostname       = string
  }))
  default = {
    bright = {
      plan           = "KVM 2"
      data_center_id = 24
      template_id    = 1214
      hostname       = "aitown-bright"
    }
    handover = {
      plan           = "KVM 4"
      data_center_id = 24
      template_id    = 1214
      hostname       = "aitown-handover"
    }
  }
}

variable "hub_ipv4" {
  description = "Deprecated: former name of bright_ipv4"
  type        = string
  default     = ""
}

variable "hub_ipv6" {
  description = "Deprecated: former name of bright_ipv6"
  type        = string
  default     = ""
}

variable "spoke_ipv4" {
  description = "Deprecated: former name of handover_ipv4"
  type        = string
  default     = ""
}

variable "spoke_ipv6" {
  description = "Deprecated: former name of handover_ipv6"
  type        = string
  default     = ""
}
