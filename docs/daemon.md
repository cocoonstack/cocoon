# Daemon

`cocoon daemon` is an optional resident supervisor for the VMs cocoon creates. Every
CLI verb keeps working with no daemon running; when one is running it adopts the
live VMM processes, notices exits as they happen, and converges metadata and host
networking instead of waiting for the next command to heal them.

## What it fixes

Without a supervisor, a VMM that exits outside `cocoon vm stop` leaves work
undone until something touches the VM again:

- the tc redirect on its now-idle TAP keeps storming softirqs, the condition
  behind the outage fixed for the normal stop path in #130;
- the compute interval stays open, so the metered stop time drifts;
- the record still reads `running`, and `list` can only render `stopped (stale)`;
- consumers that want lifecycle signals have to poll by exec'ing the CLI.

## Running it

```bash
cocoon daemon                          # adopt everything, reconcile every 5s
cocoon daemon --reconcile-interval 2s  # tighter full-pass floor
cocoon daemon --gc-interval 1h         # also sweep periodically (off by default)
cocoon daemon --no-api                 # supervision only, no socket
cocoon daemon --api-socket /run/cocoond.sock --api-socket-mode 0600
cocoon daemon --write-api              # also serve creates, changes and removals
cocoon daemon --shutdown-timeout 2m    # wait longer for requests in flight
```

One instance per root directory: a second one fails fast on
`<root-dir>/locks/daemon.lock` without touching any VM.

### systemd

```ini
[Unit]
Description=Cocoon VM supervisor
After=network.target

[Service]
ExecStart=/usr/local/bin/cocoon daemon
Restart=always
RestartSec=1
KillSignal=SIGTERM
KillMode=mixed
TimeoutStopSec=90
UMask=0022

[Install]
WantedBy=multi-user.target
```

Shutdown is clean: VMs keep running, and the next start re-adopts them. On
SIGTERM the daemon waits up to `--shutdown-timeout` (60s) for the API requests in
flight. A unit needs `KillMode=mixed`, so that the signal does not also reach the
tools those requests run, and a `TimeoutStopSec` above that wait.

With `--write-api` the daemon launches VMMs and the `vm reseed` child, and they
inherit its environment, working directory and umask, as a VMM the CLI launches
inherits those of the shell. Cocoon sets none of them: the unit does.
`UMask=0022` gives the files a VMM creates, such as its API socket, console log
and snapshot files, the permissions a root shell gives them.

### Metering ledger

The `file` backend writes one JSON object per line to
`<root-dir>/metering/ledger.jsonl`. Every record carries `kind`, `shape`, and
`emitted_at`; `vm_id`, `snapshot_id`, `source_snapshot_id`, `reason`, and
`hypervisor` are omitted when empty, as are the `shape` members `cpu`,
`mem_bytes`, and `storage_bytes`.

A snapshot's `storage_bytes` is the space its files allocate on disk, so the
holes of a sparse disk do not count. A VM's is its configured disk size.

```json
{"kind":"vm.compute.start","vm_id":"ABC123","reason":"boot","hypervisor":"cloud-hypervisor","shape":{"cpu":4,"mem_bytes":1073741824,"storage_bytes":10737418240},"emitted_at":"2026-05-20T01:02:03Z"}
```

`kind` is one of `vm.compute.start`, `vm.compute.stop`, `vm.storage.start`,
`vm.storage.stop`, `snap.storage.start`, `snap.storage.stop` — downstream pairs
each `*.start` with its `*.stop` by id. `reason` is one of `boot`, `restart`,
`clone`, `restore`, `migrate`, `resize`, `stop-user`, `stop-crash`, `vm-rm`, `snap-rm`.

One operational note: the daemon is the first long-lived writer of the metering
ledger, and the `file` backend holds that file open for its whole lifetime. If
you rotate `<root-dir>/metering/ledger.jsonl` out from under it, the daemon keeps
writing to the unlinked inode until it restarts. Either restart the daemon after
a rotation, or run the `meta` metering backend instead.

The `file` backend only ever appends: cocoon never rotates, truncates, or prunes
the ledger, so it grows without bound until an external rotation trims it.

Each entry is written after the state change it reports commits. A SIGKILL between the two loses that entry and a retry does not write it again, a power loss can lose the last entries written (the ledger is not fsynced), and a retried restore can repeat a stop, so downstream must tolerate an unpaired or repeated endpoint.

