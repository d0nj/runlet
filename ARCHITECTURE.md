# Runlet Architecture

Runlet is an event-driven, zero-idle-cost GitHub Actions self-hosted runner orchestrator on AWS. It runs on three ARM64 Go Lambdas (`provided.al2023`), an SQS FIFO buffer, Instance-Locked SSM Parameter Store credentials, and ephemeral EC2 instances launched via `RunInstances`.

## System Topology

```mermaid
flowchart LR
    GH["GitHub Actions\n(workflow_job: queued)"] -->|HTTPS POST + HMAC-SHA256| APIGW["API Gateway HTTP API\n(Stage Throttling)"]
    APIGW --> WH["Lambda: webhook\n(Go / ARM64)"]
    WH -->|"Enqueue (Dedup: job-ID)"| SQS["SQS FIFO Queue"]
    SQS -->|ESM MaxConcurrency=2| PROV["Lambda: provisioner\n(Go / ARM64)"]
    SQS -->|MaxReceiveCount=10| DLQ["SQS FIFO DLQ + Alarm"]
    PROV -->|1. Verify job still queued| GHAPI["GitHub REST API\n(App JWT -> Installation Token)"]
    PROV -->|2. RunInstances + ClientToken| EC2["Ephemeral EC2 Runner\n(Public Subnet, Outbound-Only SG)"]
    PROV -->|3. generate-jitconfig| GHAPI
    PROV -->|4. PutParameter SecureString\n(tag: owner-userid)| SSM["SSM Parameter Store\n(/runlet/jit/instance-id)"]
    EC2 -->|"5. Get & Delete own param\n(ABAC: aws:userid)"| SSM
    EC2 -->|"6. ./run.sh --jitconfig -> poweroff"| GHAPI
    SCHED["EventBridge Scheduler\n(rate 5m)"] --> REAP["Lambda: reaper\n(Go / ARM64)"]
    REAP -->|Terminate expired EC2| EC2
    REAP -->|Delete stale /runlet/jit/*| SSM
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
    WH->>WH: Verify X-Hub-Signature-256 & match pool label
    WH->>SQS: SendMessage (MessageGroupId & DedupId = job-<id>)
    WH-->>GH: 202 Accepted (<50ms)

    SQS->>PR: Deliver job record (BatchSize=1)
    PR->>EC2: DescribeInstances (dedupe + MAX_CONCURRENT_RUNNERS check)
    PR->>GH: GET /repos/{owner}/{repo}/actions/jobs/{id} (confirm queued)
    PR->>EC2: RunInstances (Launch Template, ClientToken, Spot/AZ fallback)
    PR->>GH: POST .../runners/generate-jitconfig (single-use config)
    PR->>SSM: PutParameter /runlet/jit/<id> (tag owner-userid=<roleId>:<id>)

    EC2->>EC2: Arm systemd-run TTL timer + EXIT poweroff trap
    EC2->>SSM: GetParameter & DeleteParameter (/runlet/jit/<id>)
    EC2->>GH: runuser runner -> ./run.sh --jitconfig
    GH-->>EC2: Execute single job & deregister automatically
    EC2->>EC2: EXIT trap -> poweroff -> InstanceInitiatedShutdownBehavior=terminate
```

## Security Boundaries

### 4 Distinct IAM Roles

| Principal | Permissions | Guardrails & Scoping |
| :--- | :--- | :--- |
| **Webhook Lambda** | `ssm:GetParameter`, `sqs:SendMessage`, CloudWatch Logs | Scoped to exact webhook-secret parameter ARN, exact SQS queue ARN, and its own log group ARN. Zero EC2 or GitHub App key access. |
| **Provisioner Lambda** | `sqs:*` (consume/visibility), `ssm:GetParameter` (App PEM), `ssm:PutParameter`/`AddTagsToResource`/`DeleteParameter` (`/runlet/jit/*`), `ec2:RunInstances`/`CreateTags`/`DescribeInstances`/`TerminateInstances`, `iam:PassRole`, Logs | `ec2:RunInstances` requires `aws:RequestTag/runlet:managed = "true"` on instances/volumes and restricts launch templates, subnets, and SG; `ec2:TerminateInstances` requires `ec2:ResourceTag/runlet:managed = "true"`; `iam:PassRole` is pinned to the single runner role ARN with `iam:PassedToService = ec2.amazonaws.com`. |
| **Reaper Lambda** | `ec2:DescribeInstances`, `ec2:TerminateInstances`, `ssm:GetParametersByPath`, `ssm:DeleteParameter`, Logs | `ec2:TerminateInstances` gated on `ec2:ResourceTag/runlet:managed = "true"`; SSM strictly scoped to `${jit_param_prefix}` and `${jit_param_prefix}/*`. |
| **Runner EC2 Instance Profile** | `ssm:GetParameter`, `ssm:DeleteParameter` | Scoped to `${jit_param_prefix}/*` **and** ABAC condition `aws:ResourceTag/runlet:owner-userid == "${aws:userid}"`. **Zero `ec2:*` permissions**—runners cannot read sibling tokens or terminate other instances. |

