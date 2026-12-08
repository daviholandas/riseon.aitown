locals {
  ipv4_records = merge(
    var.hub_ipv4 != "" ? {
      headscale = { name = "headscale.${var.domain}", value = var.hub_ipv4 }
    } : {},
    var.expose_node_dns_records && var.hub_ipv4 != "" ? {
      hub = { name = "hub.${var.domain}", value = var.hub_ipv4 }
    } : {},
    var.expose_node_dns_records && var.spoke_ipv4 != "" ? {
      spoke = { name = "spoke.${var.domain}", value = var.spoke_ipv4 }
    } : {},
    var.public_ingress_mode == "direct" && var.spoke_ipv4 != "" ? {
      apps = { name = "*.apps.${var.domain}", value = var.spoke_ipv4 }
    } : {}
  )

  ipv6_records = merge(
    var.hub_ipv6 != "" ? {
      headscale = { name = "headscale.${var.domain}", value = var.hub_ipv6 }
    } : {},
    var.expose_node_dns_records && var.hub_ipv6 != "" ? {
      hub = { name = "hub.${var.domain}", value = var.hub_ipv6 }
    } : {},
    var.expose_node_dns_records && var.spoke_ipv6 != "" ? {
      spoke = { name = "spoke.${var.domain}", value = var.spoke_ipv6 }
    } : {},
    var.public_ingress_mode == "direct" && var.spoke_ipv6 != "" ? {
      apps = { name = "*.apps.${var.domain}", value = var.spoke_ipv6 }
    } : {}
  )
}

# DNS-only (proxied = false) is required for Headscale TLS-ALPN-01 and DERP UDP 3478.
# By default, headscale.<domain> is the ONLY unproxied public infrastructure DNS record.
resource "cloudflare_dns_record" "a" {
  for_each = local.ipv4_records

  zone_id = var.zone_id
  name    = each.value.name
  type    = "A"
  content = each.value.value
  ttl     = 300
  proxied = false
}

resource "cloudflare_dns_record" "aaaa" {
  for_each = local.ipv6_records

  zone_id = var.zone_id
  name    = each.value.name
  type    = "AAAA"
  content = each.value.value
  ttl     = 300
  proxied = false
}

# Zero-port Spoke public apps ingress: Cloudflare-proxied CNAME into Cloudflare Tunnel (WAF/DDoS protected, no public Spoke IP/ports).
resource "cloudflare_dns_record" "apps_tunnel_cname" {
  count = var.public_ingress_mode == "tunnel" && var.cloudflare_tunnel_id != "" ? 1 : 0

  zone_id = var.zone_id
  name    = "*.apps.${var.domain}"
  type    = "CNAME"
  content = "${var.cloudflare_tunnel_id}.cfargotunnel.com"
  ttl     = 1
  proxied = true
}
