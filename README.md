# Runlet

**Runlet** is an open-source, event-driven self-hosted GitHub Actions runner orchestrator on AWS built in **Go** (`provided.al2023`, ARM64) and **Terraform**.

When a GitHub Actions workflow job queues with a matching runner label (such as `runlet-ubuntu-24.04`, `runlet-ubuntu-24.04-arm64`, or dynamic `[runlet, ...]`), Runlet wakes up via webhook, authenticates as a GitHub App, mints a single-use Just-in-Time (`generate-jitconfig`) configuration, provisions an ephemeral EC2 instance, ships runner bootstrap logs to CloudWatch (`/runlet/runlet-runners`), runs the single job, and terminates the instance immediately upon exit (or upon `workflow_job: completed` if cancelled early)—with **$0 idle compute cost**.

See [ARCHITECTURE.md](ARCHITECTURE.md) for sequence diagrams, IAM boundaries, and engineering trade-offs.

## Prerequisites

- **Go** `1.26+` (for local tests and building `provided.al2023` ARM64 Lambda zips)
- **Terraform** `1.6+`
- **AWS CLI v2** configured with target account permissions
- **Packer** `1.11+` *(optional, for pre-baked fast-boot AMIs; stock Ubuntu 24.04 LTS works out of the box)*

## 1. Create a GitHub App

