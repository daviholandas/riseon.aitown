output "domain" {
  description = "Public base domain"
  value       = var.domain
}

output "role_addresses" {
  description = "Public addresses currently serving each role"
  value = {
    bright = {
      ipv4 = local.bright_server.ipv4
      ipv6 = local.bright_server.ipv6
    }
    handover = {
      ipv4 = local.handover_server.ipv4
      ipv6 = local.handover_server.ipv6
    }
  }
}

output "headscale_fqdn" {
  description = "Public Headscale control plane FQDN"
  value       = "headscale.${var.domain}"
}

output "dns_records" {
  description = "Public DNS records managed here, keyed by record role and type"
  value = {
    for key, record in local.dns_records : key => {
      name    = record.name
      type    = record.type
      content = record.content
    }
  }
}

output "backup_buckets" {
  description = "R2 bucket name per role"
  value       = var.backup_buckets
}

output "servers" {
  description = "Imported servers keyed by stable inventory name"
  value = {
    for name, server in var.servers : name => {
      vps_id   = server.vps_id
      hostname = server.hostname
    }
  }
}

output "github_repositories" {
  description = "Factory repositories whose branch rules and image-signing environment are managed here"
  value       = sort(keys(var.github_repositories))
}
