# Nixmox Daemon Architecture

How the daemon is structured to meet [requirements.md](requirements.md). Deferred security
work is in [future.md](future.md).

## Principles

1. **Records are the truth, events are only signals.** A watch event wakes a component for a key;
   the component reads the current record and acts on that, never on the event payload alone.
2. **One writer per mutable record.** Host-scoped records are written by that host. Cluster-scoped
   records are written by the host holding the NATS metadata leader. Create-once records may be
   created by anyone, because a second create fails.
3. **Desired and observed are separate records** wherever one party asks and another carries it out.
   Observed state is re-read from reality, never remembered.
4. **Components talk only through records.** There are no direct calls, channels or shared caches
   between features.
5. **Everything that runs is a component**, started and stopped by one supervisor based on a small
   daemon `State`.
6. **Failures stay local.** A component that errors or panics is restarted on its own; the rest of
   the daemon keeps running.

```mermaid
flowchart LR
  UI["cli / tui / gui"] -- "http / sse" --> API
  subgraph D["daemon (each host)"]
    API["api (always)"]
    SUP["supervisor + State"]
    HC["joined components<br/>natsctl, tasks/host, cache, telemetry…"]
    LC["leader components<br/>tasks/cluster, replication, cleanup, gitpoll…"]
  end
  subgraph N["NATS JetStream (member-stable servers + bootstrap)"]
    CR["cluster-scoped records<br/>cluster, members, removals…"]
    HR["host-scoped records<br/>hosts, tasks.&lt;host&gt;, discovery…"]
    LS["streams / pub-sub<br/>logs, telemetry, progress"]
  end
  API -- "create tasks, write intents" --> N
  LC -- "writes (CAS)" --> CR
  CR -- "watch" --> HC
  HC -- "writes own" --> HR
  HR -- "watch / await" --> LC
  HC -- "publish" --> LS
  D <-- "http: enrollment, cache, force removal<br/>udp: discovery" --> OTHER["other daemons"]
```

## Ownership

| Scope | Writer | Examples |
|---|---|---|
| Cluster | the daemon hosting the current JetStream metadata leader (a primary or bootstrap server) | cluster identity, `cluster/bootstrap`, `members`, removals, enrollment admission, cluster tasks, repo status, recipe sync |
| Host | that host's daemon | `hosts/<self>`, its host tasks, discovery observations, local persisted state |
| User intent | the API on whichever daemon received the request; compare-and-swap (CAS) on updates | new tasks, `taskctl`, enrollment requests and decisions, tracked repo settings |
| Create-once | anyone; `Create` fails if the key exists | recipe and configuration versions, task records at creation |

Each host keeps a local read-only copy of the cluster id and its own status so that it can reconnect and
pick its services after a restart. The copy is updated from NATS and is never a second source of truth.

## Data model

### Buckets

Each bucket is one instance of a generic typed store, `store.Store[T]`, and declares its own settings.

| Bucket | Key | Writer | Contents |
|---|---|---|---|
| `cluster` | `identity`, `bootstrap` | leader | id, name, creator; bootstrap intent |
| `members` | `<nodeId>` | leader | **desired**: status, transition, which servers should run |
| `hosts` | `<nodeId>` | that host | **observed**: environment, endpoints, daemon version, NATS server state, component health |
| `tasks` | `<hostId>.<taskId>` or `cluster.<taskId>` | creator once, then the runner | task record |
| `taskctl` | `<taskId>` | API (CAS) | cancel and approve requests |
| `outputs` | `<outputId>` | task runner | review outputs such as deployment diffs |
| `enrollment-requests` | `<id>` | API (CAS) | **desired**: initiator, endpoint or discovery id, contact node, decision |
| `enrollments` | `<id>` | contact host | **observed**: HTTP progress, joining node identity, completion |
| `removals` | `<nodeId>` | leader | force-removal records |
| `repos` | `<id>` | API (CAS) | **desired**: url, ref, rootDir |
| `repo-status` | `<id>` | leader (gitpoll) | **observed**: sha, fetchedAt, error |
| `recipes` | `<id>.<version>` | create-once | immutable recipe versions |
| `configurations` | `<id>.<version>` | create-once | immutable configuration versions |
| `discovery` | `<observer>.<advertId>` | observing host | received broadcasts, short TTL |

```go
var Buckets = []BucketSpec{
    {Name: "cluster", Critical: true},
    {Name: "members", Critical: true},
    {Name: "tasks", History: 1, TTL: 30 * 24 * time.Hour},
    {Name: "discovery", TTL: 5 * time.Minute},
    // ...
}
```

