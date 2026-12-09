# Eduba

![The Eduba UI: the files of a node with their copies, and the other nodes](docs/eduba/overview.png)

Eduba keeps files alive by copying them.
A node keeps a copy of a file while too few others do, and lets go of it once enough others have it.

The name is Sumerian, *é-dub-ba*: the school where scribes kept texts alive by copying them.
Eduba is a fork of [Kubo](https://github.com/ipfs/kubo), so the files are in IPFS.

## Install

Take the archive for your platform from the [latest release](https://github.com/gipplab/eduba/releases/latest):

| Platform          | Archive                     |
|-------------------|-----------------------------|
| macOS, Apple chip | `eduba-darwin-arm64.tar.gz` |
| macOS, Intel chip | `eduba-darwin-amd64.tar.gz` |
| Linux, x86-64     | `eduba-linux-amd64.tar.gz`  |
| Linux, ARM        | `eduba-linux-arm64.tar.gz`  |
| Windows           | `eduba-windows-amd64.zip`   |

On macOS and Linux, unpack and start it in a terminal:

```console
$ tar -xzf eduba-darwin-arm64.tar.gz
$ eduba/eduba
```

On Windows, unpack the archive and double-click `eduba.cmd` in its `eduba` folder.

The UI is at http://127.0.0.1:5001/eduba.

<details>
<summary>If it does not start</summary>

- Eduba uses the same ports as Kubo, so stop a running Kubo or IPFS Desktop first.
- The builds are not signed. macOS starts a build that was unpacked with `tar` as above. After a double click on the archive it refuses instead, because it cannot check the files for malicious software. Close that message with "Done" and remove the mark of the download: `xattr -dr com.apple.quarantine ~/Downloads/eduba`.
- Windows may show "Windows protected your PC": choose "More info", then "Run anyway". When the firewall asks about `ipfs.exe`, allow it, so that other nodes can reach yours.

</details>

## Add files

![The dialog that takes files, folders or a link](docs/eduba/add.png)

Drop files or folders on the page, or add what someone shared by its link.
What you add is public: other nodes see it in the list of your node, and whoever has the link can fetch it.

## Follow the copies

Each file shows where its copies are: one on this device, and those on other nodes, of which three are enough.
An outline is a copy that is still needed.

## Collaborate

![The other nodes, with the files of one of them](docs/eduba/nodes.png)

Other nodes show what they hold.
Take single files from them, or collaborate with a node, the two rings, and replicate everything it adds.
An invite code, the envelope next to the name of your node, starts that in both directions with everyone you pass it to.

## More

- [Eduba in detail](docs/eduba.md): how long a copy stays, a full storage, collaborating, trust, invite codes, running from source.
- What Kubo does works here too, see the [README of Kubo](https://github.com/ipfs/kubo#readme).
- Dual-licensed under [Apache 2.0](LICENSE-APACHE) and [MIT](LICENSE-MIT), as Kubo is.
