variable "zone_id" {
  description = "Cloudflare Zone ID"
  type        = string
}

variable "domain" {
  description = "Primary domain name"
  type        = string
}

variable "bright_ipv4" {
  description = "Bright VPS public IPv4"
  type        = string
}

variable "bright_ipv6" {
  description = "Optional Bright VPS public IPv6"
  type        = string
  default     = ""
}

variable "handover_ipv4" {
  description = "Handover VPS public IPv4"
  type        = string
}

variable "handover_ipv6" {
  description = "Optional Handover VPS public IPv6"
  type        = string
  default     = ""
}

variable "public_ingress_mode" {
  description = "Handover 1st-level <app>.<domain> ingress mode: tunnel (Cloudflare Tunnel CNAME) or direct (A/AAAA)"
  type        = string
  default     = "tunnel"
}

variable "cloudflare_tunnel_id" {
  description = "Cloudflare Tunnel UUID for 1st-level <app>.<domain> CNAMEs in tunnel mode"
  type        = string
  default     = ""
}

variable "public_app_subdomains" {
  description = "Explicit list of 1st-level public app subdomain labels (e.g. [\"app-demo\"])"
  type        = list(string)
  default     = []
}

variable "expose_node_dns_records" {
  description = "Publish bootstrap-only bright.<domain> and handover.<domain> A/AAAA records publicly"
  type        = bool
  default     = false
}