Cluster creation creates every bucket in `Buckets`. The leader's replication component sets
replicas from the member-stable count and `Critical` (R2, R3, or R5 for critical buckets).

Not everything is a bucket:

| Data | Primitive |
|---|---|
| task logs | stream `LOGS`, subject `logs.<taskId>`, 5 day max age, full replay |
| telemetry, build progress | plain pub/sub `telemetry.<hostId>`, `progress.<taskId>`, latest value only |

### Desired and observed

Split a record only when one party asks and another carries it out, possibly later and possibly
failing partway. Immutable data, facts and pure observations are not split.

Observed state names the revision of the desired record it answers, so "done" cannot be confused
with an earlier request:

```yaml
# cluster/bootstrap                    (writer: leader)   KV revision 42
owner: node2
next: node1
retire: false

# members/node3                        (writer: leader)
nodeId: node3
name: oak
status: member-stable
transition: null          # promoting | demoting | removing | shutting-down
servers:
  primary: true

# hosts/node1                          (writer: node1)
nodeId: node1
environment: installed
endpoints: [...]
daemon: {version: "0.1.0", startedAt: "...", updateReady: false}
bootstrapOwner: true
nats:
  primary:   {state: healthy, server: node1, forRevision: 40}
  bootstrap: {state: healthy, server: bootstrap-node1-<uuid>, forRevision: 42}
components:
  telemetry: {state: restarting, restarts: 4, lastError: "..."}
```

A request is done when `forRevision >= desired revision` and the state matches.

## Components

### Daemon state

```go
type State struct {
    Joined      bool   // in a cluster, NATS client connected, stores open
    Stable      bool   // persisted status == member-stable
    Leader      bool   // a local server holds JetStream metadata leadership
    Environment string // installed | installer
}
```

- `Joined` is set by the join process once the connection and stores are open, and cleared only on
  removal or destruction. A temporary NATS disconnect does not clear it.
- `Stable` and `Environment` come from local persisted state, kept in sync by `members/mirror`.
- `Leader` comes from the `leadership` component.

### Component

```go
type Component struct {
    Name string
    When func(State) bool                         // nil = always
    Run  func(ctx context.Context, d *Deps) error // blocks until ctx is cancelled
}

type Deps struct { // shared handles; valid while Joined
    HostID string
    NC     *nats.Conn
    Stores *store.Stores
    Log    *slog.Logger
}
```

The supervisor starts every component whose `When` becomes true and cancels every component whose
`When` becomes false. That is the only lifecycle logic. Stopping always means cancelling the context.

**Choose `When` from what a component needs to exist (a connection, leadership), not from membership
status.** `natsctl` and `leadership` run on every joined host, because during a promotion the new server
starts, and can even win the leader election, before its status changes to member-stable.

### Building blocks for `Run`

| Helper | Use | Example |
|---|---|---|
| `ctl.Run(name, reconcile, sources...)` | react to record changes | `natsctl`, `cache/peers`, task runners |
| `loop.Every(interval, fn)` | periodic work | telemetry, gitpoll, discovery broadcast |
| plain function | anything that blocks | HTTP server, UDP listener, leadership watcher |
| `safe.Group` | goroutines inside a component | discovery broadcaster + listener |

### Reactive controllers

```go
type Reconciler interface {
    // Read desired, inspect reality, act if they differ, write observed.
    // Error => requeue the key with backoff.
    Reconcile(ctx context.Context, key string) error
}

ctl.Run("natsctl", r,
    ctl.Watch(stores.Members, self, ctl.ToKey("servers")),
    ctl.Watch(stores.Cluster, "bootstrap", ctl.ToKey("servers")),
    ctl.Local(natsrv.Events, ctl.ToKey("servers")), // local server ready/shutdown callbacks
    ctl.Resync(2*time.Minute),
)
```

- The queue is a **set of keys**, not a log. A key already queued is not queued again, so bursts
  collapse into one reconcile on the latest state.
- Sources map events to keys. Mapping many events to one key (`"peers"`, `"servers"`) gives one
  rebuild per burst.
- A new KV watch replays every current value, so startup and reconnects re-queue everything.
- **Resync** re-queues every known key at a fixed interval with jitter. It is a safety net for missed
  events, crashes between acting and writing, and drift outside NATS (a local server dying). It runs on a
  fixed interval, not an idle timer, so busy controllers still resync. It costs little because reconcile
  returns early when desired and observed already match, and it must re-inspect reality, not only compare records.

| Component | Resync |
|---|---|
| `natsctl`, `cache/peers` | 1–2 min |
| task runners | 5 min |
| `replication` | 5 min |
| discovery, telemetry | none (already on timers) |

