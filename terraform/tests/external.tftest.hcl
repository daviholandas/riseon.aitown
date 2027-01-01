# Plan-only tests with mocked providers. They need no credentials and touch no API.
# Run from terraform/: terraform init -backend=false && terraform test

mock_provider "cloudflare" {}
mock_provider "github" {}

variables {
  domain                = "example.com"
  cloudflare_zone_id    = "0123456789abcdef0123456789abcdef"
  cloudflare_account_id = "0123456789abcdef0123456789abcdef"

  servers = {
    node-a = {
      ipv4 = "203.0.113.10"
      ipv6 = "2001:db8::10"
    }
    node-b = {
      ipv4 = "203.0.113.20"
      ipv6 = "2001:db8::20"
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
      ruleset_id                   = 1001
      required_checks              = ["validate", "project-kit"]
      image_signing_environment    = true
      signing_deployment_policy_id = 2001
    }
    "example-deploy" = {
      default_branch = "main"
      ruleset_id     = 0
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
      alltrue([for key in keys(local.dns_records) : contains(["headscale.a", "headscale.aaaa", "site.app.a", "site.app.aaaa"], key)]) &&
      alltrue([for key in keys(local.dns_records) : contains(keys(local.dns_imports), key)]) &&
      alltrue([for key, id in local.dns_imports : id == "${var.cloudflare_zone_id}/${var.dns_record_ids[key]}"])
    )
    error_message = "Only the public Headscale record and public product site records may be managed, and existing ids must be imported."
  }

  assert {
    condition = (
      cloudflare_r2_bucket.backup["bright"].name == "example-bright" &&
      cloudflare_r2_bucket.backup["handover"].name == "example-handover" &&
      cloudflare_r2_bucket_lifecycle.backup["bright"].bucket_name == "example-bright" &&
      cloudflare_r2_bucket_lifecycle.backup["bright"].rules[0].abort_multipart_uploads_transition.condition.max_age == 604800 &&
      cloudflare_r2_bucket_lifecycle.backup["bright"].rules[0].delete_objects_transition == null
    )
    error_message = "Backup buckets must only abort incomplete multipart uploads; no lifecycle rule may delete objects."
  }

  assert {
    condition = (
      github_repository_environment.image_signing["example-factory"].environment == "image-signing" &&
      github_repository_environment_deployment_policy.image_signing["example-factory"].branch_pattern == "main"
    )
    error_message = "GitHub image-signing environment and branch policy do not match the configuration."
  }

  assert {
    condition = (
      github_repository_ruleset.default_branch["example-factory"].name == "protect-main" &&
      github_repository_ruleset.default_branch["example-deploy"].name == "protect-main" &&
      contains(keys(local.ruleset_imports), "example-factory") &&
      !contains(keys(local.ruleset_imports), "example-deploy")
    )
    error_message = "An existing ruleset is imported and a repository without a ruleset creates protect-main."
  }

  assert {
    condition = (
      github_repository_ruleset.default_branch["example-factory"].rules[0].pull_request[0].dismiss_stale_reviews_on_push == true &&
      github_repository_ruleset.default_branch["example-factory"].rules[0].pull_request[0].require_code_owner_review == false &&
      github_repository_ruleset.default_branch["example-factory"].rules[0].pull_request[0].require_last_push_approval == false &&
      github_repository_ruleset.default_branch["example-factory"].rules[0].pull_request[0].required_approving_review_count == 0 &&
      github_repository_ruleset.default_branch["example-factory"].rules[0].pull_request[0].required_review_thread_resolution == false &&
      join(",", github_repository_ruleset.default_branch["example-factory"].rules[0].pull_request[0].allowed_merge_methods) == "merge,squash,rebase" &&
      length(github_repository_ruleset.default_branch["example-factory"].rules[0].pull_request[0].required_reviewers) == 0
    )
    error_message = "pull_request defaults must not lock a single owner out or turn off stale-review dismissal."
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
      github_repository_environment.image_signing["example-factory"].environment == "image-signing" &&
      github_repository_ruleset.default_branch["example-factory"].name == "protect-main"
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

run "new_public_site_without_id_is_created" {
  command = plan

  variables {
    public_product_sites = ["app", "new"]
  }

  assert {
    condition = (
      cloudflare_dns_record.records["site.new.a"].name == "new.example.com" &&
      cloudflare_dns_record.records["site.new.a"].content == "203.0.113.20" &&
      cloudflare_dns_record.records["site.new.aaaa"].name == "new.example.com" &&
      cloudflare_dns_record.records["site.new.aaaa"].content == "2001:db8::20"
    )
    error_message = "A public site without a recorded id must be created from the handover address."
  }

  assert {
    condition = (
      contains(keys(local.dns_records), "site.new.a") &&
      !contains(keys(local.dns_imports), "site.new.a") &&
      !contains(keys(local.dns_imports), "site.new.aaaa")
    )
    error_message = "A record without an id must not be imported."
  }
}
