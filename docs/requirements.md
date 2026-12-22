# Nixmox Requirements guide

Deferred requirements (TLS, enrollment trust, secrets/credentials) live in [future.md](future.md).

## membership

Status
- unjoined: hosts not in a cluster but running nixmox
- member: hosts in a cluster; they connect as NATS clients and host a cache peer
- member-stable: members that also run NATS/JetStream servers and replicas; meant for hosts that are reliably available

Unless a specific status is named, "members" means both member and member-stable hosts.
Only member-stable hosts carry server, replica, and quorum responsibilities. A member can sleep
or disconnect without changing server membership. Sleeping does not change either status.
Hosts become members as soon as they join.
The host that starts the cluster is member-stable automatically.
The last member-stable host cannot be removed or demoted unless another member-stable host exists or the cluster is destroyed.
Membership status persists across daemon restarts so the node knows which services to start.

**Membership Record**<br>
Location: NATS
```yaml
nodeId: node1
name: cedar
clusterId: cluster1
status: member-stable # member or member-stable
environment: installed # installed or installer; independent of membership status.
configurationId: cedar-uuid
configurationVersion: 1
bootstrapOwner: true
daemon:
  version: "0.1.0"
  startedAt: "2026-10-29T18:00:00Z"
  updateReady: true
  availableVersion: "0.2.0"
```

## cluster creation
- clusters can be created from any interface once the nixmox service is running
- unjoined hosts can join an existing cluster or create a new one
- clusters are created by unjoined hosts
- clusters are assigned a name and a persistent id
- the cluster creator is automatically member-stable
- the creator starts the first NATS JetStream server and the bootstrap JetStream server

**Cluster identity record**<br>
Location: NATS
```yaml
id: cluster1
name: homelab
createdByNodeId: node1
```

## cluster destruction
- to destroy a cluster, all other members must be removed until only the last member-stable host remains.
- cluster destruction can then be performed and requires confirmation from the user.
- after destruction the last member becomes unjoined and all NATS servers shut down

## node init
- when nixmox starts for the first time, it generates a unique node id that persists
- it does not start a NATS JetStream server

**node persistent state record**<br>
Location: Local host (persistent)
```yaml
nodeId: node1
name: cedar
clusterId: null
status: unjoined
environment: installed
resumeTaskIds: [] # Persist reboot, daemon-restart, launch, or install task IDs before transition.
```

## node promotion
- promotion from member to member-stable is an explicit choice, never automatic
- verify a direct route to every existing member-stable host over an available LAN or overlay network
- start the node's NATS/JetStream server and wait for it to join the cluster
- connect the node's NATS client to its embedded server
- update replication and bootstrap placement using the new member-stable count
- cache hosting is not affected
- persist member-stable status

**Node promotion task (base task specialization)**<br>
Location: NATS
```yaml
id: promote1
tasktype: node-promotion
hostId: node1 # Member coordinating the transition for node2.
status: succeeded
concurrency:
  exclusiveResources: ["cluster:cluster1:membership", "host:node2:system"]
inputs:
  nodeId: node2
  toStatus: member-stable
  force: false
context:
  previousStatus: member
result:
  membershipStatus: member-stable
```

## node demotion
- demotion goes from member-stable to member
- the last member-stable host cannot be demoted
- if the demotion requires a bootstrap server, a surviving member-stable host starts it and waits for it to become healthy before continuing
- if the demoted node hosts the bootstrap server, transfer bootstrap ownership to a surviving member-stable host first
- move replicas off the node and remove its JetStream server from metadata membership before stopping it
- update replication based on the future member-stable count
- connect the node's NATS client to a surviving member-stable host and stop its embedded server
- keep cache hosting and cache peer membership
- persist member status

**Node demotion task (base task specialization)**<br>
Location: NATS
```yaml
id: demote1
tasktype: node-demotion
hostId: node1 # Remains a member while node2 is demoted.
status: succeeded
concurrency:
  exclusiveResources: ["cluster:cluster1:membership", "host:node2:system"]
inputs:
  nodeId: node2
  toStatus: member
  force: false
context:
  previousStatus: member-stable
result:
  membershipStatus: member
```

## node removal
- removal is a task coordinated by a surviving member
- removing an online member-stable host follows the server demotion procedure: bootstrap transfer, replica evacuation, and metadata peer removal
- the node is removed from the cache peer list
- the last member-stable host cannot be removed unless another member-stable host exists or the cluster is destroyed
- normal removal contacts the node; force removal works when the node is offline
- the removed node's membership record is deleted and the node becomes unjoined

**Node removal task (base task specialization)**<br>
Location: NATS
```yaml
id: remove1
tasktype: node-removal
hostId: node1 # Surviving member, not the node being removed.
status: succeeded
concurrency:
  exclusiveResources: ["cluster:cluster1:membership", "host:node2:system"]
inputs:
  nodeId: node2
  force: false
context:
  previousStatus: member
result:
  membershipStatus: unjoined
```

## forced membership actions
- hosts can be forced to promote to member-stable or forced to demote to member
- force demotion cannot happen on the last member-stable host
- promotion, demotion, and removal tasks are queued one at a time across the cluster to avoid race conditions
- these actions are not a recommended path; they exist for testing and fallback scenarios.

### force removal
- hosts can also be force removed from the cluster when they are no longer online
- a removal record is kept in NATS for each force-removed node
- if a force-removed host comes online and fails to connect, it queries a force removal HTTP endpoint
- the endpoint responds if the host was removed, and the node changes its state to unjoined
- a removal record can be deleted to let the node rejoin the cluster

**Force-removal task (base task specialization)**<br>
Location: NATS
```yaml
id: remove2
tasktype: node-removal
hostId: node1 # Surviving member; node2 is offline.
status: succeeded
concurrency:
  exclusiveResources: ["cluster:cluster1:membership", "host:node2:system"]
inputs:
  nodeId: node2
  force: true
context:
  previousStatus: member-stable
result:
  membershipStatus: unjoined
```

**Force-removal response**<br>
Location: Daemon HTTP response; removal record in NATS
```yaml
clusterId: cluster1
nodeId: node2
removed: true
removedAt: "2026-10-29T18:10:00Z"
```

## gitops
- configure one or more git repositories
- pull on a cadence and notify other hosts when updates are available
- used for templates and deployments
- tracked repos can be added or removed through the interface
- tracked repos have a rootDir within the repository, defaulting to "."; project paths are relative to this root
- recipes are automatically discovered in .nixmox/recipes under the tracked root
- pinned repository references keep rootDir alongside the commit

**Tracked repository**<br>
Location: NATS
```yaml
id: repo1
name: nixos-configs
rootDir: .
url: https://github.com/example/nixos-configs.git
ref: main
sha: "123412341234"
```