### Component catalog

| When | Component | Kind | Responsibility |
|---|---|---|---|
| always | `api` | plain | HTTP API, browser serve, `/health`, Wi-Fi utility, internal daemon routes |
| always | `localstate` | plain | persisted node state, resume task ids |
| !joined | `discovery/unjoined` | plain + loop | node broadcast, in-memory listener records |
| joined | `discovery/joined` | plain + loop | cluster broadcast, listener records in NATS |
| joined | `members/mirror` | ctl | copies `members/<self>` into local persisted state |
| joined | `hosts/reporter` | ctl + loop | writes `hosts/<self>` endpoints, version, component health |
| joined | `natsctl` | ctl | makes local primary/bootstrap servers match `members/<self>` and `cluster/bootstrap` |
| joined | `leadership` | plain | sets `State.Leader` from local servers and leader-change advisories |
| joined | `tasks/host` | ctl | runs host tasks for this host |
| joined | `telemetry` | loop ×2 | 2s and 60s metrics over OTLP |
| joined | `cache/peers` | ctl | cache peer list from `members` |
| joined | `enrollment/contact` | ctl | enrollments where this host is the contact: HTTP add and confirm |
| leader | `tasks/cluster` | ctl | runs cluster tasks in order |
| leader | `enrollment/admission` | ctl | approved enrollment with known identity → `members/<node>` |
| leader | `replication` | ctl | replicas and placement per bucket |
| leader | `cleanup` | ctl + loop | global task cleanup: `unknown` after 30 min offline |
| leader | `gitpoll` | loop | fetches repos, writes `repo-status` |
| leader | `recipes/sync` | ctl | new repo sha → new recipe version |

### Example: discovery

Two components share one package instead of one component switching modes:

```go
func Components() []daemon.Component {
    return []daemon.Component{
        {Name: "discovery/unjoined", When: notJoined, Run: run(nodeAdvert, memorySink)},
        {Name: "discovery/joined", When: joined, Run: run(clusterAdvert, natsSink)},
    }
}

func run(advert advertFn, sink sinkFn) daemon.RunFunc {
    return func(ctx context.Context, d *daemon.Deps) error {
        conn, err := listenUDP(ctx, port) // closed when ctx is cancelled
        if err != nil {
            return err
        }
        g, ctx := safe.WithContext(ctx)
        g.Go(func() error { return loop.Every(5*time.Second, broadcast(conn, advert))(ctx, d) })
        g.Go(func() error { return receive(ctx, conn, sink) }) // blocking reads
        return g.Wait()
    }
}
```

When the host joins, the supervisor cancels `discovery/unjoined` and starts `discovery/joined`.

## Tasks

Task handlers are not components. They plug into a task runner that is.

```go
type Handler interface {
    Type() string
    Scope() Scope // HostScope | ClusterScope
    Run(ctx context.Context, t *TaskRun) error
}

type TaskRun struct {
    Task *records.Task
    Log  *slog.Logger // streamed to logs.<taskId>
}

func (r *TaskRun) Checkpoint(ctx context.Context, key string, v any) error // persists into task.context
func (r *TaskRun) Progress(v any)                                         // progress.<taskId>, latest wins
func (r *TaskRun) AwaitReview(ctx context.Context, output any) error      // manual-review until approved
func (r *TaskRun) SpawnChild(ctx context.Context, t records.Task) (string, error)
func (r *TaskRun) AwaitTask(ctx context.Context, id string) (*records.Task, error)
func (r *TaskRun) AwaitHosts(ctx context.Context, ok func(map[string]records.Host) bool) error
```

One runner implementation runs twice:

| Runner | When | Watches | Notes |
|---|---|---|---|
| `tasks/host` | joined | `tasks.<self>.>`, `taskctl` | build, deploy, rollback, power, install, media, one-off host steps |
| `tasks/cluster` | leader | `tasks.cluster.>`, `taskctl` | promote, demote, remove, destroy; runs tasks one at a time, oldest first |

Runner behaviour for one task key:
1. **Queued:** dependencies (`afterSuccessOfTaskIds`) met and local resources free → mark running, start the handler.
2. **Running with no local goroutine** (daemon restart or leader change): persisted → resume from
   checkpoints; otherwise mark `unknown`. Cluster tasks first take over `executor` with CAS.
3. **Cancel requested** in `taskctl` → cancel the handler's context.
4. **Handler returns** → succeeded or failed; panics become failures.

