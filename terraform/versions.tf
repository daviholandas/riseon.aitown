terraform {
  required_version = ">= 1.9, < 2.0"

  # The operator supplies the state path outside the repository with
  # terraform/state.sh (see docs/v2/external-resources.md). CI uses -backend=false.
  backend "local" {}

  required_providers {
    cloudflare = {
      source  = "cloudflare/cloudflare"
      version = "~> 5.0"
    }
    github = {
      source  = "integrations/github"
      version = "~> 6.0"
    }
    hostinger = {
      source  = "hostinger/hostinger"
      version = "~> 0.1.23"
    }
  }
}
