# minimal public DNS
locals {
  node_records = var.expose_node_dns_records ? {} : {}
  tunnel       = "example.cfargotunnel.com"
}
