# Runtime Device Attach

Hot-plug vhost-user-fs shares, VFIO PCI devices, external raw disks, and copies of a snapshot's COW disk on a running VM (Cloud Hypervisor; raw disks also on Firecracker VMs created with `--pci`).

## Overview

Cocoon can hot-plug three classes of external resources onto a running VM:

- **Vhost-user-fs** — a file share served by an external `virtiofsd` (or compatible backend) over a Unix socket. Attach surfaces a virtio-fs device in the guest, accessible via `mount -t virtiofs <tag> /mnt/...`.
- **VFIO PCI passthrough** — a host PCI device bound to `vfio-pci` (GPU, NIC, NVMe). Attach hands the device to the guest with IOMMU isolation.
- **Data disks** — an existing raw disk file, surfaced as `/dev/disk/by-id/virtio-<name>`. Cocoon never creates or deletes the backing file: it can outlive any VM and be re-attached elsewhere (a persistent volume). On Cloud Hypervisor the disk can instead be a private read-write copy of a snapshot's COW disk (`--from-snapshot` / `--from-dir`), which cocoon creates in the VM's run dir and removes on detach, stop, or `vm rm`.

All three attaches are **runtime-only**: the device lives only for the current VM process and is gone after stop/restart — re-attach after the next start. cocoon refuses `snapshot save` and `vm hibernate` while any of the three is attached — umount an external disk in-guest, detach, capture, then re-attach after the wake/restore; on both backends the refusal arrives before the guest is paused. Cloud Hypervisor does not enforce this itself: it captures a snapshot that names the vhost-user socket, and restoring that snapshot either fails once the backend is gone or hangs against a fresh one. External volumes are host state cocoon does not own: it never creates, copies, or deletes the backing file, and snapshot, restore, and clone carry no trace of them. All mutating verbs on one VM (attach/detach, net resize, snapshot, hibernate, restore, stop) serialize on a per-VM lock, so concurrent invocations cannot interleave with a capture window. While the VM runs, `vm inspect` reports the live attach set under `.attached_devices` (`fs`, `devices`, `disks`), read from the VMM and omitted when empty. When cocoon cannot read the VMM of a running VM, `vm inspect` still answers, without `attached_devices` and `balloon` and with `vmm_read_error` holding the reason; a block missing without `vmm_read_error` means none. The read waits up to the 30 s VMM client timeout.

### Vhost-user-fs

Prerequisite: the VM must have been created with `--shared-memory`. CH's `memory shared=on` cannot be flipped on a running VM, and vhost-user-fs requires it to share guest memory with the backend process.

```bash
# 1) Boot VM with shared-memory enabled.
cocoon vm run --shared-memory --name share-host ghcr.io/cocoonstack/cocoon/ubuntu:24.04

# 2) On host, run virtiofsd against a directory.
virtiofsd --socket-path=/tmp/virtiofsd.sock --shared-dir=/srv/data --cache=never &

# 3) Attach to the VM (tag is the guest mount tag and detach key).
cocoon vm fs attach share-host --socket /tmp/virtiofsd.sock --tag data

# 4) Inside the guest:
mkdir -p /mnt/data && mount -t virtiofs data /mnt/data

# 5) Detach later:
cocoon vm fs detach share-host --tag data
```

Flags:

| Flag | Default | Description |
|------|---------|-------------|
| `--socket` | required | Absolute path to the virtiofsd unix socket |
| `--tag` | required | Guest mount tag (also detach key; `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,35}$`) |
| `--num-queues` | `1` | Request queues |
| `--queue-size` | `1024` | Queue depth |

### Data disk hot-attach

```bash
# Provision a raw disk file anywhere on the host (cocoon never touches its lifecycle).
dd if=/dev/zero of=/srv/volumes/vol1.raw bs=1M count=1024 && mkfs.ext4 /srv/volumes/vol1.raw

# Attach: name is the guest serial (/dev/disk/by-id/virtio-vol1) and the detach key.
cocoon vm disk attach my-vm --path /srv/volumes/vol1.raw --name vol1

# Inside the guest:
mount /dev/disk/by-id/virtio-vol1 /mnt/vol1

# Detach later (backing file kept; re-attach to another VM to see the same data — the same VM refuses a duplicate path or serial):
cocoon vm disk detach my-vm --name vol1
```

The backing file may live anywhere outside cocoon's managed directories;
attach resolves symlinks and refuses a path under the root/run/log dirs
because `vm rm` would delete it along with them.

Both calls are idempotent. Attaching a disk that is already attached under
the same name, path and mode succeeds and returns its existing id; the same
name with a different path or mode is refused. Detaching a name that is not
attached succeeds and logs a warning; on Cloud Hypervisor, a retry while the
guest has not yet ejected an earlier removal requests the eject again and waits for it.
Until that eject, attaching the same name again is refused.

Flags:

