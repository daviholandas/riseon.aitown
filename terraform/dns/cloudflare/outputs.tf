output "records_a" {
  value = { for k, r in cloudflare_dns_record.a : k => r.name }
}

output "records_aaaa" {
  value = { for k, r in cloudflare_dns_record.aaaa : k => r.name }
}
