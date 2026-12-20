# Vultr 部署（多区域）

[English](./README.md) | **简体中文**

将 VoiceAgent 服务器部署到 Vultr Cloud Compute 的三个区域，每个区域都通过 Caddy 提供 HTTPS，并通过 GitHub Actions 自动 CI/CD。

## 你将获得

- **每个区域一台实例**：默认是新泽西（`ewr`）、新加坡（`sgp`）和悉尼（`syd`）
- 每台实例一个**保留 IPv4**，重建实例后地址不变
- 所有实例共用的**防火墙组**：`22`（SSH）、`80`/`443`（HTTP/HTTPS）、`3478` + `50000-60000`（WebRTC）
- **Caddy** 反向代理，自动 HTTPS（Let's Encrypt）
- **Docker Compose** 运行 Caddy 和 VoiceAgent 服务器（内置 STUN/TURN）
- **GitHub Actions** 工作流：构建一次，推送到 GHCR，然后通过 SSH 部署到每个区域

每个区域都是一台独立的服务器，有自己的主机名（`us.voice.streamcore.ai`、`ap.voice.streamcore.ai`、`au.voice.streamcore.ai`）。语音会话固定在接受其 WHIP offer 的那台机器上，所以客户端通过主机名选择区域。前面没有负载均衡器。

## 前置条件

