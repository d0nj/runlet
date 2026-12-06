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
  default = "c7g.medium"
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
  runner_arch = var.arch == "arm64" ? "arm64" : "x64"
  runner_sha  = var.arch == "arm64" ? var.runner_sha256_arm64 : var.runner_sha256_x64
  ubuntu_arch = var.arch == "arm64" ? "arm64" : "amd64"
  awscli_arch = var.arch == "arm64" ? "aarch64" : "x86_64"
}

source "amazon-ebs" "runner" {
  ami_name      = "runlet-ubuntu2404-${var.arch}-{{timestamp}}"
  instance_type = var.instance_type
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
    volume_size           = 16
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
    environment_vars = [
      "RUNNER_VERSION=${var.runner_version}",
      "RUNNER_ARCH=${local.runner_arch}",
      "RUNNER_SHA256=${local.runner_sha}",
      "AWSCLI_ARCH=${local.awscli_arch}"
    ]
    inline = [
      "set -euo pipefail",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get update -y",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl git tar gzip jq unzip docker.io libicu74",
      "curl -fsSL -o /tmp/awscliv2.zip https://awscli.amazonaws.com/awscli-exe-linux-$AWSCLI_ARCH.zip",
      "unzip -q -o /tmp/awscliv2.zip -d /tmp/awscli-install",
      "sudo /tmp/awscli-install/aws/install --bin-dir /usr/local/bin --install-dir /usr/local/aws-cli --update",
      "rm -rf /tmp/awscliv2.zip /tmp/awscli-install",
      "sudo systemctl enable docker",
      "sudo useradd --create-home --shell /bin/bash runner",
      "sudo usermod -aG docker runner",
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
