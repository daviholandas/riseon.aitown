variable "domain" {
  description = "Public base domain of the factory and its product sites (e.g. example.com)"
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$", var.domain))
    error_message = "domain must be a lowercase DNS name."
  }
}

variable "cloudflare_zone_id" {
  description = "Cloudflare zone ID that holds the public records"
  type        = string
}

variable "cloudflare_account_id" {
  description = "Cloudflare account ID that owns the backup buckets"
  type        = string
}

variable "r2_jurisdiction" {
  description = "R2 jurisdiction of the backup buckets"
  type        = string
  default     = "default"

  validation {
    condition     = contains(["default", "eu", "fedramp", "us"], var.r2_jurisdiction)
    error_message = "r2_jurisdiction must be default, eu, fedramp or us."
  }
}

variable "servers" {
  description = "Public addresses of the servers keyed by a stable inventory name (not by role). DNS reads only these addresses; Terraform never manages a server."
  type = map(object({
    ipv4 = string
    ipv6 = optional(string, "")
  }))

  validation {
    condition = alltrue([
      for s in values(var.servers) :
      can(regex("^([0-9]{1,3}\\.){3}[0-9]{1,3}$", s.ipv4)) &&
      (s.ipv6 == "" || can(regex("^[0-9A-Fa-f:]+$", s.ipv6)))
    ])
    error_message = "Each server needs a public IPv4 address and an optional IPv6 address."
  }
}

variable "roles" {
  description = "Server name (key of var.servers) that holds each role. Moving a role is changing one value here; DNS record names stay fixed and only their content changes."
  type = object({
    bright   = string
    handover = string
  })

  validation {
    condition = (
      contains(keys(var.servers), var.roles.bright) &&
      contains(keys(var.servers), var.roles.handover) &&
      var.roles.bright != var.roles.handover
    )
    error_message = "roles.bright and roles.handover must name two distinct keys of var.servers."
  }
}

variable "public_product_sites" {
  description = "First-level public product site labels (e.g. [\"app\"] creates app.<domain>). Private names live in Headscale and are never published here."
  type        = list(string)
  default     = []

  validation {
    condition = alltrue([
      for s in var.public_product_sites :
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", s)) &&
      !contains(["headscale", "internal", "bright", "handover"], s)
    ]) && length(distinct(var.public_product_sites)) == length(var.public_product_sites)
    error_message = "Each public_product_sites entry must be a distinct lowercase DNS label and must not use headscale, internal, bright or handover."
  }
}

variable "backup_buckets" {
  description = "R2 bucket name holding the daily restic backups of each role"
  type = object({
    bright   = string
    handover = string
  })

  validation {
    condition = alltrue([
      for name in values(var.backup_buckets) :
      can(regex("^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$", name))
    ]) && var.backup_buckets.bright != var.backup_buckets.handover
    error_message = "backup_buckets must be two distinct valid R2 bucket names."
  }
}

variable "dns_record_ids" {
  description = "Existing Cloudflare DNS record IDs keyed like headscale.a, headscale.aaaa, site.<label>.a and site.<label>.aaaa. A record without an id is created; a plan that wants to create a record that already exists means its id is missing."
  type        = map(string)
  default     = {}
}

variable "github_owner" {
  description = "GitHub user or organization that owns the factory repositories"
  type        = string
}

variable "github_repositories" {
  description = "Factory-owned repositories only. Product repositories manage their own rules and the factory shows them in onboarding."
  type = map(object({
    default_branch                = optional(string, "main")
    ruleset_name                  = optional(string, "protect-main")
    ruleset_id                    = optional(number, 0)
    required_checks               = optional(list(string), [])
    strict_required_status_checks = optional(bool, true)
    pull_request = optional(object({
      dismiss_stale_reviews_on_push     = optional(bool, true)
      require_code_owner_review         = optional(bool, false)
      require_last_push_approval        = optional(bool, false)
      required_approving_review_count   = optional(number, 0)
      required_review_thread_resolution = optional(bool, false)
      allowed_merge_methods             = optional(list(string), ["merge", "squash", "rebase"])
      required_reviewers = optional(list(object({
        file_patterns     = list(string)
        minimum_approvals = number
        reviewer = object({
          id   = number
          type = optional(string, "Team")
        })
      })), [])
    }), {})
    image_signing_environment    = optional(bool, false)
    signing_deployment_policy_id = optional(number, 0)
  }))
  default = {}

  validation {
    condition = alltrue([
      for r in values(var.github_repositories) :
      (!r.image_signing_environment || r.signing_deployment_policy_id > 0) &&
      r.pull_request.required_approving_review_count >= 0 &&
      length(r.pull_request.allowed_merge_methods) > 0 &&
      length(distinct(r.pull_request.allowed_merge_methods)) == length(r.pull_request.allowed_merge_methods) &&
      alltrue([for m in r.pull_request.allowed_merge_methods : contains(["merge", "squash", "rebase"], m)]) &&
      alltrue([
        for rev in r.pull_request.required_reviewers :
        rev.reviewer.type == "Team" && rev.minimum_approvals >= 0 && length(rev.file_patterns) > 0
      ])
    ])
    error_message = "github_repositories needs a signing_deployment_policy_id for the image-signing environment, and pull_request.allowed_merge_methods must be non-empty merge, squash and/or rebase values."
  }
}