##  enrollment
- the process by which new hosts running nixmox join a cluster
- unjoined nodes can request to join a cluster; these requests need confirmation
- when a cluster sends an enrollment request to an unjoined node, no confirmation is needed
- either way a decision to join is made, and the cluster's decision takes priority
- enrollment requests need a discovery id or an endpoint address for the cluster or node
- cluster-side enrollment actions work across hosts
- any member can start or approve a request, not just the contact host talking to the unjoined node
- the contact host remains the HTTP contact throughout enrollment
- the enrollment request record is shared in NATS; the contact host acts on decisions made on other hosts
- a rejection ends that request; the node can send a new request later
- an enrolled node joins as a member

Enrollment flow
api routes marked internal are for daemon to daemon communication, not for interfaces
unjoined node flow
1. the unjoined node sends a join request to a cluster node with its node id, name, and endpoint
- the unjoined interface sends POST `<unjoined>/enrollment/request` with the discovered cluster to connect to
- unjoined -(name,id,endpoint)-> cluster POST `<cluster>/internal/enrollment/request`, which returns the request id
- the unjoined node saves and persists the request id and contact endpoint until enrollment completes or is rejected
2. the contact host receives the request and saves the enrollment record in NATS until it is approved or rejected.
- the cluster serves status updates at GET `<cluster>/enrollment/<request-id>`
- the unjoined node serves the status it receives from the cluster at GET `<unjoined>/enrollment/<request-id>`
POST `<cluster>/enrollment/<request-id>/reject` via cluster side interface
- approval records which member approved it
POST `<cluster>/enrollment/<request-id>/approve` via cluster side interface
3. After approval
- the contact host adds a membership record with status member into NATS
- the contact host sends the request id, cluster id, and NATS endpoints to POST `<unjoined>/internal/enrollment/confirm`
- the unjoined node checks that the request id matches its saved request
- if the unjoined node missed the notification, it can poll the request status at `<cluster>/enrollment/<request-id>`
4. the unjoined node configures its NATS client with the cluster's NATS endpoints and joins the cluster.

cluster flow:
1. cluster node1 discovers unjoined nodeX and shares it with the cluster over NATS
2. cluster node2 or node1 starts an enrollment request in NATS to add nodeX
- the interface sends POST `<node1>/enrollment/request` or POST `<node2>/enrollment/request` with nodeX's discovery id and node1 as contactHost
- node1 must have observed nodeX; it copies the endpoint into the enrollment record
- the member that starts the request authorizes it; no separate approval is needed
- status is available at `/enrollment/<request-id>`, the same as in the unjoined flow
3. node1 sees the request record and sends HTTP POST `<nodeX>/internal/enrollment/add` with the cluster id, contact endpoint, and request id
- nodeX responds with its node id and name, and persists the cluster details and request id
4. node1 saves nodeX's identity on the enrollment record, adds a membership record with status member, and sends the request id and NATS endpoints to POST `<nodeX>/internal/enrollment/confirm`
- nodeX checks the request id against the details it saved during /add
- if nodeX misses the confirmation, it can get the same result from the contact host's request status endpoint

**Enrollment request record**<br>
Location: NATS
```yaml
id: enrollment1
status: completed
createdAt: "2026-10-29T18:00:00Z"

joiningNode: # Birch is joining the cluster.
  nodeId: birchNodeID
  name: birch
  endpoint: http://birch.local:8080
  discoveryId: discovery1 # Is present when initiated cluster side using a discovery id

cluster: # The cluster Birch is joining.
  id: cluster1
  natsEndpoints:
    - nats://cedar.local:4222
    - nats://oak.local:4222
  contactNode: # Cedar handles HTTP with Birch.
    nodeId: cedarNodeID
    endpoint: http://cedar.local:8080

initiator: oakNodeId

decision:
  result: approved
  byNodeId: oakNodeId # this will match initiator when request is coming cluster side
  decidedAt: "2026-10-29T18:01:00Z"

```

**Enrollment request record — joining node awaiting approval**<br>
Location: NATS
```yaml
id: enrollment2
status: pending
createdAt: "2026-10-29T18:00:00Z"

joiningNode:
  nodeId: birchNodeID
  name: birch
  endpoint: http://birch.local:8080
  discoveryId: null

cluster:
  id: cluster1
  natsEndpoints:
    - nats://cedar.local:4222
    - nats://oak.local:4222
  contactNode:
    nodeId: cedarNodeID
    endpoint: http://cedar.local:8080

initiator: birchNodeID

decision: null # Waiting for a member to approve or reject.
```

**Enrollment request record — cluster add by endpoint, before contacting the node**<br>
Location: NATS
```yaml
id: enrollment3
status: pending # Authorized, but Cedar has not contacted the endpoint yet.
createdAt: "2026-10-29T18:00:00Z"

joiningNode:
  nodeId: null # Learned from the /internal/enrollment/add response.
  name: null
  endpoint: http://birch.local:8080
  discoveryId: null # Explicit endpoint, not discovery.

cluster:
  id: cluster1
  natsEndpoints:
    - nats://cedar.local:4222
    - nats://oak.local:4222
  contactNode:
    nodeId: cedarNodeID
    endpoint: http://cedar.local:8080

initiator: oakNodeId

decision:
  result: approved # Oak authorized the add; no separate approval is required.
  byNodeId: oakNodeId
  decidedAt: "2026-10-29T18:00:00Z"
```

##  discovery
- make enrollment easier by letting nodes find clusters and clusters find nodes
- broadcasts use a common port
- broadcasts include available endpoints, the node id or cluster id, and the name
- discovery is not required to add hosts; it only makes it easier

**Cluster discovery broadcast**<br>
Location: Network discovery broadcast
```yaml
nodeId: node1 # Advertising member; enrollment contact.
clusterId: cluster1
name: homelab
endpoints:
  - http://cedar.local:8080
```

**Unjoined node discovery broadcast**<br>
Location: Network discovery broadcast
```yaml
nodeId: node2
clusterId: null
name: birch
endpoints:
  - http://birch.local:8080
```

**Discovery listener record**<br>
Location: NATS when the listener is in a cluster; in memory when the host is unjoined
```yaml
id: discovery1
observedByHostId: node1
lastSeenAt: "2026-10-29T18:00:00Z"
advertisement: # Received cluster or unjoined node broadcast.
  nodeId: node2
  clusterId: null
  name: birch
  endpoints:
    - http://birch.local:8080
```

