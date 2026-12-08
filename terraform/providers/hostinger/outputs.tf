output "node_ids" {
  value = { for k, v in hostinger_vps.nodes : k => v.id }
}

output "hub_ipv4" {
  value = try(hostinger_vps.nodes["hub"].ipv4_address, "")
}

output "hub_ipv6" {
  value = try(hostinger_vps.nodes["hub"].ipv6_address, "")
}

output "spoke_ipv4" {
  value = try(hostinger_vps.nodes["spoke"].ipv4_address, "")
}

output "spoke_ipv6" {
  value = try(hostinger_vps.nodes["spoke"].ipv6_address, "")
}

output "ssh_key_id" {
  value = hostinger_vps_ssh_key.admin.id
}

output "post_install_script_id" {
  value = hostinger_vps_post_install_script.bootstrap.id
}
