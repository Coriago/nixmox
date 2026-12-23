# Implementation notes

How the code differs from the suggestions in [architecture.md](architecture.md) and the example
records in [requirements.md](requirements.md), and what was learned about NATS on the way.
`nixmox <command> --help` documents the CLI.

## Records

Four patterns cover everything:

| Pattern | Records | Rule |
|---|---|---|
| Intent and observation | `Member` / `Host`, `Repo` / `RepoStatus` | One writer each. An observation names the revision of the intent it answers. |
| Task | all work, also promotions, installs and observations | Id is `<host id>.<suffix>`, or `cluster.<suffix>` for the leader. Only its runner writes it; `taskctl` holds cancel and approve requests. |
| Immutable version | `Recipe`, `Configuration` | `VersionRef` (id and version) pins one. A change creates a version. |
| Message with a lifetime | `Discovery`, `Enrollment` | Expires. |

Differences from the suggested buckets:

- There is no `cluster/bootstrap` record. `Member.servers` says for each server kind whether it should
  `run` or `drain`, so promotion, demotion and moving the bootstrap server all use one mechanism.
- Enrollment is one record: the decision is a compare-and-swap on it.
- A build output, a deployment diff and a rendered configuration are results of tasks.
- Buckets are read from their stream leader. Direct reads may come from a replica that is behind, and
  a task that was just created then looked missing.

## NATS

- Primary and bootstrap servers have a new name for each incarnation. Peers are matched by the id
  derived from that name, because NATS does not keep the names of offline peers.
- To retire a server: move streams and leadership away, stop it, then remove its peer and check that
  the metadata group no longer lists it. Servers retire one at a time.
- A server only starts new Raft groups once it has a route to another server. A host that is alone
  must not change the replica count of a stream, or the stream stays without a leader.
- NATS calls a silent peer offline only after 2.5 to 4 minutes. A host that lost power is detected by
  its closed route instead, which takes about 20 seconds with the configured pings. The quorum check
  before a shutdown and recovery both depend on this.
- A stream leader that lost its peers keeps answering for about ten seconds.
- Recovery lowers the quorum on the survivor, starts a new bootstrap server, waits until every bucket
  has a leader, and then removes the lost hosts with ordinary tasks.

## Git and Nix

- Each host keeps a mirror per repository in its state directory. A rendered recipe is a local commit
  on top of the pinned one, with fixed author and date, so every host gets the same commit id.
- Builds use `git+file://…?rev=…&dir=…`. Publishing pushes that commit or opens a pull request.
- `nix/module.nix` describes an installable system in `config.system.build.nixmoxInstall`.
- An installer is a directory with `kernel`, `initrd`, `cmdline`, and on a Pi `dtbs` and `firmware`.
  Identity travels in an extra initrd archive, `nixmox-handoff/`.

## Interfaces

`internal/ui/console` holds state, actions and pages. `View()` describes a page with the models in
`internal/ui/components/*`; each has a `tui` and a `gui` renderer. The shells in
`internal/ui/terminal` and `internal/ui/browser` only draw it and pass input back, so a page that is
added to the console appears in both.

- `nixmox ui` opens the terminal interface. Installers show it on their console.
- The daemon serves the browser interface at `/ui`. API routes are at the root.

## Packaging

Nix only sees files that Git tracks: `git add` new files before `nix build`. After a dependency
changes, update `vendorHash` in `flake.nix`.

## Tests

- `just test` includes clusters of several daemons in one process.
- `just e2e` runs [the test plan](../test/plan.md) in virtual machines; `just e2e --local` uses the
  working tree instead of GitHub.