- [Terraform](https://developer.hashicorp.com/terraform/install) >= 1.5
- 一个 Vultr 账号
- 一个可以管理 DNS 的域名（例如 `voice.streamcore.ai`）

## 第 1 步：创建 Vultr API Key

1. 在 Vultr 控制台进入 **Account > API**，启用 API。
2. 在 **Access Control** 中放行你运行 Terraform 的 IP。来自其他地址的请求会被拒绝。
3. 复制该 key。第 3 步会把它填入 `terraform.tfvars` 的 `vultr_api_key`。该文件已被 gitignore。

## 第 2 步：创建 SSH 密钥

三台实例的 `root` 和部署工作流共用一把密钥：

```bash
ssh-keygen -t ed25519 -f voiceagent-vultr -C voiceagent-deploy -N ""
```

这会生成 `voiceagent-vultr`（私钥，放到 GitHub）和 `voiceagent-vultr.pub`（公钥，放到 Terraform）。

## 第 3 步：用 Terraform 创建资源

```bash
cd server/infrastructure/vultr/instances

cp terraform.tfvars.example terraform.tfvars
# 编辑 terraform.tfvars：设置 vultr_api_key，并把 voiceagent-vultr.pub 的内容
# 粘贴到 ssh_public_key

terraform init
terraform plan
terraform apply
```

Terraform 会输出每个区域的保留 IP、主机名和 SSH 命令，以及需要创建的 DNS 记录。

要调整服务器所在的位置，修改 `regions`。键（`us`、`ap`、`au`）会成为子域名和 GitHub environment 的名字；`region` 是 Vultr 区域 ID，例如 `lhr`（伦敦）、`nrt`（东京）或 `lax`（洛杉矶）。如果某个地点需要更大的机器，可以给该区域单独设置 `plan`。

## 第 4 步：配置域名解析

按 `dns_records` 输出中的 IP，在你的 DNS 服务商处为每个区域创建一条 **A 记录**：

```
us.voice.streamcore.ai  →  A  →  <US_IP>
ap.voice.streamcore.ai  →  A  →  <AP_IP>
au.voice.streamcore.ai  →  A  →  <AU_IP>
```

这些是保留 IP，重建实例或调整规格后都不会变，所以这些记录只需要创建一次。Caddy 需要 DNS 生效后才能签发 HTTPS 证书。

Terraform 也可以代为管理这些记录，但前提是整个域名都托管在 Vultr DNS 上：Vultr 不接受把 `voice.streamcore.ai` 这样的子域名单独作为一个 zone。如果域名的 nameserver 是 `ns1.vultr.com` 和 `ns2.vultr.com`，设置 `dns_zone = "streamcore.ai"`，Terraform 就会让各区域的记录（以及通过 `apex` 可选地让 `voice.streamcore.ai` 本身）始终指向保留 IP。

## 第 5 步：检查实例

首次启动需要几分钟，cloud-init 会安装 Docker：

```bash
ssh -i voiceagent-vultr root@<US_IP>

docker --version
ufw status
```

`ufw status` 应列出 `80`、`443`、`3478` 和 `50000:60000/udp`。Vultr 的 Ubuntu 镜像默认启用 ufw 且只放行 SSH，而容器使用 host 网络，所以启动脚本会打开与防火墙组相同的端口。

## 第 6 步：准备 `config.toml`

所有区域共用一份生产环境 `config.toml`。在其中保留一行空的 `public_ip`：

```toml
[server]
port = "8080"
public_ip = ""              # 由部署工作流按区域填写
turn_secret = "changeme"    # 内置 STUN/TURN 服务器的共享密钥
```

工作流会在每台机器上把这一行替换为该区域的保留 IP；如果缺少这一行，部署会失败。只有 `public_ip` 和 `turn_secret` 都设置时，内置 TURN 服务器才会启动。

## 第 7 步：配置 GitHub Actions Secrets

**仓库级 secrets**（Settings > Secrets and variables > Actions），所有区域共用：

| Secret | 说明 |
|---|---|
| `VULTR_SSH_KEY` | `voiceagent-vultr` 私钥文件的内容 |
| `CONFIG_TOML` | 生产环境 `config.toml` 的完整内容（见第 6 步） |

**Environments**（Settings > Environments）：创建 `vultr-us`、`vultr-ap` 和 `vultr-au`，并为每个 environment 添加这两个 secret：

| Secret | 说明 |
|---|---|
| `VULTR_HOST` | 该区域的主机名（例如 `us.voice.streamcore.ai`）。也可以填保留 IP，但 IP 变化时就得同步修改这个 secret |
| `DOMAIN` | 该区域的主机名（例如 `us.voice.streamcore.ai`） |

工作流使用自动提供的 `GITHUB_TOKEN` 访问 GHCR，无需额外的 token。

## 第 8 步：部署

`.github/workflows/deploy-vultr.yml` 中的工作流在发布 GitHub release 时运行，也可以在 Actions 页面手动触发。

工作流做的事情：

1. **构建**：用 `server/Dockerfile` 构建 Docker 镜像
2. **推送**：推送到 GitHub Container Registry（`ghcr.io/<owner>/streamcore-server`）
3. **部署**：各区域并行，通过 SSH 复制 compose 文件、写入 `config.toml`、拉取新镜像
4. **启动**：运行 `docker compose up -d`（Caddy + 内置 STUN/TURN 的 VoiceAgent 服务器）
5. **健康检查**：轮询 `http://localhost:8080/health`，最长 60 秒

某个区域失败不会中断其他区域。如果在 `terraform.tfvars` 中新增或重命名了区域，需要同步修改工作流里的 `matrix.region` 列表，并创建对应的 `vultr-<key>` environment。

## 第 9 步：连接

部署完成且 DNS 生效后，每个区域都有自己的 WHIP 端点：

```
https://us.voice.streamcore.ai/whip
https://ap.voice.streamcore.ai/whip
https://au.voice.streamcore.ai/whip
```

测试其中一个：

```bash
curl https://us.voice.streamcore.ai/health
# => ok

curl https://us.voice.streamcore.ai/version
```

## 从 EC2 部署迁移

[`infrastructure/aws/ec2`](../../aws/ec2/) 中的 EC2 部署及其 `deploy-ec2.yml` 工作流保持不变。两个工作流都在 release 时运行，所以迁移流量期间 EC2 和 Vultr 上的版本一致。

要把已有的主机名（例如 `voice.streamcore.ai`）交给某个 Vultr 区域：

1. 把该区域的 `DOMAIN` secret 设为两个名字，用逗号分隔：`us.voice.streamcore.ai, voice.streamcore.ai`。
2. 把 `voice.streamcore.ai` 的 A 记录改为该区域的保留 IP。
3. 重新运行 Vultr 工作流，让 Caddy 同时为两个名字提供服务并签发证书。只有当该名字解析到这台机器后，第二张证书才能签发。

当没有任何流量指向 EC2 后，在 `infrastructure/aws/ec2` 中运行 `terraform destroy`，并删除 `deploy-ec2.yml`。

## 费用

以下为撰写时的 Vultr 标价；创建资源前请在定价页面确认你所选区域的价格。

| 资源 | 单价 | 三个区域 |
|---|---|---|
| `vc2-2c-2gb` 实例（2 vCPU，2 GB） | 约 $15/月 | 约 $45/月 |
| 保留 IPv4 | 约 $3/月 | 约 $9/月 |
| **合计** | | **约 $54/月** |

每台实例附带的月度出站流量额度在账号内共享。如果某个区域内存不够，`vc2-2c-4gb` 约 $20/月。

实例只要存在就会计费，关机状态也一样。要停止为某台实例付费，把它从 `regions` 中移除并执行 apply。

## 生产环境注意事项

- **限制 SSH**：把 `ssh_allowed_cidrs` 设为你的 IP，而不是 `0.0.0.0/0`。GitHub 托管的 runner 通过 SSH 部署且出口地址不固定，所以收紧之后需要把部署改到自托管 runner，或在部署期间临时放开。
- **区域路由**：客户端通过主机名选择区域。演示站点会自动选择：把 `NEXT_PUBLIC_REGION_HOSTS` 设为这三个主机名，浏览器会同时请求各区域的 `/health`，并连接最先响应的那个。`/health` 已允许跨域请求，你自己的客户端也可以这样做。
- **实例规格**：`vc2` 套餐使用共享 vCPU。如果高负载下音频卡顿，通过该区域的 `plan` 覆盖项把它换成独享 CPU 套餐（`voc-*` 系列 ID）。
- **备份**：机器上除了 `config.toml` 和 Caddy 的证书外没有状态，两者都会在下次部署时重新生成。备份处于关闭状态。

## 销毁

```bash
terraform destroy
```

这会删除实例、保留 IP、防火墙组和 SSH 密钥。同时请删除 DNS 服务商处的 A 记录。

## 文件结构

```
infrastructure/vultr/instances/
  main.tf                  # 实例、保留 IP、防火墙组、SSH 密钥、可选的 DNS
  variables.tf             # 输入变量
  outputs.tf               # 各区域的 IP、主机名、SSH 命令、DNS 记录
  terraform.tfvars.example # 变量示例
  Caddyfile                # Caddy 反向代理配置
  docker-compose.yml       # 运行 Caddy + VoiceAgent 服务器
  .gitignore               # 忽略 Terraform 状态和密钥
  README.md                # 英文文档
  README.zh-CN.md          # 本文件
```

工作流位于 server 仓库根目录的 `.github/workflows/deploy-vultr.yml`。