## cluster seeding WIP
- a cluster seed can be set in the nixmox config so the node connects to a cluster automatically
- on startup, if the node is not already persisted as part of another cluster, it uses the cluster seed to join that cluster
- the seed contains the cluster endpoint to connect to; seeded nodes go through enrollment automatically without approval
- a cluster seed is generated through POST /cluster/seed on a cluster node

## configurations
- configurations are versioned NixOS configurations, automatically registered from tracked repos or realized from an exact recipe version.
- recipe-backed configurations own collected inputs and observations; the recipe owns the reusable definition.
- configurations can be completed incrementally and rendered in a pinned target-repo worktree without publishing.
- hosts select a configuration version.
- updating the target pin renders into a new worktree, never pulls into an existing render.

**Configuration Record (existing Git configuration)**<br>
Location: NATS
```yaml
id: cedar-uuid
version: 1
name: cedar
targetRepo:
  id: repo1
  ref: main
  sha: "123412341234"
flakeDir: .
flakeConfiguration: cedar
```

**Configuration Record (recipe realization)**<br>
Location: NATS
```yaml
id: mycoolhost-uuid
version: 6
name: mycoolhost
recipe:
  id: recipe1-uuid
  version: 3
targetRepo:
  id: repo1
  ref: main
  sha: "123412341234"
canRender: true # Computed from valid inputs and observations, not deployment safety.
collected:
  fields:
      Name: mycoolhost
      Username: helios
      Modules:
        - base
        - gaming
        - development
      Disk: "/dev/nvme0n1"
      TargetHost: node1_id
  observations:
    hosts:
        collectedAt: dtm
        inputHash: <hash of observation definition and resolved inputs>
        output:
        - id: node1_id
          name: node1
        - id: node2_id
          name: node2
    flakeModules:
        collectedAt: dtm
        inputHash: <hash of observation definition and resolved inputs>
        repo:
          id: repo1
          ref: main
          sha: "123412341234"
        output: [ "base", "development", "gaming", "workstation", "tailscale" ]
    ext4Disk:
        collectedAt: dtm
        inputHash: <hash of observation definition and resolved inputs>
        repo:
          id: repotemplateId
          ref: main
          sha: dkewidkw312l
        output: <raw output of file here>
    disks:
        collectedAt: dtm
        inputHash: <hash of observation definition and resolved inputs>
        host: node1_id
        output: 
        - device: "/dev/nvme0n1"
          size: "128GB"
        - device: "/dev/sda"
          size: "1023GB"
    hardwareConfig:
        collectedAt: dtm
        inputHash: <hash of observation definition and resolved inputs>
        host: node1_id
        output: <output of nixos-generate-config --no-filesystems>
    sopskey:
        collectedAt: dtm
        inputHash: <hash of observation definition and resolved inputs>
        host: node1_id
        output: "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"
    configurationTemplate:
        collectedAt: dtm
        inputHash: <hash of observation definition and resolved inputs>
        repo:
          id: repo1
          ref: main
          sha: "hakevm12"
        path: .nixmox/recipes/configuration.gotmpl
        output: <raw text of file>
    hardwareTemplate:
        collectedAt: dtm
        inputHash: <hash of observation definition and resolved inputs>
        repo:
          id: repo1
          ref: main
          sha: "hakevm12"
        path: .nixmox/recipes/hardware.gotmpl
        output: <raw text of file>
```

## configuration recipes
- recipes define reusable fields, observations, outputs, flakeDir and flakeConfiguration; they contain no collected values or target-repo selection.
- a configuration references an immutable recipe version and supplies the values used to render it.
- recipeSource optionally tracks a repository location and records the exact commit supplying that version; it is independent of a configuration's targetRepo.

**Recipe Record**<br>
Location: NATS
```yaml
id: recipe1-uuid
version: 3
name: Host recipe
recipeSource: # Omitted for manually created or detached recipes.
  id: repo1
  ref: main
  sha: "hakevm12"
  path: .nixmox/recipes/myrecipe.yaml
sourceDefinition:
  flakeDir: .
  flakeConfiguration: "{{ .Name }}"
  # fields, observations and outputs from the repository definition below.
# Detached recipes may record ancestry, not active repository tracking:
# derivedFrom: {id: recipe1-uuid, version: 3}
```

### versioning and upgrades
- recipe and configuration versions are immutable; retained versions remain available to configurations and tasks.
- syncing a changed repository definition creates the next version of the same recipe and retains tracking; unchanged definitions or failed syncs leave it unchanged.
- modifying a tracked recipe creates a new recipe ID at version 1 without recipeSource; the original remains tracked. Further edits to the detached recipe create versions under its new ID.
- on detachment, replace recipeSource-dependent references with explicit pinned repository references so dependencies remain usable without tracking.
- changing configuration inputs, observations, target pin or recipe reference creates a new configuration version, never edits the recipe.
- adopting a newer recipe version is explicit: preserve compatible fields, remove obsolete values, require new inputs, invalidate changed observations and revalidate dependent selections. Existing configurations never follow recipe updates automatically.

Here is the configuration recipe in repo1
**Repository Recipe Definition**<br>
Location: Git repository: .nixmox/recipes/myrecipe.yaml
```yaml
flakeDir: .
flakeConfiguration: "{{ .Name }}"
fields:
  Name:
    type: text
  Modules:
    type: multiselect
    values: "{{ .observations.flakeModules }}"
  Username:
    type: text
  Disk:
    type: select
    values: "{{ .observations.disks }}"
    optionValue: "{{ .device }}"
    optionLabel: "{{ .device }} {{ .size }}"
  TargetHost:
    type: select
    values: "{{ .observations.hosts }}"
    optionValue: "{{ .id }}"
    optionLabel: "{{ .name }} ({{ .id }})"
observations:
  hosts:
    type: clusterHosts
  flakeModules:
    type: repoCommand
    repo: "{{ .targetRepo }}"
    cmd: nix eval --json .#modules.nixos --apply builtins.attrNames
  ext4Disk:
    type: repoFile
    repo: 
        url: https://github.com/nix-community/disko-templates.git
        ref: main
    path: single-disk-ext4/disko-config.nix
  disks:
    type: hostDisks
    host: "{{ .TargetHost }}"
  hardwareConfig:
    type: hostHardware
    noFileSystems: true
    host: "{{ .TargetHost }}"
  sopskey:
    type: hostSSHtoAgeKey
    host: "{{ .TargetHost }}"
  configurationTemplate:
    type: repoFile
    repo: "{{ .recipeSource }}"
    path: .nixmox/recipes/configuration.gotmpl
  hardwareTemplate:
    type: repoFile
    repo: "{{ .recipeSource }}"
    path: .nixmox/recipes/hardware.gotmpl
outputs:
  "modules/hosts/{{ .Name }}/configuration.nix":
    template: "{{ .observations.configurationTemplate }}"
  "modules/hosts/{{ .Name }}/hardware.nix":
    template: "{{ .observations.hardwareTemplate }}"
  "modules/hosts/{{ .Name }}/disko.nix":
    template: |
      {
          configurations.nixos.{{ .Name }} = { ... }: {
            imports = [ ../../../vendor/disko/single-disk-ext4.nix ];
            disko.devices.disk.main.device = "{{ .Disk }}";
          };
      }
  vendor/disko/single-disk-ext4.nix:
    raw: "{{ .observations.ext4Disk }}"
  .sops.yaml:
    updateSops:
      key: "{{ .observations.sopskey }}"
      anchorValue: "{{ .Name }}"
      rules:
        - secrets/secrets.yaml
```

