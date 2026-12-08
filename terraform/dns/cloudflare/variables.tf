variable "zone_id" {
  description = "Cloudflare Zone ID"
  type        = string
}

variable "domain" {
  description = "Primary domain name"
  type        = string
}

variable "hub_ipv4" {
  description = "Hub VPS public IPv4"
  type        = string
}

variable "hub_ipv6" {
  description = "Optional Hub VPS public IPv6"
  type        = string
  default     = ""
}

variable "spoke_ipv4" {
  description = "Spoke VPS public IPv4"
  type        = string
}

variable "spoke_ipv6" {
  description = "Optional Spoke VPS public IPv6"
  type        = string
  default     = ""
}
