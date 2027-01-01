# Kubo changelog vFUTURE

<a href="https://ipshipyard.com/"><img align="right" src="https://github.com/user-attachments/assets/39ed3504-bb71-47f6-9bf8-cb9a1698f272" /></a>

This release was brought to you by the [Shipyard](https://ipshipyard.com/) team.

- [vFUTURE](#vfuture)

## vFUTURE

- [Overview](#overview)
- [🔦 Highlights](#-highlights)
  - [Experimental on-demand pinning](#experimental-on-demand-pinning)
  - [Search for files on Eduba nodes](#search-for-files-on-eduba-nodes)
  - [Eduba nodes show how many files they have](#eduba-nodes-show-how-many-files-they-have)
  - [Eduba nodes that are offline stay listed](#eduba-nodes-that-are-offline-stay-listed)
- [📝 Changelog](#-changelog)
- [👨‍👩‍👧‍👦 Contributors](#-contributors)

### Overview

### 🔦 Highlights

#### Experimental on-demand pinning

Automatically pins content when DHT provider counts fall below a configurable
min, and unpins once they stay above a max for a grace period. Helps keep
critical data around without storing overly replicated CIDs. Same rough idea as
ipfs-cluster replication factors, except nobody coordinates the pinset; each node reacts to DHT counts locally.

The feature is gated behind `Experimental.OnDemandPinningEnabled` and described
in [ipfs/specs#532](https://github.com/ipfs/specs/pull/532).

```console
$ ipfs config --json Experimental.OnDemandPinningEnabled true
$ ipfs config Provide.Strategy pinned
```

New CLI commands under `ipfs pin ondemand`:

- `add` register CIDs for on-demand pinning (`--adopt` hands an existing recursive pin over to the checker)
- `rm` deregister and unpin
- `ls` list registered CIDs (use `--live` for DHT provider counts; errors if routing is unavailable; timed-out lookups show as unknown)
- `check` have the checker look at registered CIDs now, where it would wait until their next check is due

Design highlights:

- **Pin partitioning**: the checker marks its pins with the reserved name
  `kubo:on-demand` so it never removes a user pin.
- **Storage budget**: fetches only content that fits below `StorageMax * StorageGCWatermark`, by the size its root states, and ends a fetch that turns out larger. Content that is on the node already is pinned in any case.
- **Slow nodes**: content from different nodes is fetched side by side, so a slow node holds up only what was taken from it. Garbage collections and uploads do not wait for a fetch.
- **Safe from garbage collection**: `ipfs repo gc` leaves alone what is registered and not decided on yet, and `ipfs pin ondemand add --adopt` takes over the pin of content that was added with one.
- **Using the room there is**: with `OnDemandPinning.UnpinThreshold` the checker keeps content that has more providers than the target until the repo has reached that percentage of its storage limit, and content the node added itself until it has to make room. Fewer copies are given up, which helps where providers come and go. It is off by default; where a profile set it, `ipfs config --json OnDemandPinning.UnpinThreshold 0` turns it off again.
- **Making room**: with `OnDemandPinning.MakeRoom` a node at its limit unpins what the checker pinned and matters less for what matters more, and collects garbage to free the space. Content from other nodes goes before the node's own, and content with many providers before content with few. It is off by default; where a profile turned it on, `ipfs config --json OnDemandPinning.MakeRoom false` turns it off again.
- **Idle timeout**: DAG fetches timeout after 2 minutes without receiving new
  blocks, allowing large downloads while skipping dead records.
- **Provide after pin**: after pinning, the checker publishes a DHT provider
  record via `DHTProvider.StartProviding` so other peers can discover the
  content. Honors `Provide.Enabled` (daemon will not start if providing is off
  or `Provide.Strategy` does not include `pinned` or `roots`), re-announces
  periodically, and stops after an unpin.
- **Sybil limitation**: provider counts come from DHT queries, which are
  susceptible to Sybil manipulation. Documented as a known limitation.

Configuration at [`OnDemandPinning`](https://github.com/ipfs/kubo/blob/master/docs/config.md#ondemandpinning):

| Option | Default | Description |
|---|---|---|
| `OnDemandPinning.ReplicationTargetMin` | `5` | Pin when fewer than this many providers (excluding self) |
| `OnDemandPinning.ReplicationTargetMax` | `7` | Start unpin grace only above this many providers |
| `OnDemandPinning.CheckInterval` | `"10m"` | Sweep period; failed CIDs back off up to 72h |
| `OnDemandPinning.UnpinGracePeriod` | `"72h"` | How long above max before unpinning (longer than 48h DHT record validity; surplus holders unpin farthest first, 48h + `3 * CheckInterval` apart, plus `2 * CheckInterval` jitter) |
| `OnDemandPinning.UnpinEnabled` | `true` | Set to `false` for pin-only mode: the checker never unpins on its own |
| `OnDemandPinning.UnpinThreshold` | `0` | Percentage of the storage limit below which the checker unpins nothing |
| `OnDemandPinning.MakeRoom` | `false` | At the storage limit, unpin less needed content for more needed content and collect garbage |
| `OnDemandPinning.DryRun` | `false` | Log/record pin/unpin decisions without changing the pinset |

See [experimental features](https://github.com/ipfs/kubo/blob/master/docs/experimental-features.md#on-demand-pinning)
for full documentation.

#### Search for files on Eduba nodes

A visible Eduba node now publishes an index of the single files it added, also those inside folders. The field in the UI and `ipfs eduba index` find them by name on every node that is listed. [`Eduba.Search`](https://github.com/gipplab/eduba/blob/master/docs/config.md#edubasearch) is on by default and switches the index off:

```console
$ ipfs config --json Eduba.Search false
```

`ipfs eduba metadata set`, or the pencil in the UI, gives a file or folder a title, keywords, a source and a license. The UI also asks for them after an upload. They are part of the index, so the same switch keeps them on the node.

With a key for the Gemini API, `ipfs eduba ai set` has an AI add titles and keywords to the index, and the source and license if a file states them. The files of the node are then sent to Google. Files that were described before the AI was asked for a source and license are sent once more. This is off without a key, and `ipfs eduba ai rm` switches it off again. See [Search](https://github.com/gipplab/eduba/blob/master/docs/eduba.md#search).

#### Eduba nodes show how many files they have

A visible node now also publishes how many files each entry of its list is. The UI and `ipfs eduba show` show that, where a folder used to count as one CID.

#### Eduba nodes that are offline stay listed

An Eduba node remembers the other nodes it has seen. Its UI lists one that is offline with its files and when it was seen, also after a restart, and `ipfs eduba peer seen` shows all of them. This stays on the node and is never published. [`Eduba.RememberNodes`](https://github.com/gipplab/eduba/blob/master/docs/config.md#edubaremembernodes) is on by default and switches it off:

```console
$ ipfs config --json Eduba.RememberNodes false
```

### 📝 Changelog

### 👨‍👩‍👧‍👦 Contributors
