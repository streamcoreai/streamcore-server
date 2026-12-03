# Vultr Deployment (Multi-Region)

**English** | [简体中文](./README.zh-CN.md)

Deploy the VoiceAgent server to Vultr Cloud Compute in three regions, each with HTTPS via Caddy and automatic CI/CD via GitHub Actions.

## What You Get

- **One instance per region**: New Jersey (`ewr`), Singapore (`sgp`) and Sydney (`syd`) by default
- **Reserved IPv4** per instance, so the address survives a rebuild
- **DNS records** on Vultr DNS that follow those IPs
- **Firewall group** shared by all instances: `22` (SSH), `80`/`443` (HTTP/HTTPS), `3478` + `50000-60000` (WebRTC)
- **Caddy** reverse proxy with automatic HTTPS (Let's Encrypt)
- **Docker Compose** running Caddy and the VoiceAgent server (with built-in STUN/TURN)
- **GitHub Actions** workflow that builds once, pushes to GHCR, and deploys to every region via SSH

Each region is an independent server with its own hostname (`us.voice.streamcore.ai`, `ap.voice.streamcore.ai`, `au.voice.streamcore.ai`). A voice session lives on the box that accepted its WHIP offer, so clients pick a region by hostname. There is no load balancer in front.

## Prerequisites

- [Terraform](https://developer.hashicorp.com/terraform/install) >= 1.5
- A Vultr account
- A domain name with DNS access (e.g., `voice.streamcore.ai`)

## Step 1: Create a Vultr API Key

1. In the Vultr customer portal go to **Account > API** and enable the API.
2. Under **Access Control**, allow the IP you will run Terraform from. The key is rejected from any other address.
3. Copy the key. It goes into `terraform.tfvars` as `vultr_api_key` in Step 3. That file is gitignored.

## Step 2: Create an SSH Key

One key is used for `root` on all three instances and by the deploy workflow:

```bash
ssh-keygen -t ed25519 -f voiceagent-vultr -C voiceagent-deploy -N ""
```

This writes `voiceagent-vultr` (private, goes into GitHub) and `voiceagent-vultr.pub` (public, goes into Terraform).

## Step 3: Provision with Terraform

```bash
cd server/infrastructure/vultr/instances

cp terraform.tfvars.example terraform.tfvars
# Edit terraform.tfvars: set vultr_api_key, and paste the contents of
# voiceagent-vultr.pub into ssh_public_key

terraform init
terraform plan
terraform apply
```

Terraform prints each region's reserved IP, hostname and SSH command, plus the DNS records to create.

To change where the servers run, edit `regions`. The key (`us`, `ap`, `au`) becomes the subdomain and the name of the GitHub environment; `region` is a Vultr region ID such as `lhr` (London), `nrt` (Tokyo) or `lax` (Los Angeles). A region can carry its own `plan` if one location needs a bigger box.

## Step 4: Delegate the Domain to Vultr DNS

Terraform hosts `voice.streamcore.ai` as a zone on Vultr DNS and keeps one A record per region pointed at its reserved IP. If an IP ever changes, the next `terraform apply` updates the record.

Vultr only answers for the zone once the parent domain hands it over. This is a one-time change at whoever hosts DNS for `streamcore.ai`:

1. If `voice.streamcore.ai` itself is in use today, set `apex` in `terraform.tfvars` to its current IP and apply. Delegating moves that name to Vultr too, so the record has to exist there first.
2. Check Vultr is serving the records:

   ```bash
   dig +short us.voice.streamcore.ai @ns1.vultr.com
   dig +short ap.voice.streamcore.ai @ns1.vultr.com
   dig +short au.voice.streamcore.ai @ns1.vultr.com
   dig +short voice.streamcore.ai @ns1.vultr.com
   ```

3. At the parent zone, delete the existing `voice` A record and add two NS records in its place:

   ```
   voice  →  NS  →  ns1.vultr.com
   voice  →  NS  →  ns2.vultr.com
   ```

Caddy needs DNS to resolve before it can provision the HTTPS certificate.

To keep DNS where it is, set `manage_dns = false` and create the A records from the `dns_records` output by hand.

## Step 5: Verify the Instances

First boot takes a couple of minutes while cloud-init installs Docker:

```bash
ssh -i voiceagent-vultr root@<US_IP>

docker --version
ufw status
```

`ufw status` should list `80`, `443`, `3478` and `50000:60000/udp`. Vultr's Ubuntu image ships with ufw allowing only SSH, and the containers use host networking, so the bootstrap script opens the same ports as the firewall group.

## Step 6: Prepare `config.toml`

All regions share one production `config.toml`. Keep an empty `public_ip` line in it:

```toml
[server]
port = "8080"
public_ip = ""              # Filled in per region by the deploy workflow
turn_secret = "changeme"    # Shared secret for the built-in STUN/TURN server
```

The workflow replaces that line with the region's reserved IP on each box, and fails the deploy if the line is missing. The built-in TURN server only starts when both `public_ip` and `turn_secret` are set.

## Step 7: Set Up GitHub Actions Secrets

**Repository secrets** (Settings > Secrets and variables > Actions), shared by all regions:

| Secret | Description |
|---|---|
| `VULTR_SSH_KEY` | Contents of the `voiceagent-vultr` private key file |
| `CONFIG_TOML` | Full contents of your production `config.toml` (see Step 6) |

**Environments** (Settings > Environments): create `vultr-us`, `vultr-ap` and `vultr-au`, and give each one these two secrets:

| Secret | Description |
|---|---|
| `VULTR_HOST` | That region's hostname (e.g., `us.voice.streamcore.ai`). The reserved IP also works, but then the secret has to change whenever the IP does |
| `DOMAIN` | That region's hostname (e.g., `us.voice.streamcore.ai`) |

The workflow uses `GITHUB_TOKEN` (automatic) for GHCR, so no extra token is needed.

## Step 8: Deploy

The workflow at `.github/workflows/deploy-vultr.yml` runs when a GitHub release is published. You can also trigger it manually from the Actions tab.

What the workflow does:

1. **Build**: builds the Docker image from `server/Dockerfile`
2. **Push**: pushes to GitHub Container Registry (`ghcr.io/<owner>/streamcore-server`)
3. **Deploy**: for each region in parallel, copies the compose files over SSH, writes `config.toml`, pulls the new image
4. **Start**: runs `docker compose up -d` (Caddy + VoiceAgent server with built-in STUN/TURN)
5. **Health check**: polls `http://localhost:8080/health` for up to 60 s

A region that fails does not stop the others. If you add or rename a region in `terraform.tfvars`, update the `matrix.region` list in the workflow and create the matching `vultr-<key>` environment.

## Step 9: Connect

Once deployed and DNS has propagated, each region has its own WHIP endpoint:

```
https://us.voice.streamcore.ai/whip
https://ap.voice.streamcore.ai/whip
https://au.voice.streamcore.ai/whip
```

Test one:

```bash
curl https://us.voice.streamcore.ai/health
# => ok

curl https://us.voice.streamcore.ai/version
```

## Migrating from the EC2 Deployment

The EC2 setup in [`infrastructure/aws/ec2`](../../aws/ec2/) and its `deploy-ec2.yml` workflow are untouched. Both workflows run on a release, so the EC2 box and the Vultr boxes stay on the same version while you move traffic.

To hand an existing hostname such as `voice.streamcore.ai` to one of the Vultr regions:

1. Set that region's `DOMAIN` secret to both names, comma-separated: `us.voice.streamcore.ai, voice.streamcore.ai`.
2. Set `apex = "us"` in `terraform.tfvars` and apply. The name now points at that region.
3. Re-run the Vultr workflow so Caddy serves and certifies both names. It can only get the second certificate once the name resolves to the box.

Once nothing points at EC2 any more, run `terraform destroy` in `infrastructure/aws/ec2` and delete `deploy-ec2.yml`.

## Cost

Vultr list prices at the time of writing; check the pricing page for your regions before applying.

| Resource | Each | Three regions |
|---|---|---|
| `vc2-2c-2gb` instance (2 vCPU, 2 GB) | ~$15/month | ~$45/month |
| Reserved IPv4 | ~$3/month | ~$9/month |
| **Total** | | **~$54/month** |

Each instance includes a monthly outbound transfer allowance that is pooled across the account. If a region runs short of memory, `vc2-2c-4gb` is ~$20/month.

Instances are billed while they exist, including when stopped. To stop paying for one, remove it from `regions` and apply.

## Production Considerations

- **Restrict SSH**: set `ssh_allowed_cidrs` to your IP instead of `0.0.0.0/0`. GitHub-hosted runners deploy over SSH from changing addresses, so locking this down also means moving the deploy to a self-hosted runner or opening the range for the deploy window.
- **Region routing**: clients choose a region by hostname. The demo site picks one automatically: set `NEXT_PUBLIC_REGION_HOSTS` to the three hostnames and the browser races `/health` on each, then connects to the first to answer. `/health` already allows cross-origin requests, so your own client can do the same.
- **Instance size**: `vc2` plans use shared vCPUs. If audio stutters under load, move the busy region to a dedicated-CPU plan (the `voc-*` IDs) through its `plan` override.
- **Backups**: the boxes hold no state beyond `config.toml` and Caddy's certificates, both of which the next deploy recreates. Backups are off.

## Tear Down

```bash
terraform destroy
```

This removes the instances, reserved IPs, firewall group, SSH key and the DNS zone. Remove the NS records at the parent zone as well.

## File Structure

```
infrastructure/vultr/instances/
  main.tf                  # Instances, reserved IPs, firewall group, SSH key, DNS
  variables.tf             # Input variables
  outputs.tf               # Per-region IP, hostname, SSH command, DNS records
  terraform.tfvars.example # Example variable values
  Caddyfile                # Caddy reverse proxy config
  docker-compose.yml       # Runs Caddy + VoiceAgent server
  .gitignore               # Ignore Terraform state and secrets
  README.md                # This file
  README.zh-CN.md          # Chinese translation
```

The workflow lives at `.github/workflows/deploy-vultr.yml` in the server repo root.
