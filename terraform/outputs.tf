output "domain" {
  description = "Primary domain configured for the platform"
  value       = var.domain
}

output "headscale_fqdn" {
  description = "Public Headscale control plane FQDN"
  value       = "headscale.${var.domain}"
}

output "hub_endpoints" {
  description = "Effective Hub VPS addresses"
  value = {
    ipv4         = local.effective_hub_ipv4
    ipv6         = local.effective_hub_ipv6
    private_fqdn = "hub.internal.${var.domain}"
  }
}

output "spoke_endpoints" {
  description = "Effective Spoke VPS addresses"
  value = {
    ipv4                = local.effective_spoke_ipv4
    ipv6                = local.effective_spoke_ipv6
    private_fqdn        = "spoke.internal.${var.domain}"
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
