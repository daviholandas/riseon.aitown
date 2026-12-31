# Plan-only tests with mocked providers. They need no credentials and touch no API.
# Run from terraform/: terraform init -backend=false && terraform test

mock_provider "cloudflare" {}
mock_provider "github" {}
mock_provider "hostinger" {}

variables {
  domain                = "example.com"
  cloudflare_zone_id    = "0123456789abcdef0123456789abcdef"
  cloudflare_account_id = "0123456789abcdef0123456789abcdef"

  servers = {
    node-a = {
      vps_id         = 101
      plan           = "hostingercom-vps-kvm4-1m"
      data_center_id = 1
      template_id    = 1214
      hostname       = "node-a.example.com"
      ipv4           = "203.0.113.10"
      ipv6           = "2001:db8::10"
    }
    node-b = {
      vps_id         = 102
      plan           = "hostingercom-vps-kvm2-1m"
      data_center_id = 1
      template_id    = 1214
      hostname       = "node-b.example.com"
      ipv4           = "203.0.113.20"
      ipv6           = "2001:db8::20"
    }
  }

  roles                = { bright = "node-a", handover = "node-b" }
  public_product_sites = ["app"]
  backup_buckets       = { bright = "example-bright", handover = "example-handover" }

  dns_record_ids = {
    "headscale.a"    = "rec-headscale-a"
    "headscale.aaaa" = "rec-headscale-aaaa"
    "site.app.a"     = "rec-app-a"
    "site.app.aaaa"  = "rec-app-aaaa"
  }

  github_owner = "octo-org"
  github_repositories = {
    "example-factory" = {
      default_branch               = "main"
      ruleset_name                 = "factory-default-branch"
      ruleset_id                   = 1001
      required_checks              = ["validate", "project-kit"]
      image_signing_environment    = true
      signing_deployment_policy_id = 2001
    }
  }
}

# Every existing object is reached through an import block, so the mock provider
# requires one override per target. Values come from the configuration.
override_resource {
  target = cloudflare_dns_record.records["headscale.a"]
}

override_resource {
  target = cloudflare_dns_record.records["headscale.aaaa"]
}

override_resource {
  target = cloudflare_dns_record.records["site.app.a"]
}

override_resource {
  target = cloudflare_dns_record.records["site.app.aaaa"]
}

override_resource {
  target = cloudflare_r2_bucket.backup["bright"]
}

override_resource {
  target = cloudflare_r2_bucket.backup["handover"]
}

override_resource {
  target = hostinger_vps.servers["node-a"]
}

override_resource {
  target = hostinger_vps.servers["node-b"]
}

override_resource {
  target = github_repository_environment.image_signing["example-factory"]
}

override_resource {
  target = github_repository_environment_deployment_policy.image_signing["example-factory"]
}

override_resource {
  target = github_repository_ruleset.default_branch["example-factory"]
}

run "adopted_resources_keep_their_names" {
  command = plan

  assert {
    condition = (
      cloudflare_dns_record.records["headscale.a"].name == "headscale.example.com" &&
      cloudflare_dns_record.records["headscale.a"].content == "203.0.113.10" &&
      cloudflare_dns_record.records["headscale.aaaa"].content == "2001:db8::10" &&
      cloudflare_dns_record.records["site.app.a"].name == "app.example.com" &&
      cloudflare_dns_record.records["site.app.a"].content == "203.0.113.20" &&
      cloudflare_dns_record.records["site.app.aaaa"].content == "2001:db8::20" &&
      cloudflare_dns_record.records["headscale.a"].proxied == false &&
      cloudflare_dns_record.records["site.app.a"].proxied == false
    )
    error_message = "DNS records do not match the current roles."
  }

  assert {
    condition = (
      length(local.dns_records) == 4 &&
      alltrue([for key in keys(local.dns_records) : contains(["headscale.a", "headscale.aaaa", "site.app.a", "site.app.aaaa"], key)])
    )
    error_message = "Only the public Headscale record and public product site records may be managed."
  }

  assert {
    condition = (
      cloudflare_r2_bucket.backup["bright"].name == "example-bright" &&
      cloudflare_r2_bucket.backup["handover"].name == "example-handover" &&
      cloudflare_r2_bucket_lifecycle.backup["bright"].bucket_name == "example-bright"
    )
    error_message = "Backup buckets do not match the configured names."
  }

  assert {
    condition = (
      hostinger_vps.servers["node-a"].hostname == "node-a.example.com" &&
      hostinger_vps.servers["node-b"].hostname == "node-b.example.com"
    )
    error_message = "Servers must be imported under stable keys."
  }

  assert {
    condition = (
      github_repository_environment.image_signing["example-factory"].environment == "image-signing" &&
      github_repository_environment_deployment_policy.image_signing["example-factory"].branch_pattern == "main" &&
      github_repository_ruleset.default_branch["example-factory"].name == "factory-default-branch"
    )
    error_message = "GitHub environment and branch rules do not match the configuration."
  }
}

run "role_swap_changes_only_the_addresses" {
  command = plan

  variables {
    roles = { bright = "node-b", handover = "node-a" }
  }

  assert {
    condition = (
      cloudflare_dns_record.records["headscale.a"].content == "203.0.113.20" &&
      cloudflare_dns_record.records["headscale.aaaa"].content == "2001:db8::20" &&
      cloudflare_dns_record.records["site.app.a"].content == "203.0.113.10" &&
      cloudflare_dns_record.records["site.app.aaaa"].content == "2001:db8::10"
    )
    error_message = "Role swap did not move the records to the new role addresses."
  }

  assert {
    condition = (
      cloudflare_dns_record.records["headscale.a"].name == "headscale.example.com" &&
      cloudflare_dns_record.records["site.app.a"].name == "app.example.com" &&
      cloudflare_r2_bucket.backup["bright"].name == "example-bright" &&
      cloudflare_r2_bucket.backup["handover"].name == "example-handover" &&
      hostinger_vps.servers["node-a"].hostname == "node-a.example.com" &&
      hostinger_vps.servers["node-b"].hostname == "node-b.example.com" &&
      github_repository_environment.image_signing["example-factory"].environment == "image-signing" &&
      github_repository_ruleset.default_branch["example-factory"].name == "factory-default-branch"
    )
    error_message = "A role swap must not rename, replace or recreate anything else."
  }

  assert {
    condition = (
      output.role_addresses.bright.ipv4 == "203.0.113.20" &&
      output.role_addresses.handover.ipv4 == "203.0.113.10"
    )
    error_message = "Role addresses output did not follow the swap."
  }
}
