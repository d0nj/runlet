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

variable "agent_binary" {
  type    = string
  default = ""
}

locals {
  build_instance_type = var.instance_type != "" ? var.instance_type : (var.arch == "arm64" ? "c7g.medium" : "t3.medium")
  runner_arch         = var.arch == "arm64" ? "arm64" : "x64"
  runner_sha          = var.arch == "arm64" ? var.runner_sha256_arm64 : var.runner_sha256_x64
  ubuntu_arch         = var.arch == "arm64" ? "arm64" : "amd64"
  awscli_arch         = var.arch == "arm64" ? "aarch64" : "x86_64"
  go_arch             = var.arch == "arm64" ? "arm64" : "amd64"
  agent_bin_path      = var.agent_binary != "" ? var.agent_binary : "${path.root}/../dist/runlet-agent-${local.go_arch}"
}

source "amazon-ebs" "runner" {
  ami_name      = "runlet-ubuntu2404-${var.arch}-{{timestamp}}"
  instance_type = local.build_instance_type
  region        = var.aws_region
  ssh_username  = "ubuntu"
  imds_support  = "v2.0"

  source_ami_filter {
    filters = {
      name                = "ubuntu-minimal/images/hvm-ssd-gp3/ubuntu-noble-24.04-${local.ubuntu_arch}-minimal-*"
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

  provisioner "file" {
    source      = local.agent_bin_path
    destination = "/tmp/runlet-agent"
  }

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
      "for f in /etc/apt/sources.list /etc/apt/sources.list.d/ubuntu.sources; do [ -f \"$f\" ] && sudo sed -i -E -e 's|https?://[^/]*\\.ec2\\.archive\\.ubuntu\\.com/ubuntu|http://archive.ubuntu.com/ubuntu|g' -e 's|https?://[^/]*\\.ec2\\.ports\\.ubuntu\\.com/ubuntu-ports|http://ports.ubuntu.com/ubuntu-ports|g' \"$f\"; done",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 -o Acquire::Retries=5 update -y",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 -o Acquire::Retries=5 install -y --no-install-recommends ca-certificates curl gnupg lsb-release",
      "sudo install -m 0755 -d /etc/apt/keyrings",
      "sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc",
      "sudo chmod a+r /etc/apt/keyrings/docker.asc",
      "DPKG_ARCH=$(dpkg --print-architecture)",
      "CODENAME=$(lsb_release -cs)",
      "printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu %s stable\\n' \"$DPKG_ARCH\" \"$CODENAME\" | sudo tee /etc/apt/sources.list.d/docker.list >/dev/null",
      "sudo curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg",
      "sudo chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg",
      "printf 'deb [arch=%s signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main\\n' \"$DPKG_ARCH\" | sudo tee /etc/apt/sources.list.d/github-cli.list >/dev/null",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 -o Acquire::Retries=5 update -y",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 -o Acquire::Retries=5 install -y --no-install-recommends ca-certificates curl git tar gzip jq unzip zip rsync zstd squashfs-tools lz4 gnupg lsb-release openssh-client sudo build-essential make pkg-config python3 python3-pip python3-venv libicu74 cloud-guest-utils docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin gh",
      "curl -fsSL -o /tmp/awscliv2.zip https://awscli.amazonaws.com/awscli-exe-linux-$AWSCLI_ARCH.zip",
      "unzip -q -o /tmp/awscliv2.zip -d /tmp/awscli-install",
      "sudo /tmp/awscli-install/aws/install --bin-dir /usr/local/bin --install-dir /usr/local/aws-cli --update",
      "rm -rf /tmp/awscliv2.zip /tmp/awscli-install",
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
      "sudo modprobe squashfs && sudo modprobe overlay",
      "sudo mksquashfs /opt/actions-runner /opt/actions-runner.sqfs -comp lz4 -b 1M -noappend",
      "sudo find /opt/actions-runner -mindepth 1 -delete",
      "sudo install -m 0755 /tmp/runlet-agent /usr/local/bin/runlet-agent && rm -f /tmp/runlet-agent",
      "printf '[Unit]\\nDescription=Runlet Ephemeral Runner Agent\\nDefaultDependencies=no\\nAfter=local-fs.target systemd-tmpfiles-setup.service systemd-networkd.service systemd-resolved.service docker.socket\\nWants=systemd-networkd.service systemd-resolved.service docker.socket\\n\\n[Service]\\nType=simple\\nExecStart=/usr/local/bin/runlet-agent\\nUMask=0022\\nStandardOutput=journal\\nStandardError=journal\\n\\n[Install]\\nWantedBy=multi-user.target\\n' | sudo tee /etc/systemd/system/runlet-agent.service >/dev/null",
      "sudo systemctl enable runlet-agent.service",
      "sudo systemctl disable docker.service containerd.service",
      "sudo systemctl enable docker.socket",
      "printf 'network:\\n  version: 2\\n  renderer: networkd\\n  ethernets:\\n    all-en:\\n      match:\\n        name: \"en*\"\\n      dhcp4: true\\n      dhcp6: false\\n      optional: true\\n    all-eth:\\n      match:\\n        name: \"eth*\"\\n      dhcp4: true\\n      dhcp6: false\\n      optional: true\\n' | sudo tee /etc/netplan/99-runlet-dhcp.yaml >/dev/null",
      "sudo chmod 0600 /etc/netplan/99-runlet-dhcp.yaml",
      "sudo rm -f /etc/netplan/50-cloud-init.yaml",
      "sudo netplan generate",
      "printf 'runlet-runner\\n' | sudo tee /etc/hostname >/dev/null",
      "grep -qE '^127\\.0\\.1\\.1[[:space:]]+runlet-runner([[:space:]]|$)' /etc/hosts || printf '127.0.1.1 runlet-runner\\n' | sudo tee -a /etc/hosts >/dev/null",
      "PURGE_PKGS=(); for pkg in snapd unattended-upgrades landscape-common ubuntu-pro-client ubuntu-advantage-tools multipath-tools modemmanager pollinate fwupd plymouth man-db intel-microcode amd64-microcode; do if dpkg-query -W -f='$${Status}' \"$pkg\" 2>/dev/null | grep -q 'install ok installed'; then PURGE_PKGS+=(\"$pkg\"); fi; done; if (( $${#PURGE_PKGS[@]} )); then sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 purge -y \"$${PURGE_PKGS[@]}\" || true; fi",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=60 autoremove -y --purge || true",
      "for unit in ssh.service ssh.socket systemd-networkd-wait-online.service apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service dpkg-db-backup.timer e2scrub_reap.service fstrim.timer motd-news.timer; do sudo systemctl disable \"$unit\" || true; done",
      "sudo mkdir -p /etc/initramfs-tools/conf.d && sudo touch /etc/initramfs-tools/modules",
      "for mod in nvme nvme_core ena ext4; do grep -qxF \"$mod\" /etc/initramfs-tools/modules || printf '%s\\n' \"$mod\" | sudo tee -a /etc/initramfs-tools/modules >/dev/null; done",
      "printf 'MODULES=dep\\nCOMPRESS=lz4\\n' | sudo tee /etc/initramfs-tools/conf.d/99-runlet-fastboot.conf >/dev/null",
      "sudo update-initramfs -u",
      "sudo mkdir -p /etc/default/grub.d",
      "printf 'GRUB_TIMEOUT=0\\nGRUB_RECORDFAIL_TIMEOUT=0\\nGRUB_CMDLINE_LINUX_DEFAULT=\"console=tty1 console=ttyS0 nvme_core.io_timeout=4294967295 quiet nosplash noresume\"\\n' | sudo tee /etc/default/grub.d/99-runlet-fastboot.cfg >/dev/null",
      "if [ -f /etc/default/grub ]; then sudo sed -i '/^GRUB_TIMEOUT=/d;/^GRUB_RECORDFAIL_TIMEOUT=/d' /etc/default/grub; printf 'GRUB_TIMEOUT=0\\nGRUB_RECORDFAIL_TIMEOUT=0\\n' | sudo tee -a /etc/default/grub >/dev/null; fi",
      "sudo update-grub || true",
      "sudo mkdir -p /etc/cloud && sudo touch /etc/cloud/cloud-init.disabled",
      "sudo apt-get clean",
      "sudo rm -rf /var/lib/apt/lists/* /var/log/cloud-init*",
      "sudo fstrim -av || true"
    ]
  }
}
