# Providers are optional and configured via environment variables when enabled:
# - Hostinger: HOSTINGER_API_TOKEN (when enable_hostinger = true)
# - Cloudflare: CLOUDFLARE_API_TOKEN (when enable_cloudflare_dns = true)
#
# Terraform configures every declared provider, even when all of its modules have count = 0, and the Hostinger
# provider refuses to be configured without a token. When it is disabled it gets an inert value (no resource or data
# source can call the API with it); when enabled, null makes it read HOSTINGER_API_TOKEN.
provider "hostinger" {
  api_token = var.enable_hostinger ? null : "disabled"
}

provider "cloudflare" {}
