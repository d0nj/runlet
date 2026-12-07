# Runlet Architecture

Runlet is an event-driven, zero-idle-cost GitHub Actions self-hosted runner orchestrator on AWS. It runs on three ARM64 Go Lambdas (`provided.al2023`), an SQS FIFO buffer, Instance-Locked SSM Parameter Store credentials, and ephemeral EC2 instances launched via `RunInstances`.

## System Topology

```mermaid
flowchart LR
    GH["GitHub Actions\n(workflow_job: queued / completed)"] -->|HTTPS POST + HMAC-SHA256| APIGW["API Gateway HTTP API\n(Stage Throttling)"]
    APIGW --> WH["Lambda: webhook\n(Go / ARM64, 512 MB)"]
    WH -->|"Enqueue queued / completed\n(Dedup: job-<id>-<action>)"| SQS["SQS FIFO Queue"]
    SQS -->|ESM MaxConcurrency=2| PROV["Lambda: provisioner\n(Go / ARM64, 512 MB)"]
    SQS -->|MaxReceiveCount=10| DLQ["SQS FIFO DLQ + Alarm"]
    PROV -->|1. Verify job still queued| GHAPI["GitHub REST API\n(App JWT -> Installation Token)"]
    PROV -->|2. RunInstances + ClientToken| EC2["Ephemeral EC2 Runner\n(Public Subnet, Outbound-Only SG)"]
    PROV -->|Terminate on completed| EC2
    PROV -->|3. generate-jitconfig| GHAPI
    PROV -->|"4. PutParameter SecureString\n(tag: owner-userid)"| SSM["SSM Parameter Store\n(/runlet/jit/instance-id)"]
    EC2 -->|"5. Get & Delete own param\n(ABAC: aws:userid)"| SSM
    EC2 -->|"6. ./run.sh --jitconfig -> flush logs -> poweroff"| GHAPI
    EC2 -->|"7. Flush boot & shutdown logs"| CW["CloudWatch Logs\n(/runlet/runlet-runners)"]
    SCHED["EventBridge Scheduler\n(rate 5m)"] --> REAP["Lambda: reaper\n(Go / ARM64, 256 MB)"]
    REAP -->|Terminate expired EC2| EC2
    REAP -->|"Delete stale /runlet/jit/*"| SSM
```

## Request & Lifecycle Sequence

```mermaid
sequenceDiagram
    autonumber
    participant GH as GitHub
    participant WH as Webhook Lambda
    participant SQS as SQS FIFO
    participant PR as Provisioner Lambda
    participant EC2 as Ephemeral EC2
    participant SSM as SSM Parameter Store

    GH->>WH: POST /webhook (workflow_job: queued)
    WH->>WH: Verify X-Hub-Signature-256 & match pool/dynamic label
    WH->>SQS: SendMessage (MessageGroupId = job-<id>, DedupId = job-<id>-<action>)
    WH-->>GH: 202 Accepted (<50ms)

    SQS->>PR: Deliver job record (BatchSize=1)
    PR->>EC2: DescribeInstances (dedupe + MAX_CONCURRENT_RUNNERS check)
    PR->>GH: GET /repos/{owner}/{repo}/actions/jobs/{id} (confirm queued)
    PR->>EC2: RunInstances (Launch Template, dynamic instance/spot override, ClientToken)
    PR->>GH: POST .../runners/generate-jitconfig (single-use config)
    PR->>SSM: PutParameter /runlet/jit/<id> (tag owner-userid=<roleId>:<id>)

    EC2->>EC2: runlet-agent.service (DefaultDependencies=no): parallel SquashFS+OverlayFS mount, TTL, growpart
    EC2->>SSM: GetParameter & DeleteParameter (/runlet/jit/<id>)
    EC2->>GH: runuser runner (ImageOS=ubuntu24, RUNNER_TOOL_CACHE) -> ./run.sh --jitconfig
    GH-->>EC2: Execute single job & deregister automatically
    EC2->>EC2: Native Go CloudWatch Logs flush (/runlet/runlet-runners) -> poweroff -> terminate
```

## Security Boundaries

### 4 Distinct IAM Roles

