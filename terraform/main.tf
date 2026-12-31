# Tokens come from the environment, never from variables or state:
# - Cloudflare: CLOUDFLARE_API_TOKEN (Zone:Read + DNS:Edit on the zone; Workers R2 Storage:Edit)
# - Hostinger:  HOSTINGER_API_TOKEN (VPS read/import)
# - GitHub:     GITHUB_TOKEN (fine-grained PAT on the factory repositories, Administration: Read and write)
provider "cloudflare" {}

provider "hostinger" {}

provider "github" {
  owner = var.github_owner
}

locals {
  # Roles point at stable server keys, so a role swap only changes addresses.
  bright_server   = var.servers[var.roles.bright]
  handover_server = var.servers[var.roles.handover]

  # Only the records in use today: public Headscale on the bright role and the
  # public product sites on the handover role. Private names stay in Headscale.
  dns_records = merge(
    {
      "headscale.a" = {
        name    = "headscale.${var.domain}"
        type    = "A"
        content = local.bright_server.ipv4
      }
    },
    local.bright_server.ipv6 != "" ? {
      "headscale.aaaa" = {
        name    = "headscale.${var.domain}"
        type    = "AAAA"
        content = local.bright_server.ipv6
      }
    } : {},
    {
      for site in var.public_product_sites : "site.${site}.a" => {
        name    = "${site}.${var.domain}"
        type    = "A"
        content = local.handover_server.ipv4
      }
    },
    merge([
      for site in var.public_product_sites : local.handover_server.ipv6 != "" ? {
        "site.${site}.aaaa" = {
          name    = "${site}.${var.domain}"
          type    = "AAAA"
          content = local.handover_server.ipv6
        }
      } : {}
    ]...)
  )

  signing_repositories = {
    for name, repo in var.github_repositories : name => repo if repo.image_signing_environment
  }
}

# DNS-only (proxied = false): Headscale keeps TLS-ALPN-01 and DERP/3478, and
# public product sites keep Caddy ACME TLS-ALPN-01.
resource "cloudflare_dns_record" "records" {
  for_each = local.dns_records

  zone_id = var.cloudflare_zone_id
  name    = each.value.name
  type    = each.value.type
  content = each.value.content
  ttl     = 300
  proxied = false
}

import {
  for_each = local.dns_records
  to       = cloudflare_dns_record.records[each.key]
  id       = var.dns_record_ids[each.key]
}

resource "cloudflare_r2_bucket" "backup" {
  for_each = var.backup_buckets

  account_id = var.cloudflare_account_id
  name       = each.value

  lifecycle {
    prevent_destroy = true
  }
}

import {
  for_each = var.backup_buckets
  to       = cloudflare_r2_bucket.backup[each.key]
  id       = "${var.cloudflare_account_id}/${each.value}/${var.r2_jurisdiction}"
}

# R2 versioning is not exposed by the pinned Cloudflare provider (5.30.0).
# Lifecycle is the retention guard on top of restic's own forget/prune:
# abort incomplete multipart uploads after 7 days and expire objects older than
# the safety cap (restic keeps at most 6 monthly snapshots, well below it).
# The provider does not support importing this resource; the rules are declared here.
resource "cloudflare_r2_bucket_lifecycle" "backup" {
  for_each = var.backup_buckets

  account_id   = var.cloudflare_account_id
  bucket_name  = cloudflare_r2_bucket.backup[each.key].name
  jurisdiction = var.r2_jurisdiction

  rules = [{
    id         = "backup-retention"
    enabled    = true
    conditions = { prefix = "" }
    abort_multipart_uploads_transition = {
      condition = { type = "Age", max_age = 7 * 86400 }
    }
    delete_objects_transition = {
      condition = { type = "Age", max_age = var.backup_retention_days * 86400 }
    }
  }]
}

# Imported only as a guard: a plan may never destroy or replace a server.
# template_id changes are ignored because provider v0.1.23 updates it by calling
# the recreate API without SSH keys; use terraform/reinstall-vps.sh instead.
resource "hostinger_vps" "servers" {
  for_each = var.servers

  plan           = each.value.plan
  data_center_id = each.value.data_center_id
  template_id    = each.value.template_id
  hostname       = each.value.hostname

  lifecycle {
    prevent_destroy = true
    ignore_changes  = [template_id]
  }
}

import {
  for_each = var.servers
  to       = hostinger_vps.servers[each.key]
  id       = tostring(each.value.vps_id)
}

# image-signing environment, main branch only. Secrets are never managed here:
# set them in Settings -> Environments -> image-signing (see docs/v2/external-resources.md).
resource "github_repository_environment" "image_signing" {
  for_each = local.signing_repositories

  repository  = each.key
  environment = "image-signing"

  deployment_branch_policy {
    protected_branches     = false
    custom_branch_policies = true
  }
}

import {
  for_each = local.signing_repositories
  to       = github_repository_environment.image_signing[each.key]
  id       = "${each.key}:image-signing"
}

resource "github_repository_environment_deployment_policy" "image_signing" {
  for_each = local.signing_repositories

  repository     = each.key
  environment    = github_repository_environment.image_signing[each.key].environment
  branch_pattern = each.value.default_branch
}

import {
  for_each = { for name, repo in local.signing_repositories : name => repo if repo.signing_deployment_policy_id > 0 }
  to       = github_repository_environment_deployment_policy.image_signing[each.key]
  id       = "${each.key}:image-signing:${each.value.signing_deployment_policy_id}"
}

# Branch rules of the factory repositories. Empty bypass list: no actor bypasses them.
resource "github_repository_ruleset" "default_branch" {
  for_each = var.github_repositories

  repository  = each.key
  name        = each.value.ruleset_name
  target      = "branch"
  enforcement = "active"

  conditions {
    ref_name {
      include = ["~DEFAULT_BRANCH"]
      exclude = []
    }
  }

  rules {
    deletion         = true
    non_fast_forward = true

    pull_request {
      require_code_owner_review       = each.value.require_code_owner_review
      required_approving_review_count = each.value.required_approving_review_count
    }

    dynamic "required_status_checks" {
      for_each = length(each.value.required_checks) > 0 ? [1] : []
      content {
        strict_required_status_checks_policy = each.value.strict_required_status_checks

        dynamic "required_check" {
          for_each = each.value.required_checks
          content {
            context = required_check.value
          }
        }
      }
    }
  }
}

import {
  for_each = { for name, repo in var.github_repositories : name => repo if repo.ruleset_id > 0 }
  to       = github_repository_ruleset.default_branch[each.key]
  id       = "${each.key}:${each.value.ruleset_id}"
}
