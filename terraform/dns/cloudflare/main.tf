locals {
  ipv4_records = merge(
    var.hub_ipv4 != "" ? {
      headscale = { name = "headscale.${var.domain}", value = var.hub_ipv4 }
      hub       = { name = "hub.${var.domain}", value = var.hub_ipv4 }
    } : {},
    var.spoke_ipv4 != "" ? {
      spoke = { name = "spoke.${var.domain}", value = var.spoke_ipv4 }
      apps  = { name = "*.apps.${var.domain}", value = var.spoke_ipv4 }
    } : {}
  )

  ipv6_records = merge(
    var.hub_ipv6 != "" ? {
      headscale = { name = "headscale.${var.domain}", value = var.hub_ipv6 }
      hub       = { name = "hub.${var.domain}", value = var.hub_ipv6 }
    } : {},
    var.spoke_ipv6 != "" ? {
      spoke = { name = "spoke.${var.domain}", value = var.spoke_ipv6 }
      apps  = { name = "*.apps.${var.domain}", value = var.spoke_ipv6 }
    } : {}
  )
}

# DNS-only (proxied = false) is required for Headscale TLS-ALPN-01, DERP UDP 3478,
# SSH endpoints, and direct Envoy Gateway TLS termination on Spoke.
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