| Principal | Permissions | Guardrails & Scoping |
| :--- | :--- | :--- |
| **Webhook Lambda** | `ssm:GetParameter`, `sqs:SendMessage`, CloudWatch Logs | Scoped to exact webhook-secret parameter ARN, exact SQS queue ARN, and its own log group ARN. Zero EC2 permissions and zero GitHub App key access. |
| **Provisioner Lambda** | `sqs:*` (consume/visibility), `ssm:GetParameter` (App PEM), `ssm:PutParameter`/`AddTagsToResource`/`DeleteParameter` (`/runlet/jit/*`), `ec2:RunInstances`/`CreateTags`/`DescribeInstances`/`TerminateInstances`, `iam:PassRole`, Logs | `ec2:RunInstances` requires `aws:RequestTag/runlet:managed = "true"` on instances/volumes and restricts launch templates, subnets, and SG; `ec2:TerminateInstances` requires `ec2:ResourceTag/runlet:managed = "true"`; `iam:PassRole` is pinned to the single runner role ARN with `iam:PassedToService = ec2.amazonaws.com`. |
| **Reaper Lambda** | `ec2:DescribeInstances`, `ec2:TerminateInstances`, `ssm:GetParametersByPath`, `ssm:DeleteParameter`, Logs | `ec2:TerminateInstances` gated on `ec2:ResourceTag/runlet:managed = "true"`; SSM strictly scoped to `${jit_param_prefix}` and `${jit_param_prefix}/*`. |
| **Runner EC2 Instance Profile** | `ssm:GetParameter`, `ssm:DeleteParameter`, `logs:CreateLogStream`, `logs:PutLogEvents` | SSM scoped to `${jit_param_prefix}/*` **and** ABAC condition `aws:ResourceTag/runlet:owner-userid == "${aws:userid}"`; CloudWatch Logs scoped exclusively to `/runlet/${var.name_prefix}-runners:*`. **Zero `ec2:*` permissions**—runners cannot read sibling tokens or terminate other instances. |

### Secret Hygiene & Network Hardening
- **No secrets in EC2 User Data:** `generate-jitconfig` payloads never touch EC2 `UserData` (which is exposed via IMDS and CloudTrail). Instead, the JIT config is written to an instance-locked SSM `SecureString` parameter, read once as `root`, written to `0600 /run/runlet/jit` inside a `0700` `runner`-owned `/run/runlet` directory, and deleted from both SSM and `/run/runlet` before starting the job as the unprivileged `runner` user.
- **IMDSv2 Strict Mode:** Launch templates enforce `http_tokens = "required"` and `http_put_response_hop_limit = 1`, preventing bridge-networked Docker job containers from obtaining host IAM credentials.
- **Outbound-Only Networking:** The runner security group defines zero ingress rules.

## Key Engineering Trade-Offs

1. **`RunInstances` vs. `StartInstances` (Warm Pool):** Fresh `RunInstances` guarantees clean-room isolation (no stale workspace or credential leakage across jobs) and **$0.00/mo idle EBS cost**, trading short cold-boot latency on the fast-boot pre-baked Ubuntu 24.04 Minimal AMI (or ~90s on stock Ubuntu 24.04 LTS).
2. **Fast-Boot Dual-Arch Packer AMIs + Stock Ubuntu 24.04 LTS Fallback:** `packer/runner.pkr.hcl` builds both `x86_64` (`t3.medium` default) and `arm64` (`c7g.medium` default) 30 GB AMIs on **Ubuntu 24.04 Minimal** (`ubuntu-noble-24.04-*-minimal-*`), baking in `/usr/local/bin/runlet-agent` (built via `make agent`) enabled as `runlet-agent.service` with `DefaultDependencies=no` for early boot alongside official Docker CE (`docker-ce`, `docker-buildx-plugin`, `docker-compose-plugin`), `gh`, `build-essential`, `python3`, `cloud-guest-utils` (`growpart`), `aws` CLI v2, `squashfs-tools`, `lz4`, passwordless `sudo`, `/opt/hostedtoolcache`, and `/etc/environment` (`ImageOS=ubuntu24`, `ImageVersion=24.04`, `RUNNER_TOOL_CACHE=/opt/hostedtoolcache`). To minimize snapshot I/O and boot latency, `actions/runner` is packed into `/opt/actions-runner.sqfs` (`lz4` SquashFS) and `/opt/actions-runner` is emptied; at boot `runlet-agent` performs parallel pre-hydration, mounts `/opt/actions-runner.sqfs` with an ext4-backed OverlayFS writable layer, and concurrently arms TTL + expands the root volume. The AMI also disables `cloud-init` (`cloud-init.disabled`), configures direct `systemd-networkd` DHCPv4 (`/etc/netplan/99-runlet-dhcp.yaml`), sets static hostname `runlet-runner`, configures `/etc/default/grub.d/99-runlet-fastboot.cfg` (`GRUB_TIMEOUT=0`, `GRUB_RECORDFAIL_TIMEOUT=0`), shrinks initramfs (`MODULES=dep`, `COMPRESS=lz4` with `nvme`, `nvme_core`, `ena`, `ext4` pinned), purges boot bloat (`snapd`, `unattended-upgrades`, `intel-microcode`, `amd64-microcode`, etc.), and enables `docker.socket` for on-demand Docker activation (`docker.service` and `containerd.service` disabled until first use). On the control plane, `webhook` and `provisioner` Lambdas run at `512 MB` (`reaper` at `256 MB`) for higher Go vCPU allocation and lower cold-start/SDK latency. When `/usr/local/bin/runlet-agent` is present, `scripts/runner-bootstrap.sh` exits immediately (`exit 0`); on vanilla Ubuntu 24.04 LTS, it falls back to a SHA-256-verified install and `configure_runner_env` so the stack deploys immediately without running Packer first.
3. **Drop-In Pools & Dynamic Label Overrides with Cost Guardrail:** Default pools provide 1-line `runs-on: ubuntu-latest` -> `runs-on: runlet-ubuntu-24.04` (`x86_64`) plus `runlet-ubuntu-24.04-arm64` (`arm64`). Workflows can also request dynamic overrides (`runs-on: [runlet, arch=x64, instance=c7i.large, spot=true]`) bounded by `allowed_instance_types` (`RUNLET_ALLOWED_INSTANCE_TYPES`). Launch templates omit static `credit_specification` so ephemeral `t3`/`t4g` instances keep AWS burst credits by default (`t_standard_credits = false`, `RUNLET_T_STANDARD_CREDITS=false`), while opt-in `t_standard_credits = true` applies `CreditSpecification = "standard"` per launch only on burstable `t*` instances without triggering EC2 `InvalidParameterCombination` on `c7i`/`c7g` overrides.
4. **`generate-jitconfig` vs. Registration Tokens:** Eliminates 60-minute reusable registration tokens and enforces `--ephemeral` behavior and runner labels server-side on GitHub.
5. **3-Layer Idempotency & Bounded Concurrency:**
   - GitHub enforces a 10s webhook timeout with no auto-retries, so `webhook` immediately validates HMAC-SHA256 and returns `202` after enqueuing to SQS FIFO.
   - Duplicates are prevented via SQS FIFO `MessageDeduplicationId = job-<id>-<action>` (`job-<id>-queued` / `job-<id>-completed`, with `MessageGroupId = job-<id>`), Provisioner's `DescribeInstances` active-job check, and EC2 `ClientToken` per launch attempt.
   - Concurrency is capped via `RUNLET_MAX_CONCURRENT_RUNNERS` with `ChangeMessageVisibility` backoff and `ReportBatchItemFailures`. `provisioner_reserved_concurrency` defaults to `-1` (unreserved) for AWS Free Tier accounts with a 5-concurrency limit and can be set `>= provisioner_esm_max_concurrency` on higher-quota accounts to prevent SQS ESM polling throttles from prematurely driving healthy jobs into the DLQ. With `ESM MaximumConcurrency = 2`, simultaneous burst invocations can overshoot `MAX_CONCURRENT_RUNNERS` by at most 1 instance without needing a DynamoDB lock table.
