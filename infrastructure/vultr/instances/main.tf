# ──────────────────────────────────────────────────────────────────────────────
# VoiceAgent Server — Vultr multi-region deployment
# ──────────────────────────────────────────────────────────────────────────────
# One Cloud Compute instance per entry in var.regions, each running the
# VoiceAgent server via Docker behind Caddy. WebRTC requires UDP ports 3478
# (built-in STUN/TURN) + 50000-60000 (ICE mux + TURN relay) in addition to
# HTTP/HTTPS.
#
# Sessions are pinned to the box that accepted the WHIP offer, so the regions
# are independent servers with their own hostname. Nothing is shared between
# them except the firewall group and the SSH key.
# ──────────────────────────────────────────────────────────────────────────────

terraform {
  required_version = ">= 1.5"

  required_providers {
    vultr = {
      source  = "vultr/vultr"
      version = "~> 2.0"
    }
  }
}

provider "vultr" {
  api_key = var.vultr_api_key
}

# ── Data sources ─────────────────────────────────────────────────────────────

data "vultr_os" "ubuntu" {
  filter {
    name   = "name"
    values = ["Ubuntu 24.04 LTS x64"]
  }
}

# ── SSH key ──────────────────────────────────────────────────────────────────

resource "vultr_ssh_key" "voiceagent" {
  name    = "voiceagent-server"
  ssh_key = trimspace(var.ssh_public_key)
}

# ── Firewall group (account-wide, shared by every region) ────────────────────

resource "vultr_firewall_group" "voiceagent" {
  description = "voiceagent-server"
}

resource "vultr_firewall_rule" "ssh" {
  for_each = toset(var.ssh_allowed_cidrs)

  firewall_group_id = vultr_firewall_group.voiceagent.id
  protocol          = "tcp"
  ip_type           = "v4"
  subnet            = split("/", each.value)[0]
  subnet_size       = tonumber(split("/", each.value)[1])
  port              = "22"
  notes             = "SSH"
}

locals {
  public_ports = {
    http       = { protocol = "tcp", port = "80", notes = "HTTP (Caddy redirect to HTTPS)" }
    https      = { protocol = "tcp", port = "443", notes = "HTTPS (Caddy reverse proxy)" }
    turn_udp   = { protocol = "udp", port = "3478", notes = "STUN/TURN UDP" }
    turn_tcp   = { protocol = "tcp", port = "3478", notes = "STUN/TURN TCP" }
    webrtc_udp = { protocol = "udp", port = "50000:60000", notes = "WebRTC media ports" }
  }
}

resource "vultr_firewall_rule" "public" {
  for_each = local.public_ports

  firewall_group_id = vultr_firewall_group.voiceagent.id
  protocol          = each.value.protocol
  ip_type           = "v4"
  subnet            = "0.0.0.0"
  subnet_size       = 0
  port              = each.value.port
  notes             = each.value.notes
}

# ── Reserved IPs (so the address survives an instance rebuild) ───────────────

resource "vultr_reserved_ip" "voiceagent" {
  for_each = var.regions

  label   = "voiceagent-${each.key}"
  region  = each.value.region
  ip_type = "v4"
}

# ── Instances ────────────────────────────────────────────────────────────────

resource "vultr_instance" "voiceagent" {
  for_each = var.regions

  region   = each.value.region
  plan     = coalesce(each.value.plan, var.plan)
  os_id    = data.vultr_os.ubuntu.id
  label    = "voiceagent-${each.key}"
  hostname = "voiceagent-${each.key}"
  tags     = ["voiceagent", each.key]

  ssh_key_ids       = [vultr_ssh_key.voiceagent.id]
  firewall_group_id = vultr_firewall_group.voiceagent.id
  reserved_ip_id    = vultr_reserved_ip.voiceagent[each.key].id

  backups = "disabled"

  user_data = <<-EOF
    #!/bin/bash
    set -euo pipefail

    # Vultr's Ubuntu image boots with ufw on and only 22 open. The containers
    # use host networking, so ufw applies to them and has to mirror the
    # firewall group.
    if command -v ufw >/dev/null; then
      ufw allow 80/tcp
      ufw allow 443/tcp
      ufw allow 3478/tcp
      ufw allow 3478/udp
      ufw allow 50000:60000/udp
    fi

    # Docker Engine + Compose plugin
    curl -fsSL https://get.docker.com | sh
    systemctl enable --now docker

    mkdir -p /opt/voiceagent
  EOF

  # user_data and the SSH key are only applied at first boot, and an OS change
  # reinstalls the disk. Ignoring them keeps an edit here from planning a
  # change that either does nothing on the box or wipes /opt/voiceagent. To
  # re-run the bootstrap on purpose, taint the instance and redeploy.
  lifecycle {
    ignore_changes = [user_data, ssh_key_ids, os_id]
  }
}

# ── DNS ──────────────────────────────────────────────────────────────────────
# var.domain is hosted as its own zone on Vultr DNS. It only takes effect once
# the parent zone delegates it with NS records for ns1.vultr.com and
# ns2.vultr.com; until then these records exist but nothing resolves them.

locals {
  # apex is a region key, a literal IP, or empty for no record.
  apex_ip = var.apex == "" ? "" : try(vultr_reserved_ip.voiceagent[var.apex].subnet, var.apex)
}

resource "vultr_dns_domain" "voiceagent" {
  count = var.manage_dns ? 1 : 0

  domain = var.domain
}

resource "vultr_dns_record" "region" {
  for_each = var.manage_dns ? var.regions : {}

  domain = vultr_dns_domain.voiceagent[0].id
  name   = each.key
  type   = "A"
  data   = vultr_reserved_ip.voiceagent[each.key].subnet
  ttl    = 300
}

resource "vultr_dns_record" "apex" {
  count = var.manage_dns && var.apex != "" ? 1 : 0

  domain = vultr_dns_domain.voiceagent[0].id
  name   = ""
  type   = "A"
  data   = local.apex_ip
  ttl    = 300
}
