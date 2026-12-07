# Eduba

Eduba is a fork of [Kubo](https://github.com/ipfs/kubo) that coordinates replication in IPFS.
A node keeps a copy of a file while too few others do, and lets go of it once enough others have it.

The name is Sumerian, *é-dub-ba*: the school where scribes kept texts alive by copying them.
The signs 𒂍𒁾𒁀 in the UI are outlines from Noto Sans Cuneiform (SIL Open Font License).

## Run

```console
$ bin/eduba
```

This builds the node on first use, creates its data in `~/.eduba` (override with `EDUBA_PATH`) and starts it.
The UI is at http://127.0.0.1:5001/eduba.

Eduba uses the same ports as Kubo, so stop a running Kubo or IPFS Desktop first.

An existing Kubo repository works too:

```console
$ ipfs config profile apply eduba
```

From then on `ipfs add` in that repository gives `unixfs-v1-2025` CIDs. What was added before keeps its CID.

## What it adds to Kubo

- On-demand pinning, see [docs/experimental-features.md](docs/experimental-features.md#on-demand-pinning). The [`eduba` profile](docs/config.md#eduba-profile) enables it, sets `Provide.Strategy` to `pinned` and the target to 3 other copies.
- The same CID for the same file on every node. The profile imports with the `unixfs-v1-2025` settings of [IPIP-0499](https://specs.ipfs.tech/ipips/ipip-0499/), where Kubo defaults to `unixfs-v0-2015`.
- The UI in `core/corehttp/eduba/`, embedded in the binary and served on the RPC port.
- `ipfs pin ondemand add --name` and `--from`, a display name and the node a file was taken from, stored with the registration.
- `ipfs pin ondemand ls --live --num-providers`, a live count that ends once it has found that many providers.
- Visible nodes, see [`Eduba.Visible`](docs/config.md#edubavisible). A visible node publishes the list of its files under its IPNS name, with the alias from [`Eduba.Alias`](docs/config.md#edubaalias). `ipfs eduba nodes` finds visible nodes and `ipfs eduba show <peer ID>` reads what one publishes. The profile makes a node visible.
- A list of other nodes that stay in view until they are forgotten: `ipfs eduba peer`.
- Collaboration, see below: `ipfs eduba collab` and `ipfs eduba block`.
- The launcher `bin/eduba`.

## How the UI maps to the node

A folder is added with its structure and counts as one entry.
A browser leaves out empty folders and follows symbolic links, so a folder that has either gets another CID in the UI than with `ipfs add -r`.
Files added in the UI are not pinned the regular way. They are registered with `ipfs pin ondemand add`, and the checker decides if this node keeps them.

The first icon is this device, the others are copies on other nodes, up to `OnDemandPinning.ReplicationTargetMax`.
An outlined icon is a copy that is still needed: fewer than `OnDemandPinning.ReplicationTargetMin` other nodes provide the file.

## Visible nodes

An Eduba node is visible unless it is told otherwise.
It publishes which files it replicates, and whoever has a CID can fetch the file from the nodes that hold it.
Only add files to a visible node that everyone may read.
Switching it off is one command and needs no restart:

```console
$ ipfs config --json Eduba.Visible false
```

The node then replaces its list with an empty one. What others read before stays with them.

A repository that was set up for Eduba before nodes became visible stays invisible until the profile is applied again or the option is set to `true`.

## Collaborating

Collaborating with a node is a matter of trust, so decide it with care.
This node registers every file the other node adds, now and later, without asking again: it fetches, stores and announces a file before anyone here has seen it.
Nothing is replicated this way until a collaboration is started, and there is none by default.

```console
$ ipfs eduba collab add <peer ID>
$ ipfs eduba collab ls
```

- The list of a collaborator is read every 5 minutes. A file it no longer lists is let go here too.
- Files that the collaborator took from third nodes are left out. Trusting a node does not extend to the nodes it trusts.
- A file that is registered here already stays as it is, under the name it has here. It does not count as taken from the collaborator, so it stays when the collaborator drops it and when the collaboration ends.
- A node that cannot be reached keeps its place, and its files stay registered. That is the case collaboration is there for.

A single file is kept out with `ipfs eduba block add <CID>`, which also removes it here. `ipfs eduba block rm` lets it in again.

Ending a collaboration keeps the files that were taken from the node, or removes them:

```console
$ ipfs eduba collab rm <peer ID>
$ ipfs eduba collab rm --prune <peer ID>
```

Removing a file unpins it and stops this node from announcing it. The data leaves the disk with the next garbage collection, `ipfs repo gc`. What this node announced before stays in the DHT for up to 48 hours, and the list it published was readable by anyone in the meantime.