6. **4-Layer Termination Guarantee & Native CloudWatch Log Flushing:**
   - On fast-boot AMIs, `runlet-agent` uses native Go CloudWatch Logs calls to flush boot and shutdown logs (`/runlet/runlet-runners`, stream `<instance-id>`) before invoking `/usr/sbin/poweroff`; on vanilla stock AMIs, `scripts/runner-bootstrap.sh` (`trap shutdown_now EXIT INT TERM`) deletes `/run/runlet`, flushes the last 200 lines of `/var/log/runlet-bootstrap.log`, and invokes `/usr/sbin/poweroff`. Both pair with Launch Template `instance_initiated_shutdown_behavior = "terminate"`.
   - `webhook` accepts `workflow_job: queued` and `workflow_job: completed` and enqueues both into SQS FIFO with `MessageGroupId = job-<id>` for strict per-job ordering; `provisioner` consumes both and handles `completed` (`terminateCompleted`) by terminating matching active `runlet:managed=true` EC2 instances and best-effort deleting `/runlet/jit/<id>` when a queued or running job is cancelled early.
   - `systemd-run --on-active=${ttl}m /usr/sbin/poweroff` arms an OS-level hard timer at boot.
   - `reaper` Lambda sweeps every 5 minutes via EventBridge Scheduler to terminate any `runlet:managed=true` instance past `runlet:expires-at` or `HardTTL`, and deletes unconsumed `/runlet/jit/*` parameters.
7. **Public Subnets vs. NAT Gateway:** GitHub Actions control planes require IPv4 connectivity. Launching ephemeral runners in public subnets with outbound-only security groups avoids a ~$32.40/mo idle NAT Gateway while charging ~$0.0008 per 10-minute job for an ephemeral IPv4 address.

## Idle & Runtime Cost Breakdown (`us-east-1` estimates)

| Component | Idle Cost / Month | Active Job Cost (10 min `c7g.medium` On-Demand) |
| :--- | :--- | :--- |
| API Gateway HTTP API, 3 Lambdas, SQS FIFO, EventBridge Scheduler | $0.00 (Free Tier / pay-per-request) | < $0.0001 |
| SSM Parameter Store Standard (`create_kms_key = false`) | $0.00 | $0.00 |
| EC2 `c7g.medium` + 30 GB `gp3` + Ephemeral Public IPv4 | $0.00 | ~$0.007 |
| Optional Pre-baked Packer AMI Snapshot (30 GB) | ~$1.50 per arch (optional) | — |
