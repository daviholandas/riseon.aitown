#!/usr/bin/env bash
# Runs inside the qemu container: bridge the container's interface to a tap device, so that the VM is an ordinary
# host of the private podman network (every port of the VM is reachable as on a public address), then boot it.
set -euo pipefail
ip link add br0 type bridge
ip addr flush dev eth0
ip link set eth0 master br0
ip tuntap add tap0 mode tap
ip link set tap0 master br0
ip link set br0 up
ip link set tap0 up
[[ -f /lab/disk.qcow2 ]] || qemu-img create -q -f qcow2 -b /cache/base.img -F qcow2 /lab/disk.qcow2 40G
exec qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp "$VM_CPUS" -m "$VM_MEM_MB" \
  -drive file=/lab/disk.qcow2,if=virtio,format=qcow2 -drive file=/lab/seed.iso,if=virtio,format=raw,readonly=on \
  -netdev tap,id=n0,ifname=tap0,script=no,downscript=no -device virtio-net-pci,netdev=n0,mac="$VM_MAC" \
  -device virtio-rng-pci -display none -serial file:/lab/console.log -monitor none
