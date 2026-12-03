output "servers" {
  description = "Per-region instance ID, reserved IP, hostname and SSH command"
  value = {
    for key, instance in vultr_instance.voiceagent : key => {
      instance_id = instance.id
      region      = instance.region
      plan        = instance.plan
      public_ip   = vultr_reserved_ip.voiceagent[key].subnet
      domain      = "${key}.${var.domain}"
      whip_url    = "https://${key}.${var.domain}/whip"
      ssh_command = "ssh root@${vultr_reserved_ip.voiceagent[key].subnet}"
    }
  }
}

output "dns_records" {
  description = "A records per region. Managed here when dns_zone is set; otherwise create them at your DNS host before the first deploy"
  value = [
    for key, ip in vultr_reserved_ip.voiceagent : "A record: ${key}.${var.domain} -> ${ip.subnet}"
  ]
}