| Flag | Default | Description |
|------|---------|-------------|
| `--path` | empty | Absolute path to an existing raw disk file; exactly one of `--path`, `--from-snapshot`, `--from-dir` is required |
| `--from-snapshot` | empty | Cloud Hypervisor only: attach a private read-write copy of this local snapshot's COW disk (`raw` for OCI, `qcow2` for cloudimg, reported as `format`); the VM must run the snapshot's image, layers in the same order; detach, stop and `vm rm` remove the copy |
| `--from-dir` | empty | As `--from-snapshot`, from an export dir that holds `snapshot.json` and the files its `disk_attach_files` lists, possibly exported on another node |
| `--name` | required with `--path` | Guest serial and detach key (`^[a-z][a-z0-9_-]{0,19}$`; the `cocoon-` prefix is reserved); not with `--from-snapshot`/`--from-dir`, whose copy is always named `snap-` plus the first 8 characters of the snapshot id, so two snapshots never share a name and a repeat of the same snapshot is a no-op |
| `--readonly` | `false` | Attach read-only; not with `--from-snapshot`/`--from-dir` |
| `--directio` | `auto` | O_DIRECT for the disk: `on`/`off`/`auto` (use `off` for files on tmpfs); Cloud Hypervisor only, Firecracker ignores it with a warning; not with `--from-snapshot`/`--from-dir` |

On Cloud Hypervisor, detach blocks until the guest acks the ACPI eject (up to
30s; Windows acks in about 1s), so when it returns the slot, the name, and the
backing file are free for immediate reuse; a guest that never acks fails the
detach with an error naming the device. Windows refuses the eject while a
process holds a file open on the disk and does not retry it: close the file,
then detach again. Until the guest acks, a capture stays refused as if the
disk or share were attached. An older cocoon did not refuse: a VM restored from
a snapshot taken in that state lacks the disk, and refuses a capture until it is
stopped and started. Firecracker detach also waits, with the same 30s bound, until the device leaves the VM config: behind a PCIe root
port Firecracker removes the device only after the guest releases it.

The block device (`/dev/vdX`, serial visible in `lsblk -o NAME,SERIAL`) is
usable immediately after attach. The `/dev/disk/by-id/virtio-<name>` symlink
is created by guest udev and can lag or be skipped on minimal images —
`udevadm trigger --action=add --subsystem-match=block && udevadm settle`
materializes it; scripts should resolve by serial instead.

### VFIO PCI passthrough

Prerequisite: host has `intel_iommu=on` (or `amd_iommu=on`) on the kernel command line and the target PCI device is bound to `vfio-pci`.

```bash
# Bind the device on the host (one-time per device).
echo 0000:01:00.0 > /sys/bus/pci/drivers/vfio-pci/bind   # see https://wiki.archlinux.org/title/PCI_passthrough_via_OVMF

# --pci accepts: short BDF (01:00.0), full BDF (0000:01:00.0), or
# sysfs path under /sys/bus/pci/devices/. Other absolute paths are
# rejected so cocoon does not forward a non-PCI directory to CH.
cocoon vm device attach my-vm --pci 01:00.0 --id mygpu

# Detach.
cocoon vm device detach my-vm --id mygpu
```

| Flag | Applies to | Description |
| ---- | ---------- | ----------- |
| `--pci` | `attach` (required) | Short BDF (`01:00.0`), full BDF (`0000:01:00.0`) or a sysfs path under `/sys/bus/pci/devices/` |
| `--id` | `attach` (optional), `detach` (required) | Device id; Cloud Hypervisor generates one when `attach` omits it, and `detach` takes the id `attach` returned. `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`, must not start with `cocoon-` |

## Firecracker (`--pci`)

Firecracker VMs created with `--pci` accept `vm disk attach`/`detach` (vhost-user-fs and VFIO stay Cloud Hypervisor only); MMIO VMs are rejected. Cocoon gives each `--pci` VM 8 PCIe root ports. A Firecracker build that places hot-plugged devices behind them notifies the guest, which then finds and releases the devices itself. An older build plugs devices onto the root bus and does not notify the guest. cocoon cannot tell the builds apart, so it prints the guest-side step after each call (a root-port build needs none), and `--output json` carries it as `hints`:

```bash
cocoon vm disk attach my-vm --path /vols/scratch.raw --name scratch
#   echo 1 > /sys/bus/pci/rescan            # inside the guest: the disk appears as /dev/vdX (no virtio-blk serial on FC)
cocoon vm disk detach my-vm --name scratch  # unmount inside the guest first
#   echo 1 > /sys/block/<vdX>/device/../remove
```

Firecracker's own guide removes the guest's PCI node before the host unplugs; cocoon runs nothing inside the guest, so it unplugs first (after the caller has unmounted or downed the device) and prints the stale-node removal, which the guest kernel handles once the device is gone. Verified on the ubuntu 24.04 image for disks and NICs.

As on Cloud Hypervisor, a hot-attached disk blocks snapshot and hibernate until detached; `cocoon vm inspect` lists it from Firecracker's `/vm/config` under the id `cocoon_disk_<name>` (Firecracker ids allow only letters, digits and underscores, so a name with `-` is rejected there).
