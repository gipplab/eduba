# Eduba

![The Eduba UI: the files of a node with their copies, and the other nodes](docs/eduba/overview.png)

Eduba keeps files alive by copying them.
A node keeps a copy of a file while too few others do, and lets go of it once enough others have it.

The name is Sumerian, *é-dub-ba*: the school where scribes kept texts alive by copying them.
Eduba is a fork of [Kubo](https://github.com/ipfs/kubo), so the files are in IPFS.

## Install

On macOS and Linux, paste this into a terminal. It fetches the build for your machine and starts it:

```sh
curl -L "https://github.com/gipplab/eduba/releases/latest/download/eduba-$(uname -s | tr A-Z a-z)-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/').tar.gz" | tar -xz && eduba/eduba
```

On Windows, take `eduba-windows-amd64.zip` from the [latest release](https://github.com/gipplab/eduba/releases/latest), unpack it and double-click `eduba.cmd` in its `eduba` folder.

Eduba opens in your browser, at http://127.0.0.1:5001/eduba.

<details>
<summary>If it does not start</summary>

- Eduba uses the same ports as Kubo, so stop a running Kubo or IPFS Desktop first.
- A folder `eduba` that an earlier download by hand left behind can be in the way of the command. Move it to the Trash and run the command again.
- The builds are not signed. macOS therefore refuses an archive that came through a browser: "Apple could not verify "eduba" is free of malware that may harm your Mac or compromise your privacy." Choose "Done" and fetch the build as above, or remove the mark of the download: `xattr -dr com.apple.quarantine ~/Downloads/eduba`.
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
With an invite code, the envelope next to the name of your node, your node collaborates with everyone who accepts it.

## More

- [Eduba in detail](docs/eduba.md): how long a copy stays, a full storage, collaborating, trust, invite codes, running from source or in Docker.
- [What is new](docs/changelogs/eduba.md) in each build.
- What Kubo does works here too, see the [README of Kubo](https://github.com/ipfs/kubo#readme).
- Dual-licensed under [Apache 2.0](LICENSE-APACHE) and [MIT](LICENSE-MIT), as Kubo is.
