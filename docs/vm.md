# VM Lifecycle

States, shutdown behavior, cloud-init first boot, data disks, performance tuning, and live status.

## States

| State      | Description                                              |
| ---------- | -------------------------------------------------------- |
| `creating` | DB placeholder written, disks being prepared; `vm start` and `vm stop` refuse it, and an ownerless one (its create or clone died) is reclaimed by `vm reconcile-stale-create`, `gc` or the daemon |
| `created`  | Registered, hypervisor process not yet started           |
| `running`  | Hypervisor process alive, guest is up                    |
| `stopped`  | Hypervisor process exited cleanly                        |
| `error`    | Start, stop, or restore failed — recover with `vm restore`; a restore that fails after stopping the VM also leaves an interrupted-restore marker (and quarantines the record when the run dir is half-rewritten), so `vm start` is refused until a later restore succeeds or `vm rm` deletes it. A restore that fails on a `stopped` VM (a hibernate wake) leaves it `stopped`, not `error`, so the restore can be retried, unless the failure left the run dir half-rewritten: a quarantined record is `error` whatever state it had; the marker rule is the same. A failed stop or hibernate is not sticky: the daemon and the next `vm start` converge a dead VMM to `stopped` / `unexpected-exit`, and a VMM that is still alive is repaired to `running`; a failed start leaves `error` in place until the next successful `vm start` |
| `stopped (stale)` | Rendered, never persisted: the record reads `running` but the VMM is gone; `vm list -o json`, `vm status --event --format json` and `vm inspect` report `"state": "stopped"` with `"stale": true` |

### Shutdown Behavior

