# Eduba changelog

What is new for those who run an Eduba node, the newest build first. The builds are on the [releases page](https://github.com/gipplab/eduba/releases). What comes from Kubo is in [its own changelogs](../../CHANGELOG.md).

## Next build

- A folder can be a live collection: its owner can add, replace and remove files, and its link always shows the current version. Every other folder is an archive, which never changes. Nothing is live until you tick "Live collection" in the dialog of a folder or use `ipfs eduba live add`, and taking the tick off ends it. See [Live collections](../eduba.md#live-collections).
- A node can follow a live collection of another one: add it from the list of that node, or paste its fingerprint under "Add files". New versions come by themselves, and the fingerprint keeps working while the owner is offline. Nothing is followed until you do that. Removing the collection, or `ipfs eduba live unfollow`, ends it. See [Follow a collection](../eduba.md#follow-a-collection-of-another-node).
- The other nodes show as a graph: who collaborates with whom, and who has the same files. A click on a node leads to the list, which "view: list" shows as well. See [the UI](../eduba.md#how-the-ui-maps-to-the-node).
- A visible node now publishes which other visible nodes it collaborates with and which of them it trusts, so that the graph no longer has to guess. Anyone can read that. [`Eduba.ShowCollaborators`](../config.md#edubashowcollaborators) is on by default and switches it off:

  ```console
  $ ipfs config --json Eduba.ShowCollaborators false
  ```

- A file or folder that is taken from another node goes by its title there and brings its metadata along, also if a collaboration takes it. Your node mirrors the index of the other one for that, so titles, keywords and the search stay when that node is gone. `Eduba.Search` switches this off as well. `ipfs eduba take` does the same as "Add to your files".
- The number of copies was often too low, so nodes fetched copies that were not needed. Now a provider that is reported twice no longer takes the place of another one, and one that a lookup misses still counts for 12 hours. A node gives up its own copy only for providers that the latest lookup found.
- A node looks for copies less often while nothing changes: after 20 minutes at first, then after longer and longer waits of up to 2 hours. Every lookup contacts dozens of other nodes, which a home router feels. [`OnDemandPinning.CheckInterval`](../config.md#ondemandpinningcheckinterval) sets the pace, and "Check now" still looks at once.
- The UI uses what this node has read from others in the last minutes, and no longer asks all of them again for every page and every search. One that was slow to answer could hold up a search for 20 seconds.
- A search for other nodes in the UI finds up to 200 of them instead of 20.
- The lists of other nodes, and so the graph and the search, are up to date. A node often took the copy of a list that it had stored before, up to 2 days old, although it would have found the new one a moment later.
- A click next to the metadata dialog closes it, as "Cancel" does.
- "All of yours" next to another node now means that it has all of your files in full. Before, it was enough that the node lists them.

## [Build 11](https://github.com/gipplab/eduba/releases/tag/eduba-11), 2027-01-01

### Search across nodes

The search field finds files by name on every node that is listed, also those inside folders. For that, a visible node publishes an index of the single files it added. See [Search](../eduba.md#search). [`Eduba.Search`](../config.md#edubasearch) is on by default and switches the index off:

```console
$ ipfs config --json Eduba.Search false
```

### Metadata

The pencil gives a file or folder a title, keywords, a source and a license, and the UI asks for them after an upload. `ipfs eduba metadata` does the same. They are part of the index, so `Eduba.Search` keeps them on the node as well. See [Metadata](../eduba.md#metadata).

### Keywords from an AI

With a key for the Gemini API, an AI gives the files of a node a title and keywords, and the source and license if a file states them. The files are then sent to Google. This is off until the star in the search field or `ipfs eduba ai set` stores a key, and `ipfs eduba ai rm` switches it off again. See [Keywords from an AI](../eduba.md#keywords-from-an-ai).

### Other nodes

- A node that is offline stays listed with its files and when it was last seen, also after a restart. This stays on your node. [`Eduba.RememberNodes`](../config.md#edubaremembernodes) is on by default and switches it off:

  ```console
  $ ipfs config --json Eduba.RememberNodes false
  ```

- The list shows how many files a node has. Before, it counted a folder as one CID. A visible node publishes these numbers with its list.

### Look

- A copy on another node is gold, one that is still needed is a white outline, and one that the node does not know about has a question mark.
- The page fits small screens.

## Build 9 and before

See the [history](https://github.com/gipplab/eduba/commits/eduba-9).
