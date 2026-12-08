# Providers are optional and configured via environment variables when enabled:
# - Hostinger: HOSTINGER_API_TOKEN (when enable_hostinger = true)
# - Cloudflare: CLOUDFLARE_API_TOKEN (when enable_cloudflare_dns = true)
provider "hostinger" {}

provider "cloudflare" {}