1. In GitHub Settings -> **Developer settings** -> **GitHub Apps** -> **New GitHub App**:
   - **Webhook URL:** temporarily use a placeholder (you will update it with Terraform's `webhook_url` output).
   - **Webhook secret:** generate a strong random secret (`openssl rand -hex 32`).
   - **Repository permissions:**
     - `Actions`: **Read-only**
     - `Administration`: **Read & write** (required for repository `generate-jitconfig` and runner deletion rollback)
   - *(If using `runner_scope = "org"`, grant Organization permission `Self-hosted runners: Read & write` instead.)*
   - **Subscribe to events:** check **Workflow job**.
2. Generate and download the App's **Private key** (`.pem`), note the **App ID**, and install the App onto your target repository or organization.

## 2. Store Secrets in AWS SSM Parameter Store

Populate the two `SecureString` parameters before running `terraform apply`:

```bash
aws ssm put-parameter \
  --name "/runlet/github/webhook-secret" \
  --type "SecureString" \
  --value "YOUR_WEBHOOK_SECRET"

aws ssm put-parameter \
  --name "/runlet/github/app-private-key" \
  --type "SecureString" \
  --value "$(cat path/to/github-app.private-key.pem)"
```

## 3. Build Lambda Artifacts & Deploy Infrastructure

```bash
make test
make package

cd infra/envs/prod
cp terraform.tfvars.example terraform.tfvars
# Edit terraform.tfvars and set github_app_id (and optional pools / spot / region)

terraform init
terraform apply
```

> **Note:** By default (`t_standard_credits = false`), ephemeral `t3`/`t4g` runners use AWS burst credits (`unlimited` default) for short jobs. Set `t_standard_credits = true` in `terraform.tfvars` (passed as `RUNLET_T_STANDARD_CREDITS`) to opt into `CreditSpecification = "standard"` for `t*` instances (for example, to avoid surplus credit charges on long CPU-bound jobs). On AWS Free Tier accounts where `c7g.medium` is restricted, you can also override `pools["runlet-ubuntu-24.04-arm64"].instance_type` to `t4g.small`.

Copy the `webhook_url` output from Terraform into your GitHub App's **Webhook URL** setting.

## 4. Drop-In Usage & Dynamic Runner Labels

Runlet ships two default Ubuntu 24.04 LTS pools with GitHub-hosted drop-in compatibility (`ImageOS=ubuntu24`, `ImageVersion=24.04`, `RUNNER_TOOL_CACHE=/opt/hostedtoolcache`, passwordless `sudo`, official Docker CE + Buildx + Compose, `gh`, `build-essential`, `python3`, and 30 GB `gp3` root volumes):

| Pool Label | Architecture | Default Instance Type | Usage |
| :--- | :--- | :--- | :--- |
| `runlet-ubuntu-24.04` | `x86_64` | `t3.medium` | 1-line drop-in replacement for `runs-on: ubuntu-latest` |
| `runlet-ubuntu-24.04-arm64` | `arm64` | `c7g.medium` | ARM64 Graviton builds |

### 1-Line Drop-In Migration

Replace `runs-on: ubuntu-latest` with `runs-on: runlet-ubuntu-24.04`:

```yaml
jobs:
  build:
    runs-on: runlet-ubuntu-24.04
```

### Dynamic Labels & Cost Guardrail (`allowed_instance_types`)

To override architecture, instance type, or Spot capacity per job without creating extra pools, pass key-value labels alongside `runlet`:

```yaml
jobs:
  heavy-build:
    runs-on: [runlet, arch=x64, instance=c7i.large, spot=true]
```

Requested `instance=<type>` overrides are checked against `allowed_instance_types` (configured in `infra/envs/prod/variables.tf` / `terraform.tfvars` and passed to the provisioner via `RUNLET_ALLOWED_INSTANCE_TYPES`) as a cost guardrail so workflows cannot launch arbitrary expensive instance families.

## 5. Optional: Bake Fast-Boot AMIs with Packer

Without custom AMIs, `scripts/runner-bootstrap.sh` automatically installs AWS CLI v2, official Docker CE (`docker-ce`, `docker-buildx-plugin`, `docker-compose-plugin`), `gh`, build tools, Python 3, passwordless `sudo`, `/opt/hostedtoolcache`, and SHA-256-verified `actions/runner` on stock Ubuntu 24.04 LTS (~90s boot).

For fast-boot dual-arch AMIs (`x86_64` and `arm64`), `packer/runner.pkr.hcl` starts from **Ubuntu 24.04 Minimal**, packs `actions/runner` into an `lz4` SquashFS archive (`/opt/actions-runner.sqfs`), bakes in `/usr/local/bin/runlet-agent` (`runlet-agent.service` with `DefaultDependencies=no`, parallel pre-hydration, ext4-backed OverlayFS mount, and native Go CloudWatch Logs boot/shutdown flushing), disables `cloud-init`, configures direct `systemd-networkd` DHCPv4, sets `/etc/default/grub.d/99-runlet-fastboot.cfg` (`GRUB_TIMEOUT=0`, `GRUB_RECORDFAIL_TIMEOUT=0`), shrinks initramfs (`MODULES=dep`, `COMPRESS=lz4`), purges boot bloat (`snapd`, `unattended-upgrades`, `intel-microcode`, `amd64-microcode`, etc.), and enables `docker.socket` for on-demand Docker activation. On the control plane, `webhook` and `provisioner` Lambdas run with `512 MB` memory (`reaper` at `256 MB`). Build `runlet-agent` first with `make agent`, then build AMIs for both architectures:

```bash
make agent
packer init packer/runner.pkr.hcl
packer build -var "arch=x86_64" -var "aws_region=us-east-1" packer/runner.pkr.hcl
packer build -var "arch=arm64" -var "aws_region=us-east-1" packer/runner.pkr.hcl
```

You can also pass `-var "agent_binary=/path/to/runlet-agent"` to override the default `dist/runlet-agent-{amd64,arm64}` path. Set the resulting AMI IDs in `pools["runlet-ubuntu-24.04"].ami_id` and `pools["runlet-ubuntu-24.04-arm64"].ami_id` inside `infra/envs/prod/terraform.tfvars` and re-run `terraform apply`.

## 6. Verify End-to-End

1. Trigger `.github/workflows/demo-runlet.yml` via **Actions -> Demo Runlet Ephemeral Runner -> Run workflow**.
2. Confirm the matrix runs on both `runlet-ubuntu-24.04` (`x86_64`) and `runlet-ubuntu-24.04-arm64` (`aarch64`) as `runner` with passwordless `sudo`, `ImageOS=ubuntu24`, `RUNNER_TOOL_CACHE=/opt/hostedtoolcache`, Docker (`docker info` via socket activation, Buildx, Compose), `gh`, `python3`, and no `/run/runlet/jit` file present.
3. Verify in the EC2 console (or via `aws ec2 describe-instances --filters Name=tag:runlet:managed,Values=true`) that the instance transitions to `terminated` immediately after the job completes (or after cancelling a job via `workflow_job: completed` early cleanup).
4. Inspect runner bootstrap logs in CloudWatch Logs under `/runlet/runlet-runners` (log stream `<instance-id>`).

## 7. Teardown

```bash
cd infra/envs/prod
terraform destroy
```

Delete `/runlet/github/webhook-secret` and `/runlet/github/app-private-key` from SSM Parameter Store if no longer needed.
