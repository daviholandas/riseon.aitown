locals {
  effective_hub_ipv4   = var.enable_hostinger ? module.hostinger[0].hub_ipv4 : var.hub_ipv4
  effective_hub_ipv6   = var.enable_hostinger ? module.hostinger[0].hub_ipv6 : var.hub_ipv6
  effective_spoke_ipv4 = var.enable_hostinger ? module.hostinger[0].spoke_ipv4 : var.spoke_ipv4
  effective_spoke_ipv6 = var.enable_hostinger ? module.hostinger[0].spoke_ipv6 : var.spoke_ipv6
}

module "hostinger" {
  count  = var.enable_hostinger ? 1 : 0
  source = "./providers/hostinger"

  ssh_public_key = var.ssh_public_key
  admin_user     = var.admin_user
  admin_uid      = var.admin_uid
  nodes          = var.hostinger_nodes
}

module "cloudflare_dns" {
  count  = var.enable_cloudflare_dns ? 1 : 0
  source = "./dns/cloudflare"

  zone_id                 = var.cloudflare_zone_id
  domain                  = var.domain
  hub_ipv4                = local.effective_hub_ipv4
  hub_ipv6                = local.effective_hub_ipv6
  spoke_ipv4              = local.effective_spoke_ipv4
  spoke_ipv6              = local.effective_spoke_ipv6
  public_ingress_mode     = var.public_ingress_mode
  cloudflare_tunnel_id    = var.cloudflare_tunnel_id
  public_app_subdomains   = var.public_app_subdomains
  expose_node_dns_records = var.expose_node_dns_records
}