### Secret Hygiene & Network Hardening
- **No secrets in EC2 User Data:** `generate-jitconfig` payloads never touch EC2 `UserData` (which is exposed via IMDS and CloudTrail). Instead, the JIT config is written to an instance-locked SSM `SecureString` parameter, read once as `root`, written to `0600 /run/runlet-jit`, and deleted from both SSM and `/run` before starting the job as the unprivileged `runner` user.
- **IMDSv2 Strict Mode:** Launch templates enforce `http_tokens = "required"` and `http_put_response_hop_limit = 1`, preventing bridge-networked Docker job containers from obtaining host IAM credentials.
- **Outbound-Only Networking:** The runner security group defines zero ingress rules.

## Key Engineering Trade-Offs

1. **`RunInstances` vs. `StartInstances` (Warm Pool):** Fresh `RunInstances` guarantees clean-room isolation (no stale workspace or credential leakage across jobs) and **$0.00/mo idle EBS cost**, trading ~25–35s boot latency on a pre-baked AMI (or ~90s on stock Ubuntu 24.04 LTS).
2. **Pre-baked Packer AMI + Stock Ubuntu 24.04 LTS Fallback:** `packer/runner.pkr.hcl` bakes `actions/runner`, `docker`, `aws` CLI v2, and `git` for fast startup, while `scripts/runner-bootstrap.sh` falls back to a SHA-256-verified install on vanilla Ubuntu 24.04 LTS so the stack deploys immediately without running Packer first.
3. **`generate-jitconfig` vs. Registration Tokens:** Eliminates 60-minute reusable registration tokens and enforces `--ephemeral` behavior and runner labels server-side on GitHub.
4. **3-Layer Idempotency & Bounded Concurrency:**
   - GitHub enforces a 10s webhook timeout with no auto-retries, so `webhook` immediately validates HMAC-SHA256 and returns `202` after enqueuing to SQS FIFO.
   - Duplicates are prevented via SQS FIFO `MessageDeduplicationId = job-<id>`, Provisioner's `DescribeInstances` active-job check, and EC2 `ClientToken` per launch attempt.
   - Concurrency is capped via `RUNLET_MAX_CONCURRENT_RUNNERS` with `ChangeMessageVisibility` backoff and `ReportBatchItemFailures`. `provisioner_reserved_concurrency` defaults to `-1` (unreserved) for AWS Free Tier accounts with a 5-concurrency limit and can be set `>= provisioner_esm_max_concurrency` on higher-quota accounts to prevent SQS ESM polling throttles from prematurely driving healthy jobs into the DLQ. With `ESM MaximumConcurrency = 2`, simultaneous burst invocations can overshoot `MAX_CONCURRENT_RUNNERS` by at most 1 instance without needing a DynamoDB lock table.
5. **3-Layer Termination Guarantee:**
   - `trap shutdown_now EXIT INT TERM` invokes `/usr/sbin/poweroff`, paired with Launch Template `instance_initiated_shutdown_behavior = "terminate"`.
   - `systemd-run --on-active=${ttl}m /usr/sbin/poweroff` arms an OS-level hard timer at boot.
   - `reaper` Lambda sweeps every 5 minutes via EventBridge Scheduler to terminate any `runlet:managed=true` instance past `runlet:expires-at` or `HardTTL`, and deletes unconsumed `/runlet/jit/*` parameters.
6. **Public Subnets vs. NAT Gateway:** GitHub Actions control planes require IPv4 connectivity. Launching ephemeral runners in public subnets with outbound-only security groups avoids a ~$32.40/mo idle NAT Gateway while charging ~$0.0008 per 10-minute job for an ephemeral IPv4 address.

## Idle & Runtime Cost Breakdown (`us-east-1` estimates)

| Component | Idle Cost / Month | Active Job Cost (10 min `c7g.medium` On-Demand) |
| :--- | :--- | :--- |
| API Gateway HTTP API, 3 Lambdas, SQS FIFO, EventBridge Scheduler | $0.00 (Free Tier / pay-per-request) | < $0.0001 |
| SSM Parameter Store Standard (`create_kms_key = false`) | $0.00 | $0.00 |
| EC2 `c7g.medium` + 20 GB `gp3` + Ephemeral Public IPv4 | $0.00 | ~$0.007 |
| Optional Pre-baked Packer AMI Snapshot (16 GB) | ~$0.80 (optional) | — |
