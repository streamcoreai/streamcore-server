variable "vultr_api_key" {
  description = "Vultr API key"
  type        = string
  sensitive   = true
}

variable "regions" {
  description = "One server per entry. The key is the short name used in labels, hostnames (<key>.<domain>) and the deploy workflow matrix; region is a Vultr region ID. plan overrides var.plan for that region."
  type = map(object({
    region = string
    plan   = optional(string)
  }))
  default = {
    us = { region = "ewr" } # New Jersey
    ap = { region = "sgp" } # Singapore
    au = { region = "syd" } # Sydney
  }
}

variable "plan" {
  description = "Vultr plan ID used by every region that does not set its own (list them with `vultr-cli plans list`)"
  type        = string
  default     = "vc2-2c-2gb"
}

variable "ssh_public_key" {
  description = "Public half of the SSH key used for root login and by the deploy workflow"
  type        = string
}

variable "ssh_allowed_cidrs" {
  description = "IPv4 CIDR blocks allowed to SSH into the instances"
  type        = list(string)
  default     = ["0.0.0.0/0"]
}

variable "domain" {
  description = "Parent domain; each server is served at <region key>.<domain>"
  type        = string
  default     = "voice.streamcore.ai"
}

variable "manage_dns" {
  description = "Host var.domain as a zone on Vultr DNS and keep one A record per region pointed at its reserved IP"
  type        = bool
  default     = true
}

variable "apex" {
  description = "Where var.domain itself points: a region key (e.g. \"us\"), a literal IPv4 address, or empty for no record. Delegating the zone moves this name to Vultr DNS too, so set it before delegating if the name is in use."
  type        = string
  default     = ""
}