.nixmox/recipes/hardware.gotmpl
```nix
{
    configurations.nixos.{{ .Name }} = {{ .observations.hardwareConfig }};
}
```


.nixmox/recipes/configuration.gotmpl
```nix
{config, ...}: {
    meta.hosts.{{ .Name }} = {
        username = "{{ .Username }}";
        stateVersion = "26.05";
    };
    configurations.nixos.{{ .Name }} = {
        imports = [
            {{- range .Modules }}
            config.flake.modules.nixos.{{ . }}
            {{- end }}
        ];
    };
}
```


final render:
modules/hosts/mycoolhost/configuration.nix
```nix
{config, ...}: {
    meta.hosts.mycoolhost = {
        username = "helios";
        stateVersion = "26.05";
    };
    configurations.nixos.mycoolhost = {
        imports = [
            config.flake.modules.nixos.base
            config.flake.modules.nixos.gaming
            config.flake.modules.nixos.development
        ];
    };
}
```

modules/hosts/mycoolhost/disko.nix
```nix
{
    configurations.nixos.mycoolhost = { ... }: {
        imports = [ ../../../vendor/disko/single-disk-ext4.nix ];
        disko.devices.disk.main.device = "/dev/nvme0n1";
    };
}
```

modules/hosts/mycoolhost/hardware.nix
```nix
{
    configurations.nixos.mycoolhost = <output of nixos-generate-config --no-filesystems>;
}
```

The hardware expression above is a placeholder for the collected module, whose
contents are not specified in this example.

vendor/disko/single-disk-ext4.nix contains the unchanged file contents captured in
`collected.observations.ext4Disk.output`.

.sops.yaml
```yaml
keys:
    &mycoolhost age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p
    #...

creation_rules:
    - path_regex: secrets/secrets.yaml
      key_groups:
        - age:
          - *mycoolhost
          #...
```

Important Notes:
- go style interpolation can is used throughout the recipe to resolve values
- some top level fields cannot use interpolation but other fields can typically use them.
  - version, id, recipe, targetRepo, recipeSource, collected, canRender
- fields are for requesting user input
- observation definitions belong to the recipe; their collected results belong to the configuration
- outputs defines how the files/modifications are rendered.
- configuration.collected holds inputs and observation results with collection time, provenance and inputHash; recipeSource in templates resolves from the referenced recipe version
- once all required values are valid, the configuration renders the referenced recipe without recollecting observations
- observations can be refreshed, which would invalidate other inputs if the value would have changed.
- for example, refreshing hostDisks could output a list that no longer contains the chosen drive.
- Changing TargetHost invalidates its hardware, disks, and public-key
   observations even if the new host exposes the same disk path.
