#!/usr/bin/env bash
set -euo pipefail

if [[ -x /usr/local/bin/runlet-agent ]]; then
  exit 0
fi

export PATH="/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

RUNNER_TTL_MINUTES="${runner_ttl_minutes}"
JIT_PARAM_PREFIX="${jit_param_prefix}"
RUNNER_VERSION="${runner_version}"
RUNNER_SHA256_ARM64="${runner_sha256_arm64}"
RUNNER_SHA256_X64="${runner_sha256_x64}"
RUNNER_LOG_GROUP="${runner_log_group}"
LOG_FILE="/var/log/runlet-bootstrap.log"

exec > >(tee -a "$LOG_FILE") 2>&1

JIT_DIR="/run/runlet"
JIT_FILE="/run/runlet/jit"
RUNNER_DIR="/opt/actions-runner"
INSTANCE_ID=""
REGION=""

flush_logs_to_cloudwatch() {
  if [[ -z "$INSTANCE_ID" || -z "$REGION" || -z "$RUNNER_LOG_GROUP" ]]; then
    return 0
  fi
  if ! command -v aws >/dev/null 2>&1 || ! command -v jq >/dev/null 2>&1 || [[ ! -s "$LOG_FILE" ]]; then
    return 0
  fi

  local events_json
  events_json=$(tail -n 200 "$LOG_FILE" | jq -Rs --argjson ts "$(date +%s)000" '[{"timestamp":$ts,"message":.}]') || return 0
  if [[ -z "$events_json" ]]; then
    return 0
  fi

  aws logs create-log-stream --region "$REGION" --log-group-name "$RUNNER_LOG_GROUP" --log-stream-name "$INSTANCE_ID" >/dev/null 2>&1 || true
  aws logs put-log-events --region "$REGION" --log-group-name "$RUNNER_LOG_GROUP" --log-stream-name "$INSTANCE_ID" --log-events "$events_json" >/dev/null 2>&1 || true
}

shutdown_now() {
  rm -rf "$JIT_DIR"
  flush_logs_to_cloudwatch || true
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

  local dpkg_arch
  local ubuntu_codename
  dpkg_arch=$(dpkg --print-architecture)
  ubuntu_codename=$(awk -F= '/^VERSION_CODENAME=/{print $2}' /etc/os-release | tr -d '"')

  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 update -y >/dev/null
  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 install -y --no-install-recommends ca-certificates curl gnupg >/dev/null

  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu %s stable\n' "$dpkg_arch" "$ubuntu_codename" >/etc/apt/sources.list.d/docker.list

  curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg
  chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg
  printf 'deb [arch=%s signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main\n' "$dpkg_arch" >/etc/apt/sources.list.d/github-cli.list

  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 update -y >/dev/null
  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 install -y --no-install-recommends \
    ca-certificates curl git tar gzip jq unzip zip rsync zstd gnupg lsb-release openssh-client sudo \
    build-essential make pkg-config python3 python3-pip python3-venv libicu74 \
    docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin gh >/dev/null
  systemctl enable --now docker

  if ! id -u runner >/dev/null 2>&1; then
    useradd --create-home --shell /bin/bash runner
  fi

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

configure_runner_env() {
  if ! id -u runner >/dev/null 2>&1; then
    useradd --create-home --shell /bin/bash runner
  fi
  usermod -aG docker runner
  mkdir -p /etc/sudoers.d
  printf 'runner ALL=(ALL) NOPASSWD: ALL\n' >/etc/sudoers.d/runner
  chmod 0440 /etc/sudoers.d/runner
  mkdir -p /opt/hostedtoolcache
  chown -R runner:runner /opt/hostedtoolcache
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

  install -d -m 0700 -o runner -g runner "$JIT_DIR"
  (
    umask 0177
    printf '%s' "$jit_payload" >"$JIT_FILE"
  )
  chown runner:runner "$JIT_FILE"
  chmod 0600 "$JIT_FILE"

  aws ssm delete-parameter --region "$REGION" --name "$param_name" >/dev/null 2>&1 &
}

run_ephemeral_job() {
  runuser -u runner -- /bin/bash -s <<'EOF'
set -euo pipefail
umask 0022
export HOME=/home/runner
export USER=runner
export LOGNAME=runner
jit_cfg=$(< /run/runlet/jit)
rm -f /run/runlet/jit
export ImageOS=ubuntu24
export ImageVersion=24.04
export RUNNER_TOOL_CACHE=/opt/hostedtoolcache
export DEBIAN_FRONTEND=noninteractive
cd /opt/actions-runner
exec ./run.sh --jitconfig "$jit_cfg"
EOF
}

arm_ttl_timer
fetch_imds_metadata
ensure_aws_cli
ensure_runner_installed
configure_runner_env
fetch_and_delete_jit_config
run_ephemeral_job
