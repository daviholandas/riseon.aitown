locals {
  ipv4_records = merge(
    var.bright_ipv4 != "" ? {
      headscale = { name = "headscale.${var.domain}", value = var.bright_ipv4 }
    } : {},
    var.expose_node_dns_records && var.bright_ipv4 != "" ? {
      bright = { name = "bright.${var.domain}", value = var.bright_ipv4 }
    } : {},
    var.expose_node_dns_records && var.handover_ipv4 != "" ? {
      handover = { name = "handover.${var.domain}", value = var.handover_ipv4 }
    } : {},
    var.public_ingress_mode == "direct" && var.handover_ipv4 != "" ? {
      for s in var.public_app_subdomains : "app_${s}" => { name = "${s}.${var.domain}", value = var.handover_ipv4 }
    } : {}
  )

  ipv6_records = merge(
    var.bright_ipv6 != "" ? {
      headscale = { name = "headscale.${var.domain}", value = var.bright_ipv6 }
    } : {},
    var.expose_node_dns_records && var.bright_ipv6 != "" ? {
      bright = { name = "bright.${var.domain}", value = var.bright_ipv6 }
    } : {},
    var.expose_node_dns_records && var.handover_ipv6 != "" ? {
      handover = { name = "handover.${var.domain}", value = var.handover_ipv6 }
    } : {},
    var.public_ingress_mode == "direct" && var.handover_ipv6 != "" ? {
      for s in var.public_app_subdomains : "app_${s}" => { name = "${s}.${var.domain}", value = var.handover_ipv6 }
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

# Zero-port Handover public apps ingress: explicit 1st-level proxied CNAMEs (<app>.<domain>, e.g. app-demo.<domain>)
# into Cloudflare Tunnel (compatible with Cloudflare Free Universal SSL, WAF/DDoS protected, zero public Handover ports).
resource "cloudflare_dns_record" "apps_tunnel_cname" {
  for_each = var.public_ingress_mode == "tunnel" && var.cloudflare_tunnel_id != "" ? toset(var.public_app_subdomains) : toset([])

  zone_id = var.zone_id
  name    = "${each.value}.${var.domain}"
  type    = "CNAME"
  content = "${var.cloudflare_tunnel_id}.cfargotunnel.com"
  ttl     = 1
  proxied = true
}

moved {
  from = cloudflare_dns_record.a["hub"]
  to   = cloudflare_dns_record.a["bright"]
}

moved {
  from = cloudflare_dns_record.a["spoke"]
  to   = cloudflare_dns_record.a["handover"]
}

moved {
  from = cloudflare_dns_record.aaaa["hub"]
  to   = cloudflare_dns_record.aaaa["bright"]
}

moved {
  from = cloudflare_dns_record.aaaa["spoke"]
  to   = cloudflare_dns_record.aaaa["handover"]
}
