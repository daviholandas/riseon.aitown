output "domain" {
  description = "Primary domain configured for the platform"
  value       = var.domain
}

output "headscale_fqdn" {
  description = "Public Headscale control plane FQDN"
  value       = "headscale.${var.domain}"
}

output "bright_endpoints" {
  description = "Effective Bright VPS addresses"
  value = {
    ipv4         = local.effective_bright_ipv4
    ipv6         = local.effective_bright_ipv6
    private_fqdn = "bright.internal.${var.domain}"
  }
}

output "handover_endpoints" {
  description = "Effective Handover VPS addresses"
  value = {
    ipv4                = local.effective_handover_ipv4
    ipv6                = local.effective_handover_ipv6
    private_fqdn        = "handover.internal.${var.domain}"
    public_app_pattern  = "app-<name>.${var.domain}"
    public_apps         = [for s in var.public_app_subdomains : "${s}.${var.domain}"]
    public_ingress_mode = var.public_ingress_mode
  }
}

output "hostinger" {
  description = "Hostinger provisioning outputs when enabled"
  value       = var.enable_hostinger ? module.hostinger[0] : null
}

output "cloudflare_dns" {
  description = "Cloudflare DNS outputs when enabled"
  value       = var.enable_cloudflare_dns ? module.cloudflare_dns[0] : null
}
