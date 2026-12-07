packer {
  required_plugins {
    amazon = {
      version = ">= 1.3.0"
      source  = "github.com/hashicorp/amazon"
    }
  }
}

variable "aws_region" {
  type    = string
  default = "us-east-1"
}

variable "arch" {
  type    = string
  default = "arm64"

  validation {
    condition     = contains(["arm64", "x86_64"], var.arch)
    error_message = "Arch must be arm64 or x86_64."
  }
}

variable "instance_type" {
  type    = string
  default = ""
}

variable "runner_version" {
  type    = string
  default = "2.338.2"
}

variable "runner_sha256_arm64" {
  type    = string
  default = "670adb2f268fe21dcbb58b3db0e0aa9d5b3bddfe2c651481336e561ff86de945"
}

variable "runner_sha256_x64" {
  type    = string
  default = "baebf204307bac6193480852732f0aba2ae97b6c5597c244f4d5558390147c40"
}

locals {
  build_instance_type = var.instance_type != "" ? var.instance_type : (var.arch == "arm64" ? "c7g.medium" : "t3.medium")
  runner_arch         = var.arch == "arm64" ? "arm64" : "x64"
  runner_sha          = var.arch == "arm64" ? var.runner_sha256_arm64 : var.runner_sha256_x64
  ubuntu_arch         = var.arch == "arm64" ? "arm64" : "amd64"
  awscli_arch         = var.arch == "arm64" ? "aarch64" : "x86_64"
}

source "amazon-ebs" "runner" {
  ami_name      = "runlet-ubuntu2404-${var.arch}-{{timestamp}}"
  instance_type = local.build_instance_type
  region        = var.aws_region
  ssh_username  = "ubuntu"
  imds_support  = "v2.0"

  source_ami_filter {
    filters = {
      name                = "ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-${local.ubuntu_arch}-server-*"
      root-device-type    = "ebs"
      virtualization-type = "hvm"
    }
    most_recent = true
    owners      = ["099720109477"]
  }

  launch_block_device_mappings {
    device_name           = "/dev/sda1"
    volume_size           = 30
    volume_type           = "gp3"
    encrypted             = true
    delete_on_termination = true
  }

  tags = {
    Name          = "runlet-ubuntu2404-${var.arch}"
    ManagedBy     = "packer"
    RunnerVersion = var.runner_version
  }
}

build {
  sources = ["source.amazon-ebs.runner"]

  provisioner "shell" {
    inline_shebang = "/bin/bash"
    environment_vars = [
      "RUNNER_VERSION=${var.runner_version}",
      "RUNNER_ARCH=${local.runner_arch}",
      "RUNNER_SHA256=${local.runner_sha}",
      "AWSCLI_ARCH=${local.awscli_arch}"
    ]
    inline = [
      "set -euo pipefail",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 update -y",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 install -y --no-install-recommends ca-certificates curl gnupg lsb-release",
      "sudo install -m 0755 -d /etc/apt/keyrings",
      "sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc",
      "sudo chmod a+r /etc/apt/keyrings/docker.asc",
      "DPKG_ARCH=$(dpkg --print-architecture)",
      "CODENAME=$(lsb_release -cs)",
      "printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu %s stable\\n' \"$DPKG_ARCH\" \"$CODENAME\" | sudo tee /etc/apt/sources.list.d/docker.list >/dev/null",
      "sudo curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg",
      "sudo chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg",
      "printf 'deb [arch=%s signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main\\n' \"$DPKG_ARCH\" | sudo tee /etc/apt/sources.list.d/github-cli.list >/dev/null",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 update -y",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 install -y --no-install-recommends ca-certificates curl git tar gzip jq unzip zip rsync zstd gnupg lsb-release openssh-client sudo build-essential make pkg-config python3 python3-pip python3-venv libicu74 docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin gh",
      "curl -fsSL -o /tmp/awscliv2.zip https://awscli.amazonaws.com/awscli-exe-linux-$AWSCLI_ARCH.zip",
      "unzip -q -o /tmp/awscliv2.zip -d /tmp/awscli-install",
      "sudo /tmp/awscli-install/aws/install --bin-dir /usr/local/bin --install-dir /usr/local/aws-cli --update",
      "rm -rf /tmp/awscliv2.zip /tmp/awscli-install",
      "sudo systemctl enable docker",
      "if ! id -u runner >/dev/null 2>&1; then sudo useradd --create-home --shell /bin/bash runner; fi",
      "sudo usermod -aG docker runner",
      "printf 'runner ALL=(ALL) NOPASSWD: ALL\\n' | sudo tee /etc/sudoers.d/runner >/dev/null",
      "sudo chmod 0440 /etc/sudoers.d/runner",
      "sudo mkdir -p /opt/hostedtoolcache",
      "sudo chown -R runner:runner /opt/hostedtoolcache",
      "printf 'ImageOS=ubuntu24\\nImageVersion=24.04\\nRUNNER_TOOL_CACHE=/opt/hostedtoolcache\\nDEBIAN_FRONTEND=noninteractive\\n' | sudo tee -a /etc/environment >/dev/null",
      "ARCHIVE=actions-runner-linux-$RUNNER_ARCH-$RUNNER_VERSION.tar.gz",
      "curl -fsSL -o /tmp/$ARCHIVE https://github.com/actions/runner/releases/download/v$RUNNER_VERSION/$ARCHIVE",
      "echo \"$RUNNER_SHA256  /tmp/$ARCHIVE\" | sha256sum --check -",
      "sudo mkdir -p /opt/actions-runner",
      "sudo tar -xzf /tmp/$ARCHIVE -C /opt/actions-runner",
      "rm -f /tmp/$ARCHIVE",
      "sudo chown -R runner:runner /opt/actions-runner",
      "sudo apt-get clean"
    ]
  }
}
