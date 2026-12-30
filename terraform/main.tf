locals {
  # hub_*/spoke_* are the former names of the variables; an existing terraform.tfvars keeps working.
  bright_ipv4   = var.bright_ipv4 != "" ? var.bright_ipv4 : var.hub_ipv4
  bright_ipv6   = var.bright_ipv6 != "" ? var.bright_ipv6 : var.hub_ipv6
  handover_ipv4 = var.handover_ipv4 != "" ? var.handover_ipv4 : var.spoke_ipv4
  handover_ipv6 = var.handover_ipv6 != "" ? var.handover_ipv6 : var.spoke_ipv6

  hostinger_nodes = { for role, node in var.hostinger_nodes : lookup({ hub = "bright", spoke = "handover" }, role, role) => node }

  effective_bright_ipv4   = var.enable_hostinger ? module.hostinger[0].bright_ipv4 : local.bright_ipv4
  effective_bright_ipv6   = var.enable_hostinger ? module.hostinger[0].bright_ipv6 : local.bright_ipv6
  effective_handover_ipv4 = var.enable_hostinger ? module.hostinger[0].handover_ipv4 : local.handover_ipv4
  effective_handover_ipv6 = var.enable_hostinger ? module.hostinger[0].handover_ipv6 : local.handover_ipv6
}

module "hostinger" {
  count  = var.enable_hostinger ? 1 : 0
  source = "./providers/hostinger"

  ssh_public_key = var.ssh_public_key
  admin_user     = var.admin_user
  admin_uid      = var.admin_uid
  nodes          = local.hostinger_nodes
}

module "cloudflare_dns" {
  count  = var.enable_cloudflare_dns ? 1 : 0
  source = "./dns/cloudflare"

  zone_id                 = var.cloudflare_zone_id
  domain                  = var.domain
  bright_ipv4             = local.effective_bright_ipv4
  bright_ipv6             = local.effective_bright_ipv6
  handover_ipv4           = local.effective_handover_ipv4
  handover_ipv6           = local.effective_handover_ipv6
  public_ingress_mode     = var.public_ingress_mode
  cloudflare_tunnel_id    = var.cloudflare_tunnel_id
  public_app_subdomains   = var.public_app_subdomains
  expose_node_dns_records = var.expose_node_dns_records
}
