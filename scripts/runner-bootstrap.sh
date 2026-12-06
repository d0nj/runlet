#!/usr/bin/env bash
set -euo pipefail

export PATH="/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

RUNNER_TTL_MINUTES="${runner_ttl_minutes}"
JIT_PARAM_PREFIX="${jit_param_prefix}"
RUNNER_VERSION="${runner_version}"
RUNNER_SHA256_ARM64="${runner_sha256_arm64}"
RUNNER_SHA256_X64="${runner_sha256_x64}"

JIT_FILE="/run/runlet-jit"
RUNNER_DIR="/opt/actions-runner"
INSTANCE_ID=""
REGION=""

shutdown_now() {
  rm -f "$JIT_FILE"
  /usr/sbin/poweroff || shutdown -h now || true
}

trap shutdown_now EXIT INT TERM

arm_ttl_timer() {
  local ttl_duration
  ttl_duration="$RUNNER_TTL_MINUTES"m
  systemd-run --unit=runlet-ttl --on-active="$ttl_duration" /usr/sbin/poweroff >/dev/null 2>&1 || shutdown -h +"$RUNNER_TTL_MINUTES" >/dev/null 2>&1 || true
}

fetch_imds_metadata() {
  local imds_token
  imds_token=$(curl -fsSL -X PUT "http://169.254.169.254/latest/api/token" -H "X-aws-ec2-metadata-token-ttl-seconds: 60")
  INSTANCE_ID=$(curl -fsSL -H "X-aws-ec2-metadata-token: $imds_token" "http://169.254.169.254/latest/meta-data/instance-id")
  REGION=$(curl -fsSL -H "X-aws-ec2-metadata-token: $imds_token" "http://169.254.169.254/latest/meta-data/placement/region")
}

ensure_aws_cli() {
  if command -v aws >/dev/null 2>&1; then
    return 0
  fi

  local machine
  machine=$(uname -m)
  case "$machine" in
    aarch64|x86_64) ;;
    *)
      echo "unsupported architecture for awscli: $machine" >&2
      return 1
      ;;
  esac

  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 update -y >/dev/null
  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 install -y --no-install-recommends ca-certificates curl unzip >/dev/null
  curl -fsSL -o /tmp/awscliv2.zip "https://awscli.amazonaws.com/awscli-exe-linux-$machine.zip"
  unzip -q -o /tmp/awscliv2.zip -d /tmp/awscli-install
  /tmp/awscli-install/aws/install --bin-dir /usr/local/bin --install-dir /usr/local/aws-cli --update >/dev/null
  rm -rf /tmp/awscliv2.zip /tmp/awscli-install
}

ensure_runner_installed() {
  if [[ -x "$RUNNER_DIR/run.sh" ]]; then
    return 0
  fi

  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 update -y >/dev/null
  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 install -y --no-install-recommends ca-certificates curl git tar gzip jq unzip docker.io libicu74 >/dev/null
  systemctl enable --now docker

  if ! id -u runner >/dev/null 2>&1; then
    useradd --create-home --shell /bin/bash runner
  fi
  usermod -aG docker runner

  local machine
  local runner_arch
  local expected_sha
  machine=$(uname -m)
  case "$machine" in
    aarch64)
      runner_arch="arm64"
      expected_sha="$RUNNER_SHA256_ARM64"
      ;;
    x86_64)
      runner_arch="x64"
      expected_sha="$RUNNER_SHA256_X64"
      ;;
    *)
      echo "unsupported architecture: $machine" >&2
      return 1
      ;;
  esac

  local archive_name
  local archive_path
  archive_name="actions-runner-linux-$runner_arch-$RUNNER_VERSION.tar.gz"
  archive_path="/tmp/$archive_name"

  curl -fsSL -o "$archive_path" "https://github.com/actions/runner/releases/download/v$RUNNER_VERSION/$archive_name"
  echo "$expected_sha  $archive_path" | sha256sum --check -

  mkdir -p "$RUNNER_DIR"
  tar -xzf "$archive_path" -C "$RUNNER_DIR"
  rm -f "$archive_path"
  chown -R runner:runner "$RUNNER_DIR"
}

fetch_and_delete_jit_config() {
  local param_name
  local jit_payload=""
  param_name="$JIT_PARAM_PREFIX/$INSTANCE_ID"

  for _ in $(seq 1 15); do
    if jit_payload=$(aws ssm get-parameter --region "$REGION" --name "$param_name" --with-decryption --query Parameter.Value --output text 2>/dev/null); then
      if [[ -n "$jit_payload" && "$jit_payload" != "None" ]]; then
        break
      fi
    fi
    sleep 2
  done

  if [[ -z "$jit_payload" || "$jit_payload" == "None" ]]; then
    echo "timed out waiting for SSM JIT parameter $param_name" >&2
    return 1
  fi

  umask 0177
  printf '%s' "$jit_payload" >"$JIT_FILE"
  chown runner:runner "$JIT_FILE"
  chmod 0600 "$JIT_FILE"

  aws ssm delete-parameter --region "$REGION" --name "$param_name" >/dev/null 2>&1 || true
}

run_ephemeral_job() {
  runuser -u runner -- /bin/bash -s <<'EOF'
set -euo pipefail
jit_cfg=$(< /run/runlet-jit)
rm -f /run/runlet-jit
cd /opt/actions-runner
exec ./run.sh --jitconfig "$jit_cfg"
EOF
}

arm_ttl_timer
fetch_imds_metadata
ensure_aws_cli
ensure_runner_installed
fetch_and_delete_jit_config
run_ephemeral_job