- if a field uses an observation that isn't known yet, it is in a loading state until the observation can be completed.
- in the example, modules/hosts/** is automatically imported and the values in configurations.nixos are merged automatically
- repos referenced in observations are automatically added into tracked gitops repos if they are not already.
- repo ids and shas are filled in for collected observations if they are not provided in the template.
- cycles are not allowed in the recipe. an observation cannot depend on a input that depends on the same observation.

field types are:
text, select, multiselect, boolean

observation types:
clusterHosts - current member hosts in the cluster
clusterRepos - current repos attached to the cluster
hostDisks - fetchs the list of disks from the host
hostHardware - fetches the generated hardware config for the host
hostSSHtoAgeKey - fetches the public age key based on the host ssk key
repoCommand - runs a command in a repo
repoFile - gets the content of a file in a repo. path in the repo input is not used.

output render methods:
template: a go template that can use field values or templates
raw: the raw content to set the file to
updateSops: runs a process that updates the sops file with the key

## configuration publication
- a recipe-backed configuration version can be rendered and pushed to its target repo
- render against that version's pinned targetRepo SHA and create a commit; using a newer base requires a new configuration version
- publication records the resulting commit in the task without mutating the configuration version
- publish can be commited directly to the target ref or a pull request can be opened into the target ref
- the publishing host must be able to push to the remote repo (managed git credentials are deferred; see future.md)

**Configuration publication task (base task specialization)**<br>
Location: NATS
```yaml
id: publish1
tasktype: configuration-publication
hostId: node1
status: succeeded
inputs:
  configurationId: mycoolhost-uuid
  configurationVersion: 6
  targetRepo:
    id: repo1
    ref: main
    sha: "123412341234"
  mode: pull-request
result:
  commitSha: "abcdef123456"
  pullRequestUrl: https://github.com/example/nixos-configs/pull/12
```

## tasks
- tasks are a generic concept for performing tracked operations on hosts
- they allow for easy visibility across the cluster or a host to see what has failed, what is currently running etc.
- tasks can run in parallel or they can be scheduled after another task completes successfully
- tasks can be cancelled or retried
- task retries should create another task so the original can be preserved, but a link to the original task should be shown
- any task kicked off by another task should appear in task links
- retry is not automatic, it must be manually triggered
- tasks can be extended to have more fields
- a build task would be a task that performs a nix build and may report package updates, download speeds and other information.
- all tasks are designed to integrate logs which can be streamed while they are running and saved for historical lookup.
- tasks may be host specific and should only be updated by that host such as a nix build.
- the only time a running task is updated by another host is during global cleanup
- the task manager for a host will routinely check what tasks are running against what local task runners are running. if a task runner had crashed and failed to report status, then the task manager will mark the task as unknown.
- global task cleanup will happen periodically to cleanup tasks for other hosts. a task will be set to unknown status if the task is running for over 30 mins since the host of the task went offline. this is to ensure no tasks stay running indefinetly.
- tasks can also have a manual review state where they halt execution and await approval before continuing. The approval can happen in the middle of the task, it does not have to be the beginning
- tasks have concurrency protection setting for tasks types that would conflict. Ex: power tasks or deployments
- tasks that are marked for persistence will be exempt from being marked unknown except for the global check
- tasks marked with peristence are resumed as soon as the daemon comes back online.
- persistent tasks should follow good checkpoint handling and understand how to resume based on saved checkpoints  

**Base task record**<br>
Location: NATS
```yaml
id: build1
tasktype: build
hostId: node1
status: running # queued, running, manual-review, succeeded, failed, cancelled, unknown
createdAt: "2026-10-29T18:00:00Z"
startedAt: "2026-10-29T18:00:01Z"
finishedAt: null
links:
  parentTaskId: deploy1
  retryOfTaskId: null
  afterSuccessOfTaskIds: []
  childTasks: []
  outputs: [] # References such as {id: review1, kind: deployment-diff}.
concurrency:
  exclusiveResources: [] # Conflicting tasks share a resource, e.g. host:node1:system.
inputs: {} # Type-specific inputs; specialization examples omit unchanged base fields.
context: {} # Durable execution facts retained across restarts, not live progress.
review: null # When awaiting approval: {outputId: review1, approvedAt: null}.
result: null
error: null # On failure: {message: "Build failed; see task logs"}.
persist: true # marks that the task will be saved to a local file and persist even after interruption
```

### task log adapters
- tasks can use log adapters to parse logs into task progress telemetry
- the raw log will still be streamed, the adapter will parse independently during task execution 
- an example adapter would be nix builds which can send download speed, number of packages built, progress of packages being downloaded etc.

**Build progress update**<br>
Location: NATS (live updates)
```yaml
taskId: build1
hostId: node1
observedAt: "2026-10-29T18:00:20Z"
tasktype: build
phase: building
progress:
  buildsCompleted: 4
  buildsTotal: 12
  downloadsCompleted: 8
  downloadsTotal: 10
  downloadBytesPerSecond: 10485760
```

## power tasks
- there are tasks for reboot and shutdown of a host
- current boot information is added to the task
- reboot is considered complete once back online and reboot validated using boot info
- shutdown is considered complete once the shutdown command is sent to the host. ensure shutdown command is scheduled on a small delay.
- check quorum before powering down. transfer bootstrap if running on host and ensure healthy transition before shutdown.
- power tasks do not change membership status or member-stable count
- quorum and bootstrap checks apply when stopping a member-stable host; stopping a member host does not remove a server
- if this is the only member-stable node skip bootstrap transfer
- force option will skip all checks and result in immediate power down.
- evacuate option will try to move data replicas off of node before power down. 

**Reboot task (base task specialization)**<br>
Location: NATS
```yaml
id: reboot1
tasktype: reboot
hostId: node1
status: succeeded
concurrency:
  exclusiveResources: ["host:node1:system"]
inputs:
  force: false
  evacuate: false
context:
  previousBootId: boot1
result:
  bootId: boot2
  validatedAt: "2026-10-29T18:05:00Z"
```

## daemon update
- daemon systemd service is not restarted on deployment apply.
- a task is available for restarting the daemon similar to power tasks
- daemon restart behaves just like reboot but instead restarts daemon and the completion check is on daemon start time.
- hosts should update their membership record in nats if they have a daemon update ready and require daemon restart

**Daemon restart task (base task specialization)**<br>
Location: NATS
```yaml
id: restart1
tasktype: daemon-restart
hostId: node1
status: succeeded
concurrency:
  exclusiveResources: ["host:node1:system"]
inputs:
  force: false
  evacuate: false
context:
  previousStartedAt: "2026-10-29T18:00:00Z"
result:
  startedAt: "2026-10-29T19:00:00Z"
  version: "0.2.0"
```

## host telemetry, progress updates and log streams
- live telemetry and logs are sent from all hosts to display in any interface connected to any host daemon
- information is sent via nats back to the daemon which forwards the information to the interface
- logs streams must keep full history when streaming batached logs using replay
- logs are stored for historical viewing and will have a ttl of 5 days by default.
- telemetry and progress updates do not need full history or replay, the most up to date information is favored here.
- host metrics can have different update frequencies
- high frequency metrics 2 sec
  - cpu usage
  - memory usage
  - disk bytes/sec
  - IOPS
  - network usage
  - network latency
- low frequency metrics 60sec
  - disk info: partitions, size, free space, format
  - memory info: mem type and freq
  - cpu info: name, arch, core count, etc
  - network info: interfaces, interface info 
- host metrics should use opentelemetry format and libraries

**Host telemetry and log records (independent records, logical view)**<br>
Location: NATS (live telemetry; retained logs)
```yaml
# OTLP-shaped YAML; metrics and logs are independent payloads.
resourceMetrics:
  - resource:
      attributes:
        - key: host.id
          value: {stringValue: node1}
    scopeMetrics:
      - scope: {name: nixmox.host}
        metrics:
          - name: system.memory.usage
            unit: By
            gauge:
              dataPoints:
                - attributes:
                    - key: system.memory.state
                      value: {stringValue: used}
                  timeUnixNano: "1793296820000000000"
                  asInt: "8589934592"
          - name: system.disk.io
            unit: By
            sum:
              aggregationTemporality: 2 # Cumulative; derive bytes/sec from successive samples.
              isMonotonic: true
              dataPoints:
                - attributes:
                    - key: device
                      value: {stringValue: nvme0n1}
                    - key: disk.io.direction
                      value: {stringValue: read}
                  startTimeUnixNano: "1793296800000000000"
                  timeUnixNano: "1793296820000000000"
                  asInt: "209715200"
resourceLogs:
  - resource:
      attributes:
        - key: host.id
          value: {stringValue: node1}
    scopeLogs:
      - scope: {name: nixmox.tasks}
        logRecords:
          - timeUnixNano: "1793296820000000000"
            severityNumber: 9
            severityText: INFO
            body: {stringValue: "building cedar system closure"}
            attributes:
              - key: nixmox.task.id
                value: {stringValue: build1}
```

## cluster cache
- a cluster cache is used to transfer built artifacts across hosts
- all members host cache peers
- the cache is a gateway proxy to all other peer caches so only one url is used
- the gateway proxy uses bounded timeouts and fail over to other peers to try and prevent stalls and failures in case peers go down
- gateway proxy will try all peers to see if they have the package cached
- /cache is the gateway and /store-cache is the local cache on the host the gateway queries.
- the local cache is simple and embedded into the app to keep nixmox self contained.
- cluster cache will use the generated cache signing key if one is not configured.
- the cache signing key is stored in NATS so every member can use it (encrypted distribution is deferred; see future.md)
- nixmox will add the the cache proxy and public key as extra substituters and trusted keys via cli flags on build actions
- the nixmox module can configure nix settings to trust the cache proxy and the keys

**Cluster cache information**<br>
Location: Local daemon (derived cache information)
```yaml
gatewayUrl: http://cedar.local:8080/cache
publicKey: "<Nix cache public signing key>"
peers:
  - nodeId: node1
    storeUrl: http://cedar.local:8080/store-cache
  - nodeId: node2
    storeUrl: http://birch.local:8080/store-cache
```

##  builds tasks
- nix build tasks are used to build nixos configurations or packages on a host
- you can schedule builds on any host from the interface allowing for cross host building
- nix builds should configure a log adapter inspired by nix output manager to send build telemetry

**Build task (base task specialization)**<br>
Location: NATS
```yaml
id: build1
tasktype: build
hostId: node1
status: succeeded
links:
  parentTaskId: deploy1
  retryOfTaskId: null
  afterSuccessOfTaskIds: []
  childTasks: []
  outputs: [] # References such as {id: review1, kind: deployment-diff}.
inputs:
  targetRepo:
    id: repo1
    ref: main
    sha: "123412341234"
  flakeDir: .
  installable: configurations.nixos.cedar.config.system.build.toplevel
result:
  storePaths:
    - /nix/store/<hash>-nixos-system-cedar
```

## deployment tasks
- a deployment consists of a build, a review and finally activation
- a deployment targets
  - an exact configuration version at a specific targetRepo pin (and recipe version when recipe-backed).
  - targetHost
- deploying the latest changes requires a new configuration version pinned to the latest targetRepo SHA; existing versions and reviews remain unchanged
- optionally another host can be chosen to prebuild the configuration for the target machine
- when the build and deploy runs on the target machine it stops before activation and awaits approval
- diff review is presented showing package version changes, added and removed packages
- diff review is not just a log, it is a output that is attached to the task and can be displayed cleanly in the interface with buttons to approve
- confirmation of the diff review triggers the task to continue and activation of the build 
- a check box for auto approve is next to the deploy button if you want to automatically approve the review
- --approve can be used for the cli

**Deployment task (base task specialization)**<br>
Location: NATS
```yaml
id: deploy1
tasktype: deployment
hostId: node1
status: manual-review
concurrency:
  exclusiveResources: ["host:node1:system"]
inputs:
  configurationId: cedar-uuid
  configurationVersion: 1
  targetRepo:
    id: repo1
    ref: main
    sha: "123412341234"
  buildHostId: node1
  autoApprove: false
links:
  childTasks:
    - taskId: build1
      role: build
  outputs:
    - id: review1
      kind: deployment-diff
review:
  outputId: review1
  approvedAt: null
result: null # On success: {generation: 43, storePath: /nix/store/<hash>-nixos-system-cedar}.
```

### deployment diff review
- compare current generation to new generation
- save store paths of each in the review
- after approval, just activate do not build again

**Deployment review output**<br>
Location: NATS
```yaml
id: review1
taskId: deploy1
kind: deployment-diff
current:
  generation: 42
  storePath: /nix/store/<old-hash>-nixos-system-cedar
proposed:
  storePath: /nix/store/<hash>-nixos-system-cedar
packages:
  added: [{name: ripgrep, version: "14.1.1"}]
  removed: []
  updated:
    - name: curl
      fromVersion: "8.10.0"
      toVersion: "8.11.0"
```

### rollback
- rollback to the last generation can be performed on the fly
- rollback to specific generations will not be done in v1 right now
- rollback can be performed multiple times going further back as long as the generation has not been garbage collected

**Rollback task (base task specialization)**<br>
Location: NATS
```yaml
id: rollback1
tasktype: rollback
hostId: node1
status: succeeded
concurrency:
  exclusiveResources: ["host:node1:system"]
inputs:
  target: previous-generation
result:
  generation: 42
  storePath: /nix/store/<old-hash>-nixos-system-cedar
```

### fresh deployments
- requires an installer environment; entering it is a separate task
- select a configuration version, then run install-finalize compatibility checks 
- selection of which finalize used can be manually overriden
- build the system, format the selected disks with disko, and install without a review step
- run install-finalize
- complete after validating cluster connectivity, the expected generation, and preserved identity

**Fresh deployment task (base task specialization)**<br>
Location: NATS
```yaml
id: install1
tasktype: fresh-deployment
hostId: node2
status: succeeded
concurrency:
  exclusiveResources: ["host:node2:system"]
inputs:
  configurationId: mycoolhost-uuid
  configurationVersion: 6
  targetRepo:
    id: repo1
    ref: main
    sha: "123412341234"
  buildHostId: node1
links:
  childTasks:
    - taskId: install-build1
      role: build
context:
  previousBootId: installer-boot1
  finalizeId: finalize-pi-uboot-sd # Selected by checks for SD U-Boot with NVMe root.
result:
  bootId: installed-boot1
  generation: 1
  validation:
    clusterConnected: true
    expectedGenerationActive: true
    identityPreserved: true
```

## installers
- a hardware-specific boot environment containing the daemon and installer TUI; supports fresh deployments only
- has compatibility checks that can be run on a host to determine which installer is appropriate
- installer tui check connectivity on startup and prompt for wired or Wi-Fi setup if needed
- use preserved identity when supplied; otherwise generate new node and SSH host keys and a node id
- definitions contain hardware metadata requirements and pinned build inputs; artifacts belong to build tasks
- installers artifacts can be built on another capable host

**Installer definition**<br>
Location: NATS
```yaml
id: installer-pi-uboot
name: Raspberry Pi CM4 U-Boot installer
requirements:
  systems: [aarch64-linux]
  boards: [raspberry-pi-cm4]
  firmware: uboot
build:
  targetRepo:
    id: repo1
    ref: main
    sha: "123412341234"
  flakeDir: .
  installable: packages.aarch64-linux.installer-pi-cm4
```

## install-prepare
- each implementation checks the current host hardware, boot layout, and selected installer, returning compatibility and preference; the task does not contain hardware-selection logic
- for a Pi booting entirely from NVMe, prepare-pi-eeprom can stage the SD installer and configure EEPROM boot selection for entry
- stages a built installer, preserves node identity, cluster enrollment, Wi-Fi configuration, and the launch task id, then performs the reboot or kexec transition
- keeps boot and preservation files outside disks that installation will format
- preserves LAN access to a member-stable host for NATS and artifacts without requiring overlay credentials
- owns its temporary boot state and cleanup
- for Pi SD U-Boot, stage the kernel, initrd, and device tree on SD and configure extlinux to boot the installer

supported:
- prepare-kexec
- prepare-efi
- prepare-pi-uboot-sd
- prepare-pi-eeprom

**Install-prepare definition**<br>
Location: NATS
```yaml
id: prepare-pi-eeprom
name: Prepare Raspberry Pi NVMe to SD installer entry
method: pi-eeprom # Implementation owns compatibility checks and execution.
```

**Install-prepare preservation record — host to installer**<br>
Location: Local private SD handoff into the installer, outside the installation target disks
```yaml
nodeId: node2
status: member
environment: installer
installerId: installer-pi-uboot
system: aarch64-linux
previousBootId: boot-before-installer
resumeTaskIds: [launch1]

# File references name private files carried into the installer with this record.
identity:
  sshHostKeyFile: ssh_host_ed25519_key
cluster:
  id: cluster1
  natsEndpoints:
    - nats://192.168.1.20:4222
network:
  wifiConfigFiles: [wifi.nmconnection]

```

## install-finalize
- each implementation checks target hardware and the intended installed configuration, returning compatibility and preference
- runs after installation and before reboot; preserves identity, enrollment, Wi-Fi configuration, deployment task id, and validation information into the installed system
- configures boot from the installed configuration and target hardware
- methods are daemon implementations running in the installer environment
- for Pi SD U-Boot, keep firmware and U-Boot on SD and generate boot files for the new system and NVMe root using NixOS bootloader tooling; the installed configuration must maintain that SD boot partition
- select the installed boot entry after its files and preservation are written

supported:
- finalize-kexec
- finalize-pi-uboot-sd
- finalize-pi-eeprom
- finalize-efi

**Install-finalize definition**<br>
Location: NATS
```yaml
id: finalize-pi-uboot-sd
name: Finalize Raspberry Pi SD U-Boot with NVMe root
method: uboot-sd # Implementation owns compatibility checks and execution.
```

**Install-finalize preservation record — installer to host**<br>
Location: Local destination installation, written by install-finalize before reboot
```yaml
nodeId: node2
status: member
environment: installed
previousBootId: installer-boot1
resumeTaskIds: [install1]
expectedGeneration: 1

# File references name private files copied alongside this record, not old-host paths.
identity:
  sshHostKeyFile: ssh_host_ed25519_key
cluster:
  id: cluster1
  natsEndpoints:
    - nats://192.168.1.20:4222
network:
  wifiConfigFiles: [wifi.nmconnection]
```

## launch installer task
- reject if already in an installer; otherwise run installer and install-prepare compatibility checks against the current host layout to choose the best compatible result
- installer and install-prepare can be manually assigned rather than use automated checks
- build the installer through a child task and transfer the output to the target host if needed
- demote member-stable hosts to member, completing server evacuation where required
- invoke install-prepare; complete when the host returns in the installer environment

**Launch installer task (base task specialization)**<br>
Location: NATS
```yaml
id: launch1
tasktype: launch-installer
hostId: node2
status: succeeded
concurrency:
  exclusiveResources: ["host:node2:system"]
inputs:
  installerId: installer-pi-uboot # Selected for the target board.
  buildHostId: node1
links:
  childTasks:
    - taskId: installer-build1 # Builds inputs.installerId.
      role: build
context:
  previousBootId: boot-before-installer
  prepareId: prepare-pi-eeprom # Selected by checks for the current NVMe-only boot layout.
result:
  method: pi-eeprom
  environment: installer
  bootId: installer-boot1
  membershipStatus: member
```

### local network management
- hosts booted into an installer environment may need to connect to wifi network to talk with a cluster
- a utility is bundled into the nixmox interface to manage a network connection for the local host
- the nixmox local network utility can search for and show available wifi networks and signal strength
- a network can be selected and a password entered to connect

**Local Wi-Fi network listing**<br>
Location: Local daemon (network listing)
```yaml
hostId: node2
interface: wlan0
networks:
  - ssid: homelab
    security: wpa2
    signalPercent: 82
    connected: true
```

## boot media
- sd cards or usb devices can be formatted with a bootable installer
- in the interface, a user can select which host the drive is connected to, default is the daemon the interface is connected to
- select a drive from a dropdown
- select an installer definition for the hardware that will boot the media; it does not need to be an enrolled host
- select a host capable of building that installer, defaulting to the current host when capable
- the host writing the drive, the build host, and the hardware that will boot the media can all be different
- build the selected installer, transfer the build output to the host owning the drive if needed, and write it to the selected drive
- hosts in an installer environment cannot create media
- no confirmation necessary on drive selected

**Boot media task (base task specialization)**<br>
Location: NATS
```yaml
id: media1
tasktype: create-boot-media
hostId: node1 # Owns and writes the selected drive; not the installer target.
status: running
concurrency:
  exclusiveResources: ["host:node1:system"]
inputs:
  device: /dev/disk/by-id/usb-example-installer
  installerId: installer-pi-uboot # Determines the target hardware and build inputs.
  buildHostId: node3 # Builds the installer; may differ from the drive-owning host.
links:
  childTasks:
    - taskId: media-build1
      role: build
result: null
```

## ssh-straping WIP
- when the host is already running linux with ssh, this method can be used instead of boot media
- give a ssh address to perform ssh-straping
- host must have root access over ssh
- transfers a nixmox binary over into the ssh target
- runs nixmox and enrolls into the cluster with a cluster seed 
- once connected, a launch task can be used to launch into an installer to format

## Status / Health Checking
- reachability/status of other hosts should come from nats, not a custom hookup
- a /health endpoint is added to the daemon so user interfaces connected to it can check reachability to the daemon
- health endpoint is not queried by other daemons
- the health endpoint also returns nats server/client status and reachability to the server/cluster
- the local NATS server check does not apply to members, which run only clients
- interface can inform user of where the issue lies between it and the cluster
- endpoint can also include a general daemon status: starting, online, disconnected, shutting down
- health poller should use appropriate timeout, retry, and probe logic

**Daemon health response**<br>
Location: Daemon HTTP /health response
```yaml
nodeId: node1
status: online
checkedAt: "2026-10-29T18:00:20Z"
checks:
  natsClient: {status: healthy}
  natsServer: {status: healthy}
  cluster: {status: healthy}
```

## multi-network
- discovery and enrollment use LAN; installers do not require overlay credentials
- members publish their LAN and overlay endpoints and keep them updated as interfaces change
- Nixmox prefers reachable overlay endpoints, falls back to LAN, and automatically updates NATS routes and client connection candidates; this also applies to cache and other HTTP access
- member-stable hosts accept NATS connections on LAN and overlay interfaces; every member-stable pair must have a direct route, which may use either network
- members need only one reachable member-stable server, with alternatives for reconnect; only member-stable hosts publish NATS listener endpoints
- network changes preserve node identity and membership status

**Member network endpoints**<br>
Location: NATS, within the membership record
```yaml
nodeId: node1
endpoints:
  - network: overlay
    interface: tailscale0
    http: http://cedar.example.ts.net:8080
    natsClient: nats://cedar.example.ts.net:4222
    natsRoute: nats-route://cedar.example.ts.net:6222
  - network: lan
    interface: wlan0
    http: http://192.168.1.20:8080
    natsClient: nats://192.168.1.20:4222
    natsRoute: nats-route://192.168.1.20:6222
```

## NATS quorum
- NATS/JetStream servers run only on member-stable hosts; all server counts below refer to member-stable hosts
- members use NATS clients connected to member-stable hosts
- There is a bootstrap JetStream server launched, otherwise jetstream and quorum cannot exist 
- bootstrap jetstream server is added and removed using the same processes as the primary jetstream server except:
  - it has the name boostrap-nodeid-uuid
  - it has a seperate directory store
  - it uses seperate ports
- bootstrap owner uses a leader election process to determine ownership. It is run at daemon start and during runtime but behaves different in each.

Persist:
- the number of member-stable hosts is persisted on each host
- bootstrap owner is persisted and saved with member-stable count in a local file

Startup Bootstrap Election:
  - if member-stable hosts is only 1, ownership is that daemon
  - if member-stable hosts is > 1, and ownership of bootstrap is persisted, continue ownership
  - if member-stable hosts is > 1, no ownership if ownership was not persisted.

Runtime Bootstrap Election:
  - must have quorum
  - triggered by host removal, host shutdown/reboot or demotion where future member-stable hosts will be < 3
  - a bootstrap owner candidate must have these qualities:
    - currently reachable
    - is not in the process of shutting down, demoting or removal
    - is a member-stable host
  - the candidate with the highest id is chosen as the bootstrap owner
  - bootstrap startup must be preemptive and become healthy before scale down

Runtime Bootstrap Shutdown:
  - triggered by promotion to member-stable and member-stable is >= 3
  - owner removes the bootstrap as a peer and wipes the store.
  - bootstrap shutdown should be delayed on this scale up event until the new jestream server is healthy

- ownership transfer requires quorum unless member-stable is only 1
- bootstrap ownership is announced over nats on member record and persisted
- bootstrap ownership is not released until member-stable goes to 3 or the host relinquishes it through demotion, removal or shutdown eviction
- there can be more than one bootstrap server temporarily if a bootstrap owner is going to be removed from the cluster. Election will choose the next viable host to own the bootstrap and wait for it to be healthy before the previous owner is shutdown. 
- with 2 member-stable hosts, the cluster can tolerate disconnection with the host that does not run the bootstrap server
- bootstrap handling should be seamless and automatic based on the above rules

- going offline does not remove a member-stable host or change its status; a sleeping member does not affect server quorum or replication counts
- removing a member-stable host requires evacuating replicas (if online) and removing its metadata peer; removing a member requires neither
- data replication should go as follows:
  - One member-stable host + bootstrap: R2.
  - Two member-stable hosts + bootstrap: R3.
  - Three member-stable hosts, bootstrap retired: R3.
  - Four member-stable hosts: R3.
  - Five+ member-stable hosts: R3 and R5 on critical data.
- critical data would be cluster essentials like membership records.

## NATS Disaster Recovery
- the cluster is placed in a state where quorum is lost and forceful recovery is desired to recover
- for instance: 2 member-stable hosts go offline in a cluster with 3 member-stable hosts, and the 2 are known to be unrecoverable
- it is desired that the remaining node take full ownership under admin oversight to recover the cluster and reinstate new hosts
- quorum disaster recovery can be enacted in this case through an interface connected to the surviving member-stable host
- it will use nats metadata rescue to set $JS.API.META.RESCUE to "quorum_needed":1
- then the unrecoverable nodes may be removed from the cluster. the bootstrap server should start up automatically since member-stable hosts would drop below 3 and the surviving host is the only eligible candidate 

## Daemon Handling
- use nats subscriptions for any logic that is triggered, do not use pollers or looping processes 
  - membership updates
  - process/schedule a new task 
  - new enrollment
- only use longer lived subprocesses for daemon publish information
  - host telemetry polling
  - a running task
  - git polling
- serving processes
  - http server 
  - browser serve
  - nats client
  - nats server
- most other actions are triggered through the api
  - api is kept thin and generally forwards the info to nats
  - interface deploy to host -> api dispatch deploy host task -> nats -> process deploy host task
  - api handles things like paging/filters

## configuration WIP
TODO: refine configuration

## communication model v1
- daemon to daemon traffic uses HTTP, but only for discovery, enrollment, cache, and force removal
- daemons talk to NATS over plain (unencrypted) connections in v1; TLS is deferred (see future.md)
- interfaces cannot talk directly to NATS servers; all traffic must go through the API.

(cli, tui, gui) <-(http/sse)-> daemon <-nats-> nats jetstream server
                                  |                 |
                                 http             nats
                                  |                 |
                               daemon <-nats-> nats jetstream server

- no user or role management. access to the api is limited to network connectivity
- interfaces are not limited to the local daemon api, they can talk directly to other daemon interfaces over the network.


## Primary Libraries
- go-git: cloning, revision resolution and pinned checkouts; production commit/push publication is not implemented
- go-nix: store paths, NAR, narinfo, signatures, hashes and base32; derivation parsing is not currently used
- Gin: HTTP routing and middleware
- Cobra: commands, flags and help
- Viper: config management 
- [nats.go](https://github.com/nats-io/nats.go): application KV, watches, streams and transport; [jsm.go](https://github.com/nats-io/jsm.go): native administrative operations, already used by the quorum integration scenario
- OpenTelemetry: traces, metrics and correlated logs
- ssh-to-age: converting ssh keys to age keys
- go-app to build the frontend

## NOT SUPPORTED
- backup and restore
- no automatic rollbacks
- users/auth login into interfaces 
- reinstall of the last member-stable host; another member-stable host must preserve the cluster.

## daemon components and flow
See [implementation.md](implementation.md) for implementation responsibilities and [cli-api-reference.md](cli-api-reference.md) for commands and API routes.


## Configuration

nixmox can be configured inside of a nixos module. The module should be able to set ports, enable the service and any other configuration that could be set inside of the application through, config file, env vars or flags.

## frontend and tui
the overall layout and structure should be the same for both TUI and GUI/Browser

componenets such as a progress bar should be created with the same underlying go logic
and seperate rendering logic for the TUI and GUI. they should all live together per component.

progressbar/
  progressbar.go - common code
  tui/ - tui render code for a progress bar
  gui/ - browser based go-app render code

components are then assembled on pages/layouts that follow the same pattern. This should make the two interfaces feel unified even though they are radically different. Layouts should feel similar so that a list of items with titles and descriptions with spinners/buttons will look be present on both without having to create 2 seperate frontend applications.