Locks:
- Host resources (`host:node1:system`) are in-memory, because only that host runs its host tasks.
- Cluster tasks need no lock: the leader runs them one at a time, which replaces "queued one at a time
  across the cluster".

Two ways for a cluster task to get work done on a host:
- **Intents** for steady state, for example `members/node3.servers.primary: true`. The host's controller
  converges, and resync repairs drift.
- **Child tasks** for one-off actions with a result, for example `verify-routes`.

Retry is an API call that creates a new task with `retryOfTaskId`.

## Leadership

- `leadership` checks the local servers with `JetStreamIsLeader()` (primary and bootstrap) and reacts to
  metadata leader-change advisories on the system account.
- Gaining leadership sets `State.Leader`; the supervisor starts the leader components.
- Losing it cancels them; handlers stop at their next step.
- The new leader's cluster runner takes over running tasks (`executor` CAS) and resumes from checkpoints.
- **Before stopping a server that holds leadership**, a handler requests
  `$JS.API.META.LEADER.STEPDOWN` and returns. The new leader resumes the task.
- A stale leader may still write once before it notices. Every cluster write is CAS on the revision it
  read, leadership is checked before each step, and steps are idempotent.
- Without quorum there is no leader and cluster tasks wait. Disaster recovery (metadata rescue) is the
  deliberate exception.

## Bootstrap handover

```go
// Eligible: member-stable, transition == nil, connection current, not excluded.
// Highest node id wins. Used by cluster handlers at runtime and by the daemon at startup.
func Elect(members []records.Member, hosts []records.Host, exclude ...string) (string, bool)
```

Election is a calculation the leader runs inside a cluster task, never a vote and never run by hosts on
their own. The leader writes the result; each host's `natsctl` reacts.

`natsctl` rules for the bootstrap:

| It sees | It does |
|---|---|
| `owner == me` or `next == me`, and the local bootstrap is stopped | start it, wait for HealthZ, write `healthy` with `forRevision`, set `bootstrapOwner`, persist |
| `owner != me` and `next != me`, and the local bootstrap is running | remove its metadata peer, stop, wipe, write `stopped` |
| `retire == true` and `owner == me` | same as above |

**Make before break:** the leader writes `next`, waits for the new server to report healthy for that
revision, and only then flips `owner`. The old owner's stop is triggered by the owner flip, so it cannot
happen before the new server is up. If the new server never becomes healthy, the leader writes
`next: null` back, the half-started server is torn down, and the task fails with the old owner intact.

### Promote to 3 member-stable

Start: node1 and node2 are member-stable, node3 is a member, the bootstrap runs on node2, node1 is
leader. Metadata peers: `node1, node2, boot-node2` (quorum 2).

| # | Who | Action | Peers |
|---|---|---|---|
| 1 | API | create `tasks/cluster.promote1` | 3 |
| 2 | leader | child task `verify-routes` on node3; await | |
| 3 | leader | `members/node3`: `transition: promoting`, `servers.primary: true` (rev r1) | |
| 4 | node3 `natsctl` | start primary, wait for HealthZ, write `primary: healthy, forRevision: r1` | 4 (quorum 3) |
| 5 | leader | await → `members/node3`: `status: member-stable`, `transition: null` | |
| 6 | leader | count is 3: placement on `primary` tag at R3; await every stream off `boot-node2` | |
| 7 | leader | if `boot-node2` holds leadership, step down; `cluster/bootstrap`: `retire: true` (rev r2) | |
| 8 | node2 `natsctl` | retire `boot-node2`, write `bootstrap: stopped, forRevision: r2` | 3 (quorum 2) |
| 9 | leader | await → `cluster/bootstrap`: `owner: null, retire: false`; task succeeded | |

### Demote from 3 member-stable

Start: node1, node2 and node3 are member-stable, no bootstrap, node1 is leader. Peers: 3 (quorum 2).

| # | Who | Action | Peers |
|---|---|---|---|
| 1 | API | create `tasks/cluster.demote1` for node3 | 3 |
| 2 | leader | `members/node3`: `transition: demoting` (node3 is no longer eligible) | |
| 3 | leader | future count is 2: `Elect(exclude node3)` → node2 | |
| 4 | leader | `cluster/bootstrap`: `next: node2` (rev r1) **make** | |
| 5 | node2 `natsctl` | start `boot-node2`, wait for HealthZ, write `healthy, forRevision: r1` | 4 (quorum 3) |
| 6 | leader | await → `cluster/bootstrap`: `owner: node2, next: null` | |
| 7 | leader | placement excludes node3 at R3; await every stream off node3 | |
| 8 | leader | if node3 holds leadership, step down (the new leader resumes from here) | |
| 9 | leader | `members/node3`: `servers.primary: false` (rev r3) **break** | |
| 10 | node3 `natsctl` | point client at node1/node2, remove its metadata peer, stop primary, write `stopped, forRevision: r3` | 3 (quorum 2) |
| 11 | leader | await → `members/node3`: `status: member, transition: null`; task succeeded | |

