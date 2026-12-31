# Tokens come from the environment, never from variables or state:
# - Cloudflare: CLOUDFLARE_API_TOKEN (Zone:Read + DNS:Edit on the zone; Workers R2 Storage:Edit)
# - GitHub:     GITHUB_TOKEN (fine-grained PAT on the factory repositories, Administration: Read and write)
provider "cloudflare" {}

provider "github" {
  owner = var.github_owner
}

locals {
  # Roles point at stable server keys, so a role swap only changes addresses.
  # Servers themselves are not managed by Terraform; only their addresses are used.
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

  # Import only records whose id was provided; a record without an id is created. The provider imports a record as
  # <zone_id>/<dns_record_id>.
  dns_imports = {
    for key, record in local.dns_records : key => "${var.cloudflare_zone_id}/${var.dns_record_ids[key]}"
    if contains(keys(var.dns_record_ids), key) && var.dns_record_ids[key] != ""
  }

  signing_repositories = {
    for name, repo in var.github_repositories : name => repo if repo.image_signing_environment
  }

  ruleset_imports = {
    for name, repo in var.github_repositories : name => repo if repo.ruleset_id > 0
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
  for_each = local.dns_imports
  to       = cloudflare_dns_record.records[each.key]
  id       = each.value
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
# Retention belongs to `restic forget --prune` alone. A restic repository shares
# `config`, `keys/*` and old packs between snapshots, so no age-based delete rule
# can be used: it would destroy the whole repository. Only incomplete multipart
# uploads are aborted. The provider does not support importing this resource.
resource "cloudflare_r2_bucket_lifecycle" "backup" {
  for_each = var.backup_buckets

  account_id   = var.cloudflare_account_id
  bucket_name  = cloudflare_r2_bucket.backup[each.key].name
  jurisdiction = var.r2_jurisdiction

  rules = [{
    id         = "abort-incomplete-multipart-uploads"
    enabled    = true
    conditions = { prefix = "" }
    abort_multipart_uploads_transition = {
      condition = { type = "Age", max_age = 7 * 86400 }
    }
  }]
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
      allowed_merge_methods             = each.value.pull_request.allowed_merge_methods
      dismiss_stale_reviews_on_push     = each.value.pull_request.dismiss_stale_reviews_on_push
      require_code_owner_review         = each.value.pull_request.require_code_owner_review
      require_last_push_approval        = each.value.pull_request.require_last_push_approval
      required_approving_review_count   = each.value.pull_request.required_approving_review_count
      required_review_thread_resolution = each.value.pull_request.required_review_thread_resolution

      dynamic "required_reviewers" {
        for_each = each.value.pull_request.required_reviewers
        content {
          file_patterns     = required_reviewers.value.file_patterns
          minimum_approvals = required_reviewers.value.minimum_approvals
          reviewer {
            id   = required_reviewers.value.reviewer.id
            type = required_reviewers.value.reviewer.type
          }
        }
      }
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
  for_each = local.ruleset_imports
  to       = github_repository_ruleset.default_branch[each.key]
  id       = "${each.key}:${each.value.ruleset_id}"
}
