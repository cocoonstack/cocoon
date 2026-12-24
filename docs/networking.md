# Networking

CNI-backed TAP networking with TC redirect, bridge mode, and NIC hot-resize.

## Overview

Cocoon uses [CNI](https://www.cni.dev/) for VM networking. Each NIC is backed by a TAP device wired to the CNI veth via TC ingress redirect — no bridge sits in the data path.

### Architecture

```
Guest virtio-net  ←→  TAP (multi-queue)  ←TC redirect→  veth  ←→  CNI bridge/overlay
```

- **Multi-queue**: on Cloud Hypervisor each TAP device is created with one queue pair per boot vCPU (`num_queues = 2 × vCPU`), enabling per-CPU TX/RX rings for better throughput; Firecracker TAPs are always single queue-pair and ignore `--queue-size`. Ring depth per queue is configurable via `--queue-size` (default 512; larger values improve bulk download throughput, smaller values improve RPC latency)
- **Offload** (Cloud Hypervisor): TSO, UFO, and checksum offload are enabled on the virtio-net device; TAPs use `VNET_HDR` for GSO passthrough
- **MAC passthrough**: the guest NIC inherits the CNI veth's MAC address, satisfying anti-spoofing requirements of Cilium, Calico eBPF, and VPC ENI plugins
- **MTU sync**: TAP MTU is automatically synced to the veth to prevent silent large-packet drops in overlay or jumbo-frame setups
- **IPv4 only**: cocoon records the first IPv4 address from the CNI result, with its `ips[].gateway` or, when that is empty, the gateway of the result's IPv4 default route; IPv6-only plugin results are not persisted (a warning is logged and the NIC carries no network info)

### Options

- **Default**: 1 NIC with automatic IP assignment via CNI
- **No network**: `--nics 0` creates a VM with no network interfaces
- **Multi-NIC**: `--nics N` creates N interfaces; for cloudimg VMs all NICs are auto-configured via Netplan. OCI images built after v0.7.7 give every NIC its static address; older ones give it only to the last NIC (see [known issues](known-issues.md#oci-vm-multi-nic-kernel-ip-limitation))
- **Multi-network**: `--network <name>` selects a specific CNI conflist by name (e.g., `--network macvlan`); omitting uses the first conflist alphabetically. The network name is stored in the VM record for recovery after host reboot. Clone allows `--network` override; restore reuses the existing network.
- **Bridge mode**: `--bridge <device>` creates TAP devices directly on an existing Linux bridge (e.g., `--bridge cni0`), bypassing CNI and TC redirect. VMs get IP via DHCP from the bridge. Mutually exclusive with `--network`
- **DNS**: Use `--dns` (a global flag, default `8.8.8.8,1.1.1.1`) to set custom DNS servers, comma or semicolon separated; the direct-boot `ip=` line carries the first two

### Host Device Namespaces

Cocoon owns two host-wide name families that [GC](gc.md) sweeps by name: bridge-mode TAPs `bt<vmid8>-<nic>` in the host netns and per-VM CNI netns `cocoon-<vmid>` under `/var/run/netns` (the `rm<vmid8>-<nic>` TAPs a clone restore hands to CH are transient — CH destroys them itself and no sweep touches them). GC reclaims every entry in its families whose VM it does not know, so two installations sharing a host — a second `root_dir`, or a cocoon-derived runner such as cocoon-macos that provisions through cocoon's bridge/CNI backends — must live in different families, or each sweep tears down the other's live guests. Two cocoon roots also need a `run_dir`, a `log_dir` and a [`cgroup_parent`](cli.md) each: GC stops the VMM of every VM directory under `run_dir` that its own root does not know, and removes the directory with its disks. `net_scope` re-keys an installation: two alphanumerics (`mt` gives `mt<vmid8>-<nic>` and `mt-<vmid>`); the fixed length keeps distinct scopes from being prefixes of each other, and `bt` / `rm` are rejected because they alias the legacy and restore families. Change `net_scope` only on an installation with no VMs: existing devices keep their old names, a running VM's netns is recomputed under the new scope while the VMM stays in the old one, and the old netns and its IPAM leases fall out of the GC family.

### CNI Configuration

All `.conflist` files in `--cni-conf-dir` (default `/etc/cni/net.d`) are loaded at startup; a single unparsable `.conflist` disables CNI networking for every VM. Use `--network <name>` to select one by its `name` field; omitting defaults to the first file alphabetically. A typical bridge config:

```json
{
  "cniVersion": "1.0.0",
  "name": "cocoon",
  "plugins": [
    {
      "type": "bridge",
      "bridge": "cni0",
      "isGateway": true,
      "ipMasq": false,
      "ipam": {
        "type": "host-local",
        "subnet": "10.22.0.0/16",
        "routes": [{ "dst": "0.0.0.0/0" }]
      }
    }
  ]
}
```

Leave `ipMasq` off and masquerade the bridge subnet on the host once, for example `iptables -t nat -A POSTROUTING -s 10.22.0.0/16 ! -o cni0 -j MASQUERADE` (see [known issues](known-issues.md#bridge-plugin-ipmasq-leaks-a-masquerade-rule-per-vm)).

## NIC Hot-Resize (Cloud Hypervisor, or Firecracker with `--pci`)

`cocoon vm net --nics N VM` brings the running VM's NIC count to `N` (`--nics` is required). To add NICs, cocoon allocates new host TAP/CNI/bridge plumbing and hot-plugs a fresh NIC into the guest. To remove NICs, it pops from the tail (LIFO) via `vm.remove-device` and tears down the host plumbing.

```bash
# Add a second NIC (or any number).
cocoon vm net my-vm --nics 2

# Remove a NIC (LIFO from the tail).
cocoon vm net my-vm --nics 1
```

On NIC removal, cocoon waits for the guest to ACK B0EJ (CH polls `device_tree` until the device disappears) before tearing down the host TAP / veth / CNI lease. If the guest never ACKs within the 30s eject timeout, the command fails and leaves the cocoon record + host plumbing intact so the operator can quiesce the guest (driver unbind, NetworkManager removal, Windows NDIS halt) and retry; on Cloud Hypervisor the retry asks the guest to eject again, then reclaims the host side.

A removal or `vm rm` interrupted mid-teardown (crash, SIGKILL) leaves a recovery marker on the VM. The next `vm rm` or `vm net` on that VM first finishes the interrupted teardown exactly as recorded; rerunning the same command resumes it and completes, while a different intent is refused with a conflict error instead of guessed at — rerun the command in that case. `vm start` and `vm restore` finish an interrupted removal too, then rebuild every NIC the VM record still lists, so a removal interrupted before its record update comes back with the NIC; rerun `vm net` to remove it. On an interrupted `vm rm` they finish the delete instead. A hot removal killed after the device left the VMM and before the record update has no marker yet: `vm net` back to the old count reports success one NIC short, and `snapshot save` refuses until the record matches. Rerun the removal, or stop and start the VM.

A Firecracker build that plugs devices onto the root bus adds and drops them without telling the guest, and a build with PCIe root ports needs no step. On the root bus, after an add the guest runs `echo 1 > /sys/bus/pci/rescan`, after a remove it drops the stale node with `echo 1 > /sys/class/net/ethN/device/../remove`. cocoon cannot tell the builds apart, so after every Firecracker resize `cocoon vm net` prints the step for that direction, the rescan line after an add and one remove line per removed NIC (and returns them as `hints` with `--output json`); down the NIC inside the guest before reducing the count. MMIO Firecracker VMs are rejected.

Resize from zero is supported: under CNI, `--nics 0` still provisions a per-VM netns at boot, provided a conflist loads (CH lives in it from the start), so a later `cocoon vm net --nics N` hot-plugs into the same namespace. Bridge mode keeps CH in the host netns regardless of NIC count, so 0→N adds TAPs onto the configured bridge. The named path is created when the VM is created and rebuilt by `vm start`/`vm restore` only if it has gone missing (host reboot, manual `ip netns del`, or an entry left in its place that is not a mounted netns); if it is removed while the VM runs, see [known issues](known-issues.md#named-netns-path-removed-while-a-vm-runs).