`--gc-interval` runs the same sweep as a bare `cocoon gc` — orphans and stale
records only. It never evicts healthy snapshots by access recency: the LRU policy
— including the `--snapshot-size` storage cap — comes from the `gc --snapshot*`
flags, which the daemon has no equivalent of, and nothing triggers a sweep on disk
pressure. Drive LRU eviction from a timer running
`cocoon gc --snapshot ...`; see [Garbage Collection](gc.md#snapshot-lru-eviction).

## How supervision works

Each pass — on a meta change event, or on the reconcile ticker — reads every
record once and applies the same idempotent rules:

| Record | Process | Action |
|---|---|---|
| `creating` | any | ownerless only if the ops lock is free; then run the stale-create cleanup at once, freeing the name |
| `running` | live | watch that exact process generation |
| committed, not `running`, not quarantined or mid-restore | live | repair to `running` under the lock, then watch it |
| `running`, or an open compute interval | dead | close the interval, mark `unexpected-exit`, quiesce the network |
| `quiesce_pending` | dead | retry the quiesce |
| unfinished delete tombstone | any | finish a delete whose tombstone reached the deleting phase, roll back one still leased — supervision starts deletes of its own, so it resumes them |

Exits are detected with `pidfd` + `epoll`, so the normal path costs no polling;
the ticker is the correctness floor for anything the watcher missed, including
exits that happened while the daemon was down.

Every mutation takes the same per-VM ops lock the CLI takes. A busy lock simply
defers the work to the next pass, so supervision never blocks a command and never
interleaves with one.

### What it will not do

The daemon reports an unexpected exit; it never restarts a VM. Restart is policy
and belongs to whatever runs on top of cocoon. It also refuses to guess a cause:
an adopted process cannot report why it died, so every exit outside a cocoon stop
is recorded as `unexpected-exit`.

If you do build a restart policy on top, trigger it on the `unexpected-exit`
transition rather than on your own kill. `cocoon vm start` issued in the same
instant a VMM is killed races that VMM's teardown and fails its launch timeout —
with or without a daemon. Waiting for the transition costs about 30ms and makes
the restart reliable. A guest that shuts down after its `no_escalate` stop timed
out also ends as `unexpected-exit`: skip a VM you asked to stop.

## Transition tracking

Supervision needs to tell a transition it has seen from one it has not, so every
committed transition after the `creating` placeholder stamps the record (the
placeholder itself is unstamped: generation 0, no reason, no timestamp):

- `transition_generation` — increments once per committed transition;
- `last_transition_reason` — `create` (written with the finished record, never
  on a `creating` placeholder), `boot`, `restart`, `clone`, `restore`,
  `stop-user`, `error`, or `unexpected-exit`;
- `last_transition_at`.

`cocoon vm inspect` shows all three.

For an exit the watcher saw, `stopped_at` is the moment it became readable. For
one discovered by a scan — during daemon downtime, say — it is detection time:
the daemon does not claim an exit time it cannot know.

## API

The daemon serves HTTP/JSON over `<run-dir>/cocoond.sock` (`0660`, in a directory
the daemon creates `0750` when absent — filesystem permissions are the authorization boundary).
`--api-socket` moves the socket, `--api-socket-mode` sets its permission bits
(octal with a leading `0`: `660` without it is read as decimal);
tighten the mode rather than widen it, since nothing else authenticates.
`--write-api` adds the [writes](#writes); anyone who can connect to the socket
can then do what root can, because requests name host paths.

```bash
curl --unix-socket /var/lib/cocoon/run/cocoond.sock http://localhost/v1/vms
curl --unix-socket /var/lib/cocoon/run/cocoond.sock -N http://localhost/v1/events
```

`{vm}` in a path is a full VM ID or an exact VM name, and `{id}` a full ID; ID
prefixes, which the CLI takes, are not accepted.

- `GET /healthz` — 200 while the loop is running and its last pass is recent;
  503 when a backend could not be scanned at all or the loop has stalled (no
  pass within 3 reconcile intervals), since that is the case where restarting
  the daemon might help, and also until the first pass finishes. VMs the pass
  could not converge are reported as a `degraded` count instead — a single VM
  nobody can converge must not put a working daemon into a restart loop.
- `GET /v1/info` — `{version, revision, write_api}`.
- `GET /v1/vms` — every supervised VM: persisted state, transition triple, current
  liveness, watched pid. `?view=full` reads the store at request time and answers
  `{"vms": [...]}` with the items `cocoon vm list -o json` prints.
- `GET /v1/vms/{vm}` — what `cocoon vm inspect` prints.
- `GET /v1/snapshots` (filters `?vm=`, `?name=`) — `{"snapshots": [...]}` with the
  items `cocoon snapshot list -o json` prints.
- `GET /v1/snapshots/{id}` — what `cocoon snapshot inspect` prints.
- `GET /v1/images` (filter `?ref=`) — `{"images": [...]}` with the items
  `cocoon image list -o json` prints.
- `GET /v1/images/{id}` — what `cocoon image inspect` prints.
- `GET /v1/events` — SSE. Opens with a `sync` snapshot, then streams `change`
  events whose `type` is `ADDED`, `MODIFIED` or `DELETED`. It carries a VM's
  state, not its configuration: after a resize, a `vm cgroup`, `vm net` or
  `vm balloon`, read the VM.

The stream is a hint, not a log: it replays nothing, and the daemon closes the
stream of a reader that falls 128 events behind. After a reconnect, compare each
VM's `transition_generation` against the last one you handled — a generation you
have not seen whose state is `stopped` and whose reason is `unexpected-exit` is a
crash you missed. A `MODIFIED` can repeat a generation: `live` and the
quiesce-pending flag change without bumping it.

### Writes

Each write does what the CLI verb beside it does:

| Request | Verb |
|---|---|
| `POST /v1/vms` | `vm create` |
| `DELETE /v1/vms/{vm}` | `vm rm` |
| `POST /v1/vms/{vm}/{verb}` | `vm {verb}`, one of `start`, `stop`, `resize`, `balloon`, `cgroup`, `net`, `hibernate`, `restore`, `reconcile-stale-create` |
| `POST /v1/vms/{vm}/fs`, `DELETE /v1/vms/{vm}/fs/{tag}` | `vm fs attach`, `vm fs detach` |
| `POST /v1/vms/{vm}/disks`, `DELETE /v1/vms/{vm}/disks/{name}` | `vm disk attach`, `vm disk detach` |
| `POST /v1/vms/{vm}/devices`, `DELETE /v1/vms/{vm}/devices/{id}` | `vm device attach`, `vm device detach` |
| `POST /v1/vms/{vm}/snapshots` | `snapshot save` |
| `DELETE /v1/snapshots/{id}` | `snapshot rm` |
| `POST /v1/snapshots/{id}/clone` | `vm clone` |
| `POST /v1/images`, `DELETE /v1/images/{id}` | `image pull`, `image rm` |

The body is JSON. Its fields are the verb's flags with `_` for `-`, memory and
disk sizes in bytes, and a field left out takes the flag's default; the
positional argument is `image` for a create, `snapshot` (an ID) for a restore and
`ref` for a pull. The exceptions are:

- `start` on a create also starts the VM, as `vm run` does;
- `hypervisor` on a create, in place of `--fc`, is `cloud-hypervisor` or
  `firecracker`; left out, it is the configured backend;
- `data_disks` is a list of `{name, size, fstype, mount_point, direct_io}`;
- `direct_io`, on a data disk and a disk attach, is true, false or null for auto;
- `from_snapshot` is a snapshot ID; `--from-dir`, and the `--force` of a restore
  that goes with it, have no field;
- a stop takes `timeout_seconds` and, as `vm stop --no-escalate`, `no_escalate`;
- a resize keeps the current value of a field that is 0, as of one left out;
- a balloon takes `target`, a string with the SIZE of `vm balloon`, such as
  `"50%"` or `"2G"`;
- `force` of `vm rm` is a query parameter, `?force=true`.

An unknown field is refused. Creating a VM, a clone or a snapshot, hibernate
included, requires a `name`.

A write that creates or attaches something answers 201, a `DELETE` 204, and any
other, `net` and a pull included, 200. The answer is the JSON the verb prints
under `-o json`, except that start and stop answer the VM and a pull the one
image.

A pull takes registry credentials and proxy settings from the daemon's
environment.

### Errors and retries

An error answers `{"error": "<message>"}`. 400 also covers an operation the VM's
backend does not support, and 409 every conflict with the current state: a name
taken, something already attached, a state that does not allow the operation. A
busy meta store answers 503 with `Retry-After`, a full one 507.

A stop with `no_escalate` of a VM still running at the timeout answers 409 and
leaves it running.

`GET /v1/vms/{vm}` still answers 200 when cocoon cannot read the VMM of a
running VM, and so does a start that succeeded: the VM then has neither
`attached_devices` nor `balloon`, and `vmm_read_error` holds the reason. A block
missing without `vmm_read_error` means none. The read waits up to the 30 s VMM
client timeout.

A request runs to completion even when its client disconnects. After a lost
answer, read the resource before retrying: a repeated restore applies the
snapshot again and discards what the guest did since. Creating again under a
taken name answers 409.

Two writes can answer an error after the VM exists: a create with `start`
whose start fails, and a clone that changes the snapshot's NIC count
(Firecracker `--pci`) and fails the NIC resize. Both messages name the VM. Read
it with `GET /v1/vms/{vm}` before the next step: the start may have left the
VMM running, and the resize may have changed some NICs.
`POST /v1/vms/{vm}/start` and `POST /v1/vms/{vm}/net` finish each operation.
