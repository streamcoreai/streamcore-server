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

output "dns_delegation" {
  description = "Add these NS records for var.domain at the parent zone's DNS host so Vultr DNS answers for it"
  value       = var.manage_dns ? ["NS record: ${var.domain} -> ns1.vultr.com", "NS record: ${var.domain} -> ns2.vultr.com"] : []
}

output "dns_records" {
  description = "A records per region. Managed here when manage_dns is on; otherwise create them by hand before the first deploy"
  value = [
    for key, ip in vultr_reserved_ip.voiceagent : "A record: ${key}.${var.domain} -> ${ip.subnet}"
  ]
}