### Demote the bootstrap owner

Start: node1 and node2 are member-stable, `boot-node2` is running, node2 is demoted.

1. `Elect(exclude node2)` → node1. `cluster/bootstrap`: `owner: node2, next: node1`. node2 keeps its
   bootstrap because `owner == me` still holds.
2. node1 starts `boot-node1`. Two bootstraps exist briefly: 4 peers.
3. Await `boot-node1` healthy for that revision → `owner: node1, next: null`.
4. node2's `natsctl` now sees `owner != me && next != me` and retires `boot-node2`.
5. Evacuate and stop node2's primary as in steps 7–10 above. End: node1 + `boot-node1`.

Power tasks (shutdown, reboot, daemon restart) on member-stable hosts reuse `Elect` and the same
make-before-break steps.

## Failure isolation

```go
func runSafely(ctx context.Context, c Component, d *Deps) (err error) {
    defer func() {
        if r := recover(); r != nil {
            err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
        }
    }()
    return c.Run(ctx, d)
}
```

| Boundary | Isolation |
|---|---|
| component | supervisor recovers panics and restarts with backoff (1s to 1 min cap, reset after 5 min healthy); never gives up |
| one controller key | `ctl` recovers per `Reconcile`, applies a timeout, and requeues that key with backoff |
| one task | runner recovers and marks the task `failed` |
| one HTTP request | Gin `Recovery()` |
| goroutines inside a component | `safe.Group` only; no bare `go func()` in feature code |
| nix, disko, git | separate OS processes |

Rules:
- Components never exit on a transient error. They retry inside `Run`, or return an error and let the
  supervisor restart them.
- A component that does not exit within 10s of cancellation is logged and abandoned.
- Component state (running, restarting, restart count, last error) is shown in `/health` and in `hosts/<self>`.
- Process-level failures that `recover` cannot catch (concurrent map writes, out of memory, `os.Exit`)
  are handled by systemd `Restart=always`; persisted tasks and resync rebuild the rest. Tests run with `-race`.

## Package layout

```
internal/
  daemon/      State, Component, Deps, supervisor
  ctl/         Run, Watch, Local, Resync, keyed queue, backoff
  loop/        Every
  safe/        Group (errgroup with panic recovery)
  store/       generic typed KV, bucket specs
  records/     structs and key builders
  tasks/       runner (host and cluster), TaskRun, handler registry
  natsrv/      embedded server start, stop, health; no business logic

  features/
    discovery/   Components()
    enrollment/  Components() [contact, admission]
    membership/  Components() [mirror], Handlers() [promote, demote, remove, destroy]
    bootstrap/   Elect() and handover steps used by membership and power handlers
    natsctl/     Components()
    leadership/  Components()
    hosts/       Components() [reporter]
    cache/       Components()
    telemetry/   Components()
    gitops/      Components() [gitpoll, recipes/sync], Handlers() [publish]
    deploy/      Handlers() [build, deploy, rollback]
    power/       Handlers() [reboot, shutdown, daemon-restart]
    install/     Handlers() [launch-installer, fresh-deployment, boot-media]
    cleanup/     Components()
    replication/ Components()
```

```go
d := daemon.New(cfg)
for _, f := range []daemon.Feature{discovery.F, enrollment.F, membership.F, natsctl.F,
    leadership.F, hosts.F, cache.F, telemetry.F, gitops.F, deploy.F, power.F,
    install.F, cleanup.F, replication.F} {
    d.Add(f.Components()...)
    d.Tasks.Register(f.Handlers()...)
}
d.Run(ctx)
```

## Open items to verify

1. **Peer removal order.** requirements.md says to remove a server's metadata peer before stopping it.
   A removed server that is still running may try to rejoin. Test both orders with embedded servers.
2. **Leader advisory subject.** Confirm the metadata leader-elected advisory subject for the pinned
   nats-server version.
3. **Placement tags.** Primary and bootstrap servers carry `primary` and `bootstrap` tags from the start,
   so replicas can be moved off a bootstrap reliably.
4. **requirements.md alignment.** Still to update: the `members`/`hosts` split, the split enrollment and
   repo records, the Daemon Handling wording on resync, and "queued one at a time" becoming "run in order by
   the metadata leader".
