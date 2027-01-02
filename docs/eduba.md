# Eduba in detail

The [README](../README.md) shows what Eduba is and how to install it. This document has the rest: what Eduba adds to Kubo, how the UI maps to the node, and the rules a node follows.

The name is Sumerian, *é-dub-ba*: the school where scribes kept texts alive by copying them.
The signs 𒂍𒁾𒁀 in the UI are outlines from Noto Sans Cuneiform (SIL Open Font License).

## A download

A download creates its data in `.eduba` in your home folder (override with `EDUBA_PATH`) and runs until Ctrl+C or until its window is closed.
Once the node is ready, its UI opens in your browser. To start without that, set [`EDUBA_BROWSER`](environment-variables.md#eduba_browser) to `0`.
To update, run the command of the [README](../README.md#install) again, or unpack a newer archive over the old one. The data stays.
`ipfs update install` refuses to run, since it would replace Eduba with Kubo.

The `ipfs` commands in this document work with a download too. Use the `ipfs` in the `eduba` folder and point it at the data of the node:

```console
$ IPFS_PATH=~/.eduba eduba/ipfs eduba collab ls
```

## Run from source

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

## Docker

The image is built for amd64 and arm64:

```console
$ docker run -d --name eduba -v eduba:/data/ipfs -p 4001:4001 -p 4001:4001/udp -p 127.0.0.1:5001:5001 -p 127.0.0.1:8080:8080 ghcr.io/gipplab/eduba
```

The same with Compose, from the [`docker-compose.yaml`](../docker-compose.yaml) of this repository:

```console
$ curl -O https://raw.githubusercontent.com/gipplab/eduba/master/docker-compose.yaml
$ docker compose up -d
```

The UI is then at http://127.0.0.1:5001/eduba. A node in a container opens no browser.
Port 5001 controls the node, so keep it bound to `127.0.0.1`. Port 8080 is the gateway of the node, which a click on a file in the UI leads to.

The first start sets the node up for Eduba: the image passes the `eduba` profile in `IPFS_PROFILE`. The data stays in the volume `eduba`.
For the `ipfs` commands in this document, use `docker exec eduba ipfs`, or `docker compose exec eduba ipfs` with Compose.

## From another machine

The UI is served on the RPC port, which controls the node and asks for no password. That is why only the machine the node runs on reaches it.

The safe way to it from another machine is a tunnel. For a node on a machine called `pi`:

```console
$ ssh -L 5001:127.0.0.1:5001 -L 8080:127.0.0.1:8080 pi
```

The UI is then at http://127.0.0.1:5001/eduba on the machine that runs `ssh`. The second port is the gateway of the node, which a click on a file leads to.
The node accepts the UI only under its own port number, so both ports have to be free on that machine: stop a node that runs there first.

On a network where every device is trusted, the node can answer without a tunnel. Have the RPC API and the gateway listen on the network, and allow the address the UI is opened by in [`API.HTTPHeaders`](config.md#apihttpheaders), here `192.168.1.20`:

```console
$ ipfs config Addresses.API /ip4/0.0.0.0/tcp/5001
$ ipfs config Addresses.Gateway /ip4/0.0.0.0/tcp/8080
$ ipfs config --json API.HTTPHeaders.Access-Control-Allow-Origin '["http://192.168.1.20:5001"]'
```

A node in a container listens on the network already. There the two ports are published without `127.0.0.1:` in front, and only the third command is needed.
After a restart the UI is at http://192.168.1.20:5001/eduba, and every device on that network controls the node.
A click on a file then leads to the gateway under the address the UI was opened by. While the gateway listens on the node alone, a UI that was opened from another machine does not open files.

## What it adds to Kubo

- On-demand pinning, see [docs/experimental-features.md](experimental-features.md#on-demand-pinning). The [`eduba` profile](config.md#eduba-profile) enables it, sets `Provide.Strategy` to `pinned` and the target to 3 other copies.
- The same CID for the same file on every node. The profile imports with the `unixfs-v1-2025` settings of [IPIP-0499](https://specs.ipfs.tech/ipips/ipip-0499/), where Kubo defaults to `unixfs-v0-2015`.
- The UI in `core/corehttp/eduba/`, embedded in the binary and served on the RPC port.
- `ipfs pin ondemand add --name` and `--from`, a display name and the node a file was taken from, stored with the registration.
- `ipfs pin ondemand ls --live --num-providers`, a live count that ends once it has found that many providers.
- `ipfs pin ondemand add --adopt`, which hands the pin of a file that was just added over to the checker.
- `ipfs pin ondemand check`, which has the checker look at a file now, where it would wait until its next check is due.
- A threshold below which a node keeps every copy, see below: [`OnDemandPinning.UnpinThreshold`](config.md#ondemandpinningunpinthreshold). The profile sets it to 70%.
- A rule for a node whose storage is full, see below: [`OnDemandPinning.MakeRoom`](config.md#ondemandpinningmakeroom). The profile turns it on.
- Visible nodes, see [`Eduba.Visible`](config.md#edubavisible). A visible node publishes the list of its files under its IPNS name, with the alias from [`Eduba.Alias`](config.md#edubaalias). `ipfs eduba nodes` finds visible nodes and `ipfs eduba show <peer ID>` reads what one publishes. The profile makes a node visible.
- A list of other nodes that stay in view until they are forgotten: `ipfs eduba peer` and [`Eduba.RememberNodes`](config.md#edubaremembernodes).
- Collaboration, see below: `ipfs eduba collab` and `ipfs eduba block`. A file that a collaborator stops listing waits before it goes: `ipfs eduba unlisted` and [`Eduba.DropDelay`](config.md#edubadropdelay).
- Trust in selected collaborators, see below: `ipfs eduba trust`. It extends a collaboration to the files that node took from others.
- An index of the single files behind what a node added, so that others find them by name, see [below](#search): `ipfs eduba index` and [`Eduba.Search`](config.md#edubasearch).
- A title, keywords, source and license for files and folders, see [below](#metadata): `ipfs eduba metadata`.
- Folders that can change, see [below](#live-collections): `ipfs eduba live`.
- Titles and keywords from an AI for that index, see [below](#keywords-from-an-ai): `ipfs eduba ai` and [`Eduba.AI`](config.md#edubaai). It is off until it is given a key.
- An invite code, see below: `ipfs eduba invite`. With it this node collaborates with everyone who accepts it.
- The launcher `bin/eduba`, with `bin/eduba.cmd` for a download on Windows. In a download it opens the UI in the browser, see [`EDUBA_BROWSER`](environment-variables.md#eduba_browser).
- Downloads for macOS, Linux and Windows, see the [README](../README.md#install). `bin/eduba-dist` packs them. The workflow `.github/workflows/eduba-build.yml`, started by hand in the Actions tab, builds them, starts each one on its own platform and publishes them as a release. It does not publish when a test in `.github/workflows/eduba-test.yml` fails.
- An image for Docker, see [above](#docker). The workflow `.github/workflows/eduba-docker.yml`, started by hand in the Actions tab, runs the same tests, builds it, starts it once and publishes it as `ghcr.io/gipplab/eduba`.

## How the UI maps to the node

"This node" lists the files and folders that are registered on this node.
The name of this node follows the heading. A click on it copies the peer ID of this node, and the pencil next to it sets `Eduba.Alias`.
A visible node without a name asks for one when the page opens, and again before it creates an invite code. "Later" leaves it without one.
The envelope creates the invite code of this node with the first click, `ipfs eduba invite new`, and copies it with every later one. The cross next to it withdraws the code, `ipfs eduba invite rm`.
A folder is added with its structure and counts as one entry.
A browser leaves out empty folders and follows symbolic links, so a folder that has either gets another CID in the UI than with `ipfs add -r`.
Files added in the UI are added with a pin, which `ipfs pin ondemand add --adopt` hands over to the checker. This node keeps them until it has to make room for files that matter more.

A list shows its first 10 entries, and "Show more" at its end adds as many again. Next to it, "per page" changes that to 20, 50 or 100, which the browser remembers. That holds for the files of this node, for what is in a folder and for the files of another node.
The field above the list finds files on every node that is listed, see [below](#search). The star in it is for the key of an [AI](#keywords-from-an-ai).
The page asks the node about copies and folders only for the entries it shows, so "Check now" counts the copies of those. It also has the node check them again, `ipfs pin ondemand check`, so that the count stays after the page is loaded anew.

A click on the name of a file opens it through the gateway of this node. A click on a folder shows what it holds.
Every entry starts with the same three icons: a file and a folder, what is in a folder, and the entries of another node.
The pencil gives it [metadata](#metadata), such as a title, and is bright once it has some.
The fingerprint copies its CID, or the IPNS name of a [live collection](#live-collections), and shows it while the pointer rests on it. "Add files" takes that as well as a link.
"Copy link" gives a link through the public gateway in [`Eduba.ShareGateway`](config.md#edubasharegateway), which opens in any browser. Without a gateway it is an `ipfs://` link.
On a narrow screen these two are in the dialog of the pencil.
The link to an entry inside a folder leads through that folder and ends with the name of the entry. Any other link carries no file name, so the UI asks for one when a file is added by its link.

Next to the name of a file is the name of the node it came from, which for a file that was added here is this node. A click on it copies the peer ID of that node.
The first icon is this device, the others are copies on other nodes. As many are drawn as `OnDemandPinning.ReplicationTargetMin` asks for, and a plus stands for more.
Every IPFS node that provides the file counts, whether it runs Eduba or not, for 12 hours after it was last found. The node looks again after 20 minutes at first and every 2 hours once nothing changes, see [`OnDemandPinning.CheckInterval`](config.md#ondemandpinningcheckinterval). "Check now" looks at once.
The node stops counting once a file has enough copies. While the UI is open it asks the node if such a file has one more, each file at most once an hour, with `ipfs pin ondemand ls --live --num-providers`.
An outlined icon is a copy that is still needed: fewer than `OnDemandPinning.ReplicationTargetMin` other nodes provide the file.
A grey one with a question mark is a copy the node does not know about: it has not asked the network yet, or got no answer.

"Other nodes" lists the visible nodes that were found, and the nodes that were added by their peer ID, `ipfs eduba peer add`.
The same field takes the invite code of another node, `ipfs eduba invite accept`. That node then collaborates with this one. This node collaborates with it only once its two rings are clicked.
An added node stays listed, also while it cannot be reached, until its cross forgets it. That also gives back an invite code that was accepted from it.
This node remembers every other one it has seen, `ipfs eduba peer seen`. One that is offline goes to the end of the list, with what it published last and when it was seen. [`Eduba.RememberNodes`](config.md#edubaremembernodes) switches that off.
A node was seen when it last renewed its [IPNS name](https://specs.ipfs.tech/ipns/ipns-record/), which it does every 4 hours while it runs, and with every change to what it publishes. So it can be offline for up to 5 hours before the list says so. The time is wrong for a node that changed its `Ipns.RecordLifetime`, and can be a day too early for one with an older version of Eduba.
Without a renewal the name expires after 48 hours. From then on the node has a cross that forgets it.
Next to its name a node shows how many files it has, and how many of those were added here: "all of yours", or for example "320 of your files". The files in its folders count as well, but not those of a folder that it does not have in full. A node with an older version of Eduba does not say how many those are, so for that one the entries of its list are counted.
A file of another node that is added from there, `ipfs eduba take`, is registered like any other, with `--from` set to that node. It goes by its title there, if it has one, and brings its [metadata](#metadata) along.
The two rings on a node start a collaboration, `ipfs eduba collab add`. Its cross then ends the collaboration first.
On a collaborator three rings take their place. They trust that node further, `ipfs eduba trust add`, and light up: this node then also replicates what that node took from others. Such a file names both nodes, as in "third via host", and a click copies the peer ID of the first.
The two pages on one of its files add that file alone. What was added here has a filled orange icon: an entry that says "added by you", everything in it when it is a folder, and a file that is listed by itself but is "in one of your folders". One that this node took from another node says "in your files".
In the files of this node, a file taken from another node shows the name of that node brighter than the name of this one.
Removing a file that a collaborator lists blocks it, `ipfs eduba block add`.

"Other nodes" shows them as a graph first, together with this node. A click on a node opens it in the list, where everything else described here is.
The larger the part of their files that two nodes have in common, the closer they are. An arrow leads from a node to one that it collaborates with, and a thick one to one that it trusts. A dotted one means that it only has some files from there.
A visible node publishes whom it collaborates with, unless [`Eduba.ShowCollaborators`](config.md#edubashowcollaborators) is off. Of a node that does not, the graph guesses it from where its files came from: a single file or folder gets a dotted arrow, and a collaboration that brought no files does not show.
The graph has up to 100 nodes, the list has all of them.

## Search

The field finds a file by words that are all in its name, its title or its keywords, by six or more characters of its fingerprint, or by a link to it.
The files of this node come first. Below them are the files inside its folders, and what other nodes have. A file that several nodes have is there once.
A file with a title goes by that, with its name next to it. Its keywords show while the pointer rests on it.

A folder is one entry in the list of a node and says nothing about its files. A visible node therefore publishes an index of all single files it added itself. `ipfs eduba index` shows the index of this node, and `ipfs eduba index <peer ID>` that of another one.
A search covers the nodes under "Other nodes" that were reached. Of a node without an index it finds only the entries of its list.
A new file is found on other nodes after a few minutes. This node reads what its collaborators publish every 5 minutes, and what others publish about every 10 minutes while the UI is open.

An index holds up to 100,000 files and 8 MB before it is compressed. The files beyond that are left out.
[`Eduba.Search`](config.md#edubasearch) switches the index off:

```console
$ ipfs config --json Eduba.Search false
```

### Metadata

The pencil of an entry, or `ipfs eduba metadata set`, describes a file or folder, also one that only other nodes have. After an upload the UI opens the same dialog for every new entry. All fields are optional:

- **Title:** this node shows it in place of the name. The content, the CID and the name stay as they are.
- **Keywords:** up to 30 words to find it by.
- **Source:** where it comes from. A link or a DOI can be clicked by others.
- **License:** what others may do with it, which a search shows. The UI offers those that let others keep and share a copy, and takes any other as text.

A visible node publishes its metadata in its index, where everyone can read it. Other nodes find the entry by it, and the dialog of the pencil shows what each node said.
A search shows the title and license that a node gave a file only if that node has the file, so nobody renames the files of others.

It takes the place of what an [AI](#keywords-from-an-ai) said about a file, or the node that the file was taken from. What is still missing comes from them, and what is cleared after that stays cleared. "Remove yours" goes back to everything they said.
What was taken from another node, by hand or by a collaboration, brings along what that node says about it, also about the files in a folder that it added itself. For that, this node mirrors the index of the other one: that of a collaborator within 5 minutes of a change, and any other every hour. So titles and keywords stay, and the files can still be searched here, when the other node is gone. This node passes on what came with its entries. A node has a say only about what was taken from it.
Removing a file in the UI removes its metadata too, but not that of the files inside a folder. `ipfs eduba metadata ls` lists all of it, and `ipfs eduba metadata rm` removes what was written on this node.
With [`Eduba.Search`](config.md#edubasearch) set to `false` it stays on this node.

### Keywords from an AI

A name like `106590.pdf` says little. With a key for the Gemini API, a node has an AI give its files a title and keywords, and publishes them in its index. Other nodes need no key to search them.
If a file states where it comes from or what license it is under, the AI adds that as well. The source is the DOI of the file, or without one its link, journal, publisher or website. An AI can be wrong, and the pencil corrects it.
The star in the search field takes the key and shows how far the node is. The commands are `ipfs eduba ai set`, `ipfs eduba ai show` and `ipfs eduba ai rm`. A free key comes from [AI Studio](https://aistudio.google.com/api-keys).

> [!IMPORTANT]
> With a key, everything that is added to this node is sent to Google. With a free key, Google can use the files to improve its products, and people may read them. Google asks for a paid key when an app is offered to people in the European Economic Area, Switzerland or the United Kingdom. See the [terms](https://ai.google.dev/gemini-api/terms).

There are exceptions:

- Files that were taken from other nodes are not sent.
- Archives, programs and other bytes of an unknown type are not sent. The node tells the type from the first bytes of a file, not from its name.
- Files over 20 MB are not sent. Of a text the first 100 KB are.
- In a folder with an `index.html` only the HTML pages are sent.

A file that is not sent, or that the AI cannot read, is found by its name. Every file is sent once. It is sent again only if the model could not read it and [`Eduba.AI.Model`](config.md#edubaaimodel) names another one, or if a newer version of Eduba asks the AI for more.
Up to 10 files share a request, and there is at most one request every 10 seconds. When the free quota is used up, the node waits and tries again after an hour at the latest.
New keywords are published once all files are done, and every hour until then.

No command and no page shows the key again, and it is sent only to the address that [`Eduba.AI.Endpoint`](config.md#edubaaiendpoint) had when it was entered.
Removing it stops the node from sending files. The keywords it has stay.

## How long a copy stays

A node keeps its copy of a file while fewer than 3 other nodes hold it. What it does once more nodes hold it depends on how full it is.
Its storage limit is 90% of `Datastore.StorageMax`, which is 9 GB unless it was changed.

- Below 70% of the limit the node keeps every copy. A spare copy costs nothing while there is room, and a copy that was never given up cannot be missed when other nodes leave.
- From 70% on, room is tight. The node releases its copy of a file that another node added and that more than 3 others hold: after 72 hours in which that stayed so, and one node after the other. The UI shows such a copy as "released soon". The node frees the space, and stops releasing once it is below 70% again.
- A file that was added here stays until the node is full. Then the rules of the next section apply.

The 70% are [`OnDemandPinning.UnpinThreshold`](config.md#ondemandpinningunpinthreshold). To release spare copies however much room there is, the copies of your own files included:

```console
$ ipfs config --json OnDemandPinning.UnpinThreshold 0
```

## When the storage is full

A node stores up to 90% of `Datastore.StorageMax`, which is 9 GB unless it was changed.
At that limit it does not stop collaborating and it drops nothing at random. It holds on to what matters most:

- A copy that the node is about to release anyway goes first: more other nodes hold the file than the target asks for.
- Then the files that were taken from other nodes go, and only after all of them the files that were added here.
- Within both, a file with more other copies goes before one with fewer. The last copy of a file is held the longest.
- A file gives way only to one that ranks above it, and only if that makes enough room. So a file of this node with no other copy is never given up, and a new file that does not rank higher waits with "no space left here".
- A file that was given up stays in the list. The node takes it again once it is needed and fits.

A file that is added here is kept first, since it is on the disk already, and room is made for it afterwards. Uploads are not refused, so a node that holds only its own files can grow past the limit.

The node frees the space itself: it runs the garbage collection of Kubo, at most every 20 minutes and after each time it gave something up. That removes every block without a pin, also what was fetched through the gateway.

Two things to know:

- The network lists a node as a holder for up to 48 hours after it dropped a file or went offline. A file can look better replicated than it is, and making room does not wait as releasing a surplus copy does.
- Of the holders of a file, the one closest to it treats its copy as the last one. So when several full nodes make room at the same time, one of them keeps the file.

To keep everything until there is room by itself, at the price of new files waiting:

```console
$ ipfs config --json OnDemandPinning.MakeRoom false
```

## Visible nodes

An Eduba node is visible unless it is told otherwise.
It publishes which files it replicates, and whoever has a CID can fetch the file from the nodes that hold it.
Only add files to a visible node that everyone may read.
It also publishes which other visible nodes it collaborates with and trusts, which [`Eduba.ShowCollaborators`](config.md#edubashowcollaborators) switches off.
Switching it off is one command and needs no restart:

```console
$ ipfs config --json Eduba.Visible false
```

The node then replaces its list with an empty one, and the UI shows "invisible" at the top. What others read before stays with them, and its collaborators keep its files for 72 hours more.

A repository that was set up for Eduba before nodes became visible stays invisible until the profile is applied again or the option is set to `true`.

## Live collections

A folder never changes under its CID. That makes it an archive: a link to it always shows the same files, so a paper can cite it.
A live collection is a folder that its owner can change. It has an [IPNS name](https://docs.ipfs.tech/concepts/ipns/) of its own, and a link to that always shows the current version.

In the UI a folder is an archive unless "Live collection" is ticked, in the dialog that opens after it was added or later with its pencil. An open live collection offers "Add files" and "Add folder", and a cross removes what is in it. What is added replaces what has the same name there.

```console
$ ipfs eduba live add <CID>
$ ipfs add -Q -w --pin=false paper.pdf
$ ipfs eduba live put <name> <CID of the folder around paper.pdf>
$ ipfs eduba live drop <name> drafts/old.pdf
$ ipfs eduba live ls
```

- Every change makes a new version, which is an entry like any other folder. It takes the place of the one before, with the same name and metadata, and shares the files that stayed the same. Two collections of a node cannot have exactly the same files.
- A collaborator takes the new version within 5 minutes, and lets go of the old one after its [`Eduba.DropDelay`](config.md#edubadropdelay). So what was removed stays there for 72 hours. Until a collaborator has the new version, only the owner has what is new in it.
- An archive stays when it becomes a live collection, as an entry of its own from the first change on. A folder that is ticked right after it was added, or made live with `--replace`, leaves no archive. "Archive this version", or `ipfs eduba live archive`, keeps a later version.
- Only the owner has the key that a change takes. Back it up with `ipfs key export`, by the name that `ipfs eduba live ls` shows. After `ipfs key import`, `ipfs eduba live add --key <key> <CID>` goes on from the version with that CID, also on another node. One that follows the collection has to unfollow it first. Use a key on one node at a time.
- A visible node lists the name next to the current version. The name of an invisible one is published too, but nobody finds it without the link.
- The DHT forgets a name that is not renewed for 48 hours. So the link stops working when the owner is offline for longer and nobody follows the collection, and works again once the owner is back.
- `ipfs eduba live rm`, or taking the tick off, ends a collection. The folder stays as an archive. The key is deleted, so only a backup of it brings the collection back.

### Follow a collection of another node

A node can replicate a live collection of another one without collaborating with it. In the list of that node, "Add to your files" asks whether to follow the collection or to keep only this version. Anywhere else its fingerprint is enough, by "Add files" in the UI or with a command:

```console
$ ipfs eduba live follow --name "Their papers" <name>
$ ipfs eduba live unfollow <name>
```

- The node looks for a new version every 5 minutes and replicates it like any other folder. The old one goes after [`Eduba.DropDelay`](config.md#edubadropdelay), and not before the new one is here.
- The owner decides what comes next, so follow only those you trust, as with a [collaboration](#collaborating).
- The node announces the name every 12 hours. So the link works as long as anybody follows the collection, for up to a year after the owner last signed it.
- `ipfs eduba live unfollow` keeps the current version as an archive of this node. Removing the collection ends the following as well, but the end of a collaboration with its owner does not.
- The collaborators of a node do not take what it follows, not even those that [trust](#trusting-a-collaborator) it. They can follow the collection themselves.

## Collaborating

Collaborating with a node is a matter of trust, so decide it with care.
This node registers every file the other node adds, now and later, without asking again: it fetches, stores and announces a file before anyone here has seen it.
Nothing is replicated this way until a collaboration is started, and there is none by default.

```console
$ ipfs eduba collab add <peer ID>
$ ipfs eduba collab ls
```

- The list of a collaborator is read every 5 minutes.
- A file it no longer lists is let go here too, but not at once. A list can get shorter by mistake, and a node that leaves may empty its list on the way out. The file stays for 72 hours, [`Eduba.DropDelay`](config.md#edubadropdelay), and goes when the list still lacks it after that. Listed again, it stays. `ipfs eduba unlisted` shows what is waiting, and the UI marks such a file as "released soon".
- Files that the collaborator took from third nodes are left out. Trusting a node does not extend to the nodes it trusts, unless you say so for that node, see [below](#trusting-a-collaborator).
- A file that is registered here already stays as it is, under the name it has here. It does not count as taken from the collaborator, so it stays when the collaborator drops it and when the collaboration ends. The same holds for a file taken from the collaborator once you add it here yourself.
- A node that cannot be reached keeps its place, and its files stay registered. That is the case collaboration is there for. A slow one holds up only its own files.

A single file is kept out with `ipfs eduba block add <CID>`, which also removes it here. `ipfs eduba block rm` lets it in again.

Ending a collaboration keeps the files that were taken from the node, or removes them:

```console
$ ipfs eduba collab rm <peer ID>
$ ipfs eduba collab rm --prune <peer ID>
```

Removing a file unpins it and stops this node from announcing it. The data leaves the disk with the next garbage collection: `ipfs repo gc`, or the one a full node runs to make room. What this node announced before stays in the DHT for up to 48 hours, and the list it published was readable by anyone in the meantime.

## Trusting a collaborator

A collaboration takes what the other node added itself. For a collaborator whose choices you trust, you can go one step further and also take what it took from other nodes: from the nodes it collaborates with, and the files it picked by hand.

```console
$ ipfs eduba trust add <peer ID>
$ ipfs eduba trust ls
```

- No collaborator is trusted by default, and neither is a node that came with the invite code. It is decided node by node.
- Whom a trusted node takes files from is its choice. Your node fetches, stores and announces those files without anyone here having chosen where they come from.
- It goes one step and ends there. What a trusted node was passed on by the nodes it trusts in turn is left out. So trust does not run along a chain of nodes, and no file is kept alive by two nodes that each hold it for the other.
- What the trusted node took from your node is left out too. A file you removed does not come back this way.
- A file that was passed on names both nodes: the collaborator it came through, and as its origin the node that one had it from. `ipfs pin ondemand ls` shows them as `from=` and `origin=`, and your node publishes both.
- The step is yours alone. For it to hold both ways, the other node takes it too.

Taking it back removes the files that were passed on and keeps the collaboration:

```console
$ ipfs eduba trust rm <peer ID>
```

Ending the collaboration ends the trust as well.

## Invite code

A collaboration goes one way: your node replicates the files of another node, and that node does nothing for yours.
An invite code offers this to everyone you pass it to. Your node collaborates with every node that accepts the code, without asking you again:

```console
$ ipfs eduba invite new
eduba1...
```

And on the other node:

```console
$ ipfs eduba invite accept eduba1...
```

- Your node finds a node that accepted the code within about 5 minutes and collaborates with it. `ipfs eduba invite welcome` looks at once.
- The other node does not collaborate with yours for that. It starts that itself if it wants to: with the two rings in its UI, or with `ipfs eduba collab add`.
- A node is taken in once. After you ended its collaboration, the code does not bring it back.
- The other node has yours in its list of other nodes and keeps the code with it. It gives the code back when it forgets your node, `ipfs eduba peer rm`.

A node has no code until it is given one. Without a code nobody is added this way.

One code is for all the people you pass it to, and nothing ties it to them. Whoever gets hold of it can make your node replicate what they publish, as every collaborator can. So pass it on as carefully as you would start a collaboration, and replace or withdraw it once it went further than it should:

```console
$ ipfs eduba invite new
$ ipfs eduba invite rm
```

Either way the old code brings in no more nodes, and a node that tries to accept it starts nothing. The collaborations it started stay until you end them, each with `ipfs eduba collab rm`.
What limits the harm of a code that got around is the rule for a full storage: files of other nodes never push out your own.

The code is not sent to your node. This is what travels, over IPNS and the DHT alone:

- The code holds the peer ID of your node and a secret. The secret is never published.
- Your node adds a seal to the list it publishes, derived from the secret. A node that is about to accept the code sees from it that the code is still good. A new code is published within seconds, and the other node looks for the seal for half a minute. Without it, it cannot tell a withdrawn code from a list that is not the latest, so it asks to try again later.
- A node that accepted the code adds a proof to its list, derived from the secret and both peer IDs. It takes the code to compute it, and it is of no use in the list of a third node.
- The nodes that accepted the code pin a small file, derived from the secret, and your node finds them among its providers. Any peer can provide that file, so your node takes in only a node whose list has the proof.

Both nodes have to be [visible](#visible-nodes). An invisible node publishes neither a seal nor a proof.

## Eduba and Kubo

Eduba is a project of its own and stays a fork of Kubo, whose changes it takes in from time to time.
What Kubo does works here too. For the node itself, its commands and its configuration see the [README of Kubo](https://github.com/ipfs/kubo#readme) and the other documents in this folder.

The workflows of Kubo and its Dependabot setup are left out here. A merge of Kubo reports those that changed there as deleted here: remove them again with `git rm`. The README takes the place of Kubo's, so keep it when a merge reports a conflict in it.