- **Cloud Hypervisor VMs, UEFI (cloudimg) and direct boot (OCI) alike**: ACPI power-button → poll for graceful exit → timeout (default 30s, configurable via `stop_timeout_seconds` in config or `--timeout` flag) → SIGTERM → 35s → SIGKILL. Cloud Hypervisor delivers the button through its GED device on both boot paths; a direct-boot guest with systemd (the sandbox images) powers off in well under a second, one whose init ignores the button waits out the timeout; the Android images handle it through `cocoon-power` (see [OS images](os-image.md#in-vm-services))
- **Windows VMs**: ACPI power-button works with the EDK2 firmware (~8-13s shutdown once fully booted). The guest ACPI handler needs ~60s from cold boot to initialize; stopping before that triggers the 30s timeout fallback. Clone-restored VMs inherit the ready ACPI state and shut down immediately.
- **Firecracker VMs**: `SendCtrlAltDel` → up to `stop_timeout_seconds` (30s) for the guest to halt → SIGTERM → 5s → SIGKILL
- **Force stop** (`--force`): skip the ACPI window and go straight to SIGTERM, then SIGKILL after `terminate_grace_period_seconds` (5s; Cloud Hypervisor adds 30s for memory teardown, so 35s). On SIGTERM Cloud Hypervisor shuts the VM down and flushes its disks before it exits. Teardown takes about 1s per 12 GiB of 4K guest pages and 1s per 110 GiB of huge pages, and SIGKILL does not shorten it. A VMM still exiting after the wait fails the stop and marks the VM `error`; rerun once it has exited
- **No escalation** (`--no-escalate`): the same power-button press and wait, but cocoon never kills the VMM. A VM still running at the timeout, or whose press fails, stays `running` with no `error` state, and the stop fails: `vm stop` exits non-zero and the [daemon](daemon.md#errors-and-retries) answers 409 at the timeout, 500 for a failed press. A guest that finishes shutting down after the timeout exits outside a cocoon stop: the daemon records it as `stopped` with reason `unexpected-exit`, and without the daemon `vm inspect` reports the record stale until `vm stop` runs again. It cannot be combined with `--force`
- **Interrupted stop**: Ctrl-C during the power-button press or the wait leaves the VM `running`, with or without `--no-escalate`: cocoon neither kills it nor marks it `error`, and the stop fails. A guest that already received the press may still shut down, as after a `--no-escalate` timeout. Once cocoon has sent SIGTERM (a force stop, or the escalation at the timeout), Ctrl-C does not shorten the wait before SIGKILL, and the stop is recorded once the VMM is gone
- **Force delete** (`vm rm --force`): same path as force stop (SIGTERM, then SIGKILL after the grace), then delete — no graceful window
- PID ownership is verified before sending signals to prevent killing unrelated processes

### Stop Flags

| Flag        | Default                | Description                                       |
| ----------- | ---------------------- | ------------------------------------------------- |
| `--force`   | `false`                | Skip the graceful ACPI shutdown: SIGTERM, then SIGKILL after the grace |
| `--no-escalate` | `false`            | At the timeout, or on a failed power-button press, leave the VM running and fail instead of killing it; not with `--force` |
| `--timeout` | `0` (use config default) | ACPI shutdown timeout in seconds                 |

## CPU Isolation (cgroup v2)

Every VM's hypervisor process is spawned directly into its own cgroup v2 scope (`<cgroup_parent>/vm-<id>.scope`, default parent `cocoon.slice`) via `CLONE_INTO_CGROUP` — vCPU threads, virtio queue workers, and io_uring kernel workers all land inside. The vCPU count alone does not bound host consumption (a 1-vCPU VM under I/O measures 111–113% of a core); the scope does.

Defaults are Kubernetes-style Guaranteed at N for `--cpu N`: quota = N cores (`--cpu` caps the long-run average, not just a topology hint), weight = N (proportional share under contention), burst = one period of quota. The burst credit refills from idle periods and never raises the long-run cap; it is there because the VMM's virtio and io_uring workers bill to the same budget as the vCPUs, and without it a guest saturating its N vCPUs under I/O drains the budget mid-period and every vCPU freezes together until the period ends. Override any raw knob: lower `--cpu-weight` for burstable overcommit, raise `--cpu-quota-us` when sustained demand exceeds N (burst only absorbs demand fluctuating around the cap), `--cpu-burst-us -1` for a strict no-burst cap. Two caveats at defaults: a saturated VM doing I/O pays its virtio service out of the N-core budget (~13% floor case), and `cpu.weight` only arbitrates real runqueue contention — a parent bandwidth limit is consumed first-come-first-served, not by weight.

`cgroup_cpus` fences the whole VM population onto a host cpu subset (e.g. `0-14` on a 16-core host keeps core 15 for the OS, the API consumer, and clone/wake execution). `--cpuset-cpus` pins one VM to specific cores inside the fence; `--cpuset-cpus auto` lets launch pick the least-loaded last-level-cache domain (one L3 complex, both SMT threads of every core) so the VM's vCPUs, virtio workers, and io_uring threads share one cache; `auto` works on either backend, and only Cloud Hypervisor pins queue threads, so a Firecracker VM records the cpuset alone. Both are validated by cocoon against the effective sets — the kernel silently degrades ungrantable cpuset requests rather than failing — and shrinking the fence is refused while a running VM's cpuset conflicts; queue pins outside a new fence are widened by the kernel until that VM's next launch. Clearing `cgroup_cpus` converges: the stale fence is reset on the next launch. cocoon owns `cgroup_parent`'s `cpuset.cpus`: a cpu set placed there by anything else, such as a systemd `AllowedCPUs`, is replaced by `cgroup_cpus` on the next launch, or cleared when `cgroup_cpus` is empty.

Writable virtio-blk queue threads are pinned on every Cloud Hypervisor launch of a multi-vCPU VM, cpuset or not: each launch (start, clone, restore) counts what the live VMs across both backends already hold, their queue pins or, for a VM without pins, its cpuset, picks the least-loaded cache domain inside the fence, and gives every queue its own hardware thread there — distinct cores first, SMT siblings after, round-robin once a domain has fewer threads than the VM has queues — so a queue worker keeps its working set and its NVMe submission queue on one core; pair it with `--cpuset-cpus auto` to keep the vCPUs in that cache too. An explicit cpuset round-robins the queues over that cpuset instead; single-vCPU VMs and read-only disks are never pinned. `cocoon vm inspect` shows the result as `cpuset` and `queue_cpus`; the placement is re-derived on every launch, so a stopped VM, or one whose start failed, holds none; a VM errored by a failed stop or hibernate keeps its placement until it is stopped.

Provisioning is exempt from the ceiling: clone/restore launch with the quota at `max` — weight, fence, and placement still apply — and the finite quota is armed after the memory load completes, before the guest resumes, so snapshot loading runs at control-plane speed while the guest never executes uncapped. The mmap mode's deferred first-touch is guest-lifetime work whose cost keys on host cache state: cold cache faults from disk — I/O-bound, invisible to the quota; hot cache (sibling clones of one golden) turns guest writes into pure-CPU copy-on-write, fully exposed at wall = cpu_time / min(quota, busy threads). Time-to-first-exec is flat either way; only bulk re-touch of a large working set feels the ceiling, and only when oversold (quota under one core per busy thread). For such shapes express low priority with `--cpu-weight` instead of a tight quota, or use `copy` mode to prepay the load inside the exempt provisioning window.

cgroup knobs are host-side policy, like networking: snapshots record the source VM's values but never apply them — a clone takes its policy from flags (defaults otherwise), restore keeps the target VM's. Scopes are removed when the VMM dies (stop, hibernate, delete, crash convergence) and orphans are swept by `cocoon gc`. `cocoon vm list` shows per-VM throttling as `THROTTLED` (`nr_throttled/throttled_usec` from `cpu.stat`).

Requirements: cgroup v2 unified hierarchy with the `cpu` controller (kernel ≥ 5.14 for burst; on older kernels the defaulted burst degrades to none while an explicit `--cpu-burst-us` fails), running cocoon as root (production shape). Non-root works inside a systemd user slice with delegated controllers (`systemd-run --user --scope`), where user slices typically delegate `cpu` but not `cpuset` — fence/placement then fail preflight with the exact missing file named; queue pinning is thread affinity and needs no controller.

### Recipes

```bash
# Guaranteed at N (default): 2-core long-run cap, share 2, one period of burst credit
cocoon vm run --cpu 2 --memory 2G --name vm1 ghcr.io/cocoonstack/cocoon/ubuntu:24.04

# Strict cap, no burst: every period is hard-limited to 2 cores
cocoon vm run --cpu 2 --cpu-burst-us -1 --name strict1 ...

# Burstable overcommit: reach 2 cores when idle, shrink by weight under pressure
cocoon vm run --cpu 2 --cpu-weight 25 --name burst1 ...

# Headroom for virtio I/O service: guest keeps its full 2 cores under load
cocoon vm run --cpu 2 --cpu-quota-us 230000 --name io-heavy ...

# Metered: 0.5-core long-run average, bounded 1-core spikes
cocoon vm run --cpu 1 --cpu-quota-us 50000 --cpu-burst-us 50000 --name metered ...

# Pinning (NUMA / isolation-sensitive only — wastes idle cores)
cocoon vm run --cpu 2 --cpuset-cpus 2-3 --name pinned ...

# One cache domain, chosen at launch by load — the whole VM shares an L3
cocoon vm run --cpu 8 --cpuset-cpus auto --name llc ...

# Machine fence (config, not a flag): the fleet never touches core 15
COCOON_CGROUP_CPUS=0-14 cocoon vm run ...

# Clones never inherit snapshot policy — give it explicitly or get defaults
cocoon vm clone golden --name c1                  # Guaranteed at N
cocoon vm clone golden --name c2 --cpu-weight 10  # explicit share
```

Rules of thumb: density → weight overcommit; single-VM performance → raised quota; billing semantics → quota + burst; pinning only when NUMA or isolation demands it. `cocoon vm list`'s `THROTTLED` column (count/total time from `cpu.stat`) shows who is hitting their cap.

### Changing the weight of an existing VM

`cocoon vm cgroup VM --cpu-weight N` sets the weight of a VM that already exists; `0` restores the default, the vCPU count. A running VM, a paused one included, gets the new share at once and keeps running. A stopped or hibernated VM gets it at its next `vm start` or `vm restore`. Stop, start, hibernate and restore keep it. A VM still being created is refused.

The command waits for any other operation on the same VM, such as a hibernate or a snapshot save, to finish. It writes the live scope before the record, so after a failure or a kill part-way the record still shows the old weight, and running the command again settles both. The daemon and the CLI need the same `cgroup_parent`: each writes the scope under its own.

The weight is a share relative to the other VMs, not a priority: under contention for a core, weight 16 gets four times the CPU time of weight 4. The default grows with the vCPU count, so give a favored VM a multiple of its vCPU count.

### Reserving CPU for the control plane

The fence bounds the VMs; the caller's own work (clone, restore, the API consumer) is deliberately not cocoon's to manage — set it on the invoking service's systemd unit, which writes the same cgroup v2 files:

```ini
# /etc/systemd/system/<your-service>.service.d/cpu.conf
[Service]
CPUWeight=1000     # management plane wins contention on the VM cores
```

With `cgroup_cpus=0-14`, the reserved core 15 has no VM competition and acts as the control plane's fast lane without pinning; prefer that over `AllowedCPUs=15`, which would confine clone's multi-core memory restore to one core. One-off commands: `systemd-run --scope -p CPUWeight=1000 cocoon vm clone ...`.

## Performance Tuning

- **Hugepages** (Cloud Hypervisor only): opt-in via `vm create --hugepages`; VM memory is backed by 2 MiB hugepages for reduced TLB pressure, and in exchange snapshots of that VM never use the mmap fast path, which needs plain private-anon memory: restore falls back to eager copy, and an explicit `--restore-mode ondemand` is passed through. Firecracker rejects `--hugepages`: FC cannot restore a hugetlbfs-backed snapshot, which would break hibernate/clone
- **Mergeable memory / KSM** (Cloud Hypervisor only): opt-in via `--mergeable` at golden creation; guest memory is madvised `MADV_MERGEABLE` so host KSM can dedup identical pages across VMs — the flag persists through snapshot/clone/restore (it lives in the snapshot's CH config, not the CLI), so build the golden with it or rebuild. cocoon only sets the madvise: enabling and tuning the scanner (`/sys/kernel/mm/ksm/run`, `pages_to_scan`) is the operator's. Excludes `--hugepages`/`--shared-memory` (KSM merges only plain private pages); mmap-cloned siblings already share untouched pages via the page cache, so KSM's gain is dirtied-but-equal and cross-golden pages — measure density on your fleet, and weigh ksmd CPU plus the cross-VM dedup timing side channel in multi-tenant setups
- **Disk I/O**: multi-queue virtio-blk; readonly base disks keep host page cache (`direct=off`), writable raw COW and data disks use O_DIRECT (`direct=on`) to avoid host cache buildup and guest flush storms, and qcow2 overlays stay buffered — Cloud Hypervisor applies the disk's `direct` flag to the backing file too, and O_DIRECT there would give every VM its own read of the shared base instead of one page-cache copy
- **Balloon**: 25% of memory auto-returned via virtio-balloon with deflate-on-OOM and free-page reporting (Windows VMs never get one — see [known issues](known-issues.md); `--no-balloon` opts a VM out at create, and clone/restore inherit it from the snapshot, which owns the restored device tree)
- **Watchdog** (Cloud Hypervisor only): hardware watchdog enabled by default for automatic guest reset on hang; `--no-watchdog` is an explicit compatibility opt-out for guests whose watchdog driver is unsafe during reboot. Firecracker exposes no watchdog device and rejects `--fc --no-watchdog`
- **vCPU topology** (Cloud Hypervisor): `--cpu N` boots N vCPUs with `max` set to the host's online core count, so the guest sizes its ACPI CPU table for the host rather than for N — a cold-boot cost that grows with host size

## Runtime Balloon Target

`cocoon vm balloon VM SIZE` sets how much memory the balloon of a running VM holds, as `NN%` of guest memory (0-99) or a byte size (`2G`, `512M`, `0`), rounded down to whole 4 KiB balloon pages; it must stay below guest memory. Inflating it makes the guest give page cache back to the host; `0` or a lower target deflates it. The command returns once the VMM accepts the request and does not wait for the guest to settle; setting the current target again is a no-op. `-o json` and the `balloon` block of `vm inspect` (running VMs with a balloon device only; absent, with `vmm_read_error` set, when the VMM cannot be read) report `target`, `actual` (bytes the guest has given the balloon so far) and `default` (the target a cold `vm start` or a new clone applies).

Firecracker takes the target in MiB, so cocoon rounds it down, and Firecracker reports no `actual` because cocoon does not enable its balloon statistics. Firecracker snapshots also skip the settle wait that Cloud Hypervisor captures make (see [Snapshots](snapshots.md)).

A VM without a balloon device (`--no-balloon` or `--windows`) refuses with `balloon resize unsupported`; a VM that is not running, or whose guest is paused (a migration or an interrupted capture), refuses with `vm not running` and stays paused. The target is runtime state: snapshots capture it, so `vm restore` and `vm migrate receive` come back with it, while `vm clone` starts the new VM at the create-time target, as a cold `vm stop` + `vm start` does.

## Resizing a Stopped VM

`cocoon vm resize VM [--cpu N] [--memory SIZE] [--storage SIZE]` changes the size a stopped VM boots at. Clone and restore cannot do this: they rebuild the guest from a snapshot's memory image, which fixes its vCPUs and memory. The new size takes effect at the next `vm start`, a cold boot from the VM's own disks, so guest memory is not kept. A restore from a snapshot taken before the resize brings that snapshot's size and disks back.

The VM must be stopped: a running VM, one still being created, and one whose last run has not settled (a record or a live VMM that still claims it as up) are refused. `vm stop` settles the first and the last; it refuses a VM that is still being created. The limits of `vm create` apply: at least 1 vCPU and no more than the host has, at least 512M of memory, and a `--cpu-burst-us` the VM keeps must still fit under the quota of the new vCPU count. On Cloud Hypervisor a NIC's queue pairs follow the vCPU count at the next boot. A NIC made at 1 vCPU has a single-queue TAP and stays single-queue, and a VM with a multi-queue NIC cannot go to 1 vCPU.

`--storage` grows the COW disk and never shrinks it. On an OCI VM cocoon grows the disk file and its ext4 filesystem (`e2fsck`, then `resize2fs`), so the guest sees the space at boot. On a cloud-image VM cocoon grows the qcow2's virtual size only, and the partition and filesystem are grown inside the guest: `growpart /dev/vda 1 && resize2fs /dev/vda1` on an Ubuntu image; on Windows see [Growing the Disk](windows.md#growing-the-disk). cloud-init does not do it, because the cidata disk is gone after the first boot. Data disks keep their size.

The disk grows before the record changes, so a resize that fails or is killed part-way leaves the old size recorded and is safe to run again. A disk that is already larger than the request is refused, so ask for at least its size. A cancel (Ctrl-C, SIGTERM) waits for `e2fsck` and `resize2fs` to finish instead of stopping them part-way. If the CLI is killed with SIGKILL while `e2fsck` or `resize2fs` runs, the VM stays locked until that tool exits, so the next `vm start` or `vm resize` waits for it. Metering closes the VM's storage interval at the old shape and opens one at the new shape, both with reason `resize`.

## PCI Transport (Firecracker)

Firecracker attaches virtio devices over MMIO by default (and adds `pci=off` to the guest command line itself). `--pci` on `vm run`/`vm create` starts Firecracker with `--enable-pci`, so the guest enumerates virtio-pci devices instead; this is the prerequisite for Firecracker device hot-plug (Developer Preview upstream). The transport is fixed for the VM's lifetime and travels with its snapshots: clones and restores relaunch on the transport the snapshot was taken with, and a snapshot cannot move between transports. The guest kernel needs `CONFIG_PCI`, `CONFIG_VIRTIO_PCI` and `CONFIG_ACPI`; distro kernels have both transports, while the sandbox guest kernel is built without `CONFIG_VIRTIO_MMIO`, so sandbox images can never use the MMIO transport (booting them on Firecracker at all is not validated yet). Cloud Hypervisor is always virtio-pci, so `--pci` is rejected there.

With `--pci`, `vm net`, `vm disk attach`/`detach`, clone `--nics` and clone `--data-disk` work as on Cloud Hypervisor; cocoon cannot tell a Firecracker build that plugs devices onto the root bus, so it prints the guest-side rescan/remove step after each change (see [Firecracker `--pci`](devices.md#firecracker---pci)). Unmount or down a device inside the guest before detaching it. Hot-attached disks show up as `/dev/vdX` (Firecracker has no virtio-blk serial) and, as on Cloud Hypervisor, block snapshot and hibernate until detached.

## Cloud-init & First Boot

Cloudimg VMs receive a NoCloud cidata disk (FAT12 with `CIDATA` volume label) containing:

- **meta-data**: instance ID and hostname
- **user-data**: `#cloud-config` with configurable user/password (`--user`/`--password`, defaults to `root`/`cocoon`)
- **network-config**: Netplan v2 format with MAC-matched ethernets, static IP/gateway/DNS per NIC
- **user-data write_files**: fallback `/etc/systemd/network/15-cocoon-id*.network` files matching current MAC (`MACAddress=`), used when netplan PERM-MAC matching cannot apply

The cidata disk is **automatically excluded on subsequent boots** — after the first successful start, the VM record is marked as `first_booted` and the cidata disk is no longer attached, preventing cloud-init from re-running.

Note: `--user`/`--password` only apply to **cloudimg** VMs (cloud-init). OCI VM images bake credentials at build time — every official Ubuntu and Debian image ships `openssh-server` enabled with `PermitRootLogin yes` and the default `root:cocoon` credentials. Host-to-guest control plane operations (kubectl exec, kubectl logs) prefer cocoon-agent over vsock; SSH stays available as the human-on-keyboard path.

## Data Disks

`--data-disk` attaches additional virtio-blk disks beyond the rootfs/COW. Cocoon manages each disk's lifecycle (sparse raw file under the VM's runDir, optional ext4 mkfs at create time, full participation in snapshot/clone/restore), so the user only chooses size, optional fstype/mount, and DirectIO policy.

```bash
# OCI + CH: two disks, mounted manually inside the guest
cocoon vm run --data-disk size=20G,name=db --data-disk size=50G,name=cache <oci-image>

# Cloudimg + CH: cloud-init writes /etc/fstab from the spec, disks auto-mount on boot
cocoon vm run --data-disk size=20G,name=db,mount=/mnt/db <cloudimg>

# Unformatted disk, guest is responsible for mkfs and mount
cocoon vm run --data-disk size=20G,name=raw,fstype=none <oci-image>
```

### Spec

`--data-disk` accepts comma-separated `key=value` pairs (repeatable):

| Key        | Default          | Notes |
| ---------- | ---------------- | ----- |
| `size`     | required         | Minimum 16 MiB; same spellings as `--memory` (`20G`, `20GiB`, `20Gi`, all binary) |
| `name`     | `dataN` (auto)   | 1-20 chars, `[a-z][a-z0-9_-]{0,19}`, `cocoon-` prefix reserved; auto-numbered names skip any explicit one already taken |
| `fstype`   | `ext4`           | `ext4` (cocoon mkfs's it) or `none` (guest must format); xfs is not supported |
| `mount`    | `/mnt/<name>`    | Cloudimg+CH only — emitted as a cloud-init `mounts:` row using `/dev/disk/by-id/virtio-<name>`. Pass `mount=` (empty) to skip auto-mount even when fstype is ext4. `fstype=none` requires `mount=`/empty |
| `directio` | `auto`           | `on` forces `direct=on`, `off` forces page-cache, `auto` inherits VM-level `--no-direct-io`. CH only — FC has no DirectIO knob and logs a warn |

### Per-Backend Behavior

| | Cloud Hypervisor | Firecracker |
|---|---|---|
| Guest device naming | `/dev/disk/by-id/virtio-<name>` (stable) and `/dev/vdX` | `/dev/vdX` only — FC has no virtio-blk serial field |
| Cloud-init `mounts:` auto-mount | Yes (cloudimg path) | N/A (FC has no cloudimg) |
| Per-disk DirectIO override | Yes | Ignored with warn |
| Snapshot/clone/restore | Yes — sidecar carries Role/MountPoint/FSType | Yes — sidecar in `cocoon.json` carries the same |

### Snapshot/Clone/Restore

Data disks are inherited 1:1: snapshot reflinks each `data-<name>.raw` into the snapshot tar, clone re-creates them under the new VM's runDir (and regenerates cidata so cloud-init re-mounts on the new identity), and restore rolls all data disks back to the snapshot timepoint along with the rootfs and memory state. Cloud Hypervisor clones can additionally CREATE fresh data disks at clone time via `--data-disk` (hot-added after restore — the snapshot's device tree itself cannot grow); clone-created disks are hot-added after cidata is regenerated, so that clone does not auto-mount them — `mount=` has no effect on it; mount them inside the guest. A clone of that clone inherits the disk like any other: its regenerated cidata lists the mount, which applies when the [post-clone guest setup](snapshots.md#post-clone-guest-setup) commands run. Removing inherited disks at clone time is not supported, and Firecracker clones accept `--data-disk` only from a `--pci` snapshot (MMIO cannot hot-plug).

Restore preflight verifies sidecar integrity, file presence (vmstate, memory, COW, every `data-*.raw` — presence, not size; `--from-dir` and `snapshot import` separately check the COW size against the envelope), per-index Path/RO agreement between the sidecar and CH config.json, Role/Serial agreement between the sidecar and the VM record, and on Firecracker that every COW and data disk is recorded at this VM's own path, all **before** killing the running VM, so a malformed or imported snapshot fails fast and leaves the live VM untouched.

## Status Monitoring

`cocoon vm status` provides real-time VM state monitoring with two modes:

```bash
# One-shot snapshot (default)
cocoon vm status

# Refresh mode — clears and redraws like `watch`
cocoon vm status --watch

# Event stream mode — appends state changes (for scripting / vk-cocoon)
cocoon vm status --event

# Filter specific VMs, custom poll interval
cocoon vm status --event -n 2 my-vm other-vm
```

State changes are detected via **fsnotify** on the meta store's directory (the sqlite database's directory, or the json index file's parent, since an atomic rename changes the file's inode; sub-second latency), with a configurable poll interval as fallback. Event mode emits `ADDED`, `MODIFIED`, and `DELETED` lines suitable for machine consumption.
