output "node_ids" {
  value = { for k, v in hostinger_vps.nodes : k => v.id }
}

output "bright_ipv4" {
  value = try(hostinger_vps.nodes["bright"].ipv4_address, "")
}

output "bright_ipv6" {
  value = try(hostinger_vps.nodes["bright"].ipv6_address, "")
}

output "handover_ipv4" {
  value = try(hostinger_vps.nodes["handover"].ipv4_address, "")
}

output "handover_ipv6" {
  value = try(hostinger_vps.nodes["handover"].ipv6_address, "")
}

output "ssh_key_id" {
  value = hostinger_vps_ssh_key.admin.id
}

output "post_install_script_id" {
  value = hostinger_vps_post_install_script.bootstrap.id
}
