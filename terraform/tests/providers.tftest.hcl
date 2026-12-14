# Plan-only regression tests (dummy values, nothing is applied). Run without HOSTINGER_API_TOKEN set:
#   terraform -chdir=terraform init -backend=false && terraform -chdir=terraform test
variables {
  enable_hostinger   = false
  cloudflare_zone_id = "0123456789abcdef0123456789abcdef"
  hub_ipv4           = "203.0.113.10"
  spoke_ipv4         = "203.0.113.20"
  ssh_public_key     = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDUMMY test"
}

# The guided deploy with dns.provider=cloudflare and existing VPS: the disabled Hostinger provider needs no token.
run "cloudflare_dns_without_hostinger_token" {
  command = plan

  variables {
    enable_cloudflare_dns = true
  }

  assert {
    condition     = length(module.hostinger) == 0 && length(module.cloudflare_dns) == 1
    error_message = "expected only the Cloudflare DNS module"
  }
}
