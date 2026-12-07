package config

// Eduba configures what an Eduba node shows to other nodes.
type Eduba struct {
	// Visible publishes the list of this node's on-demand pins under its
	// IPNS name and announces the node, so that other nodes can find it.
	Visible Flag `json:",omitempty"`

	// Alias is the name that other nodes show for this node.
	Alias string `json:",omitempty"`

	// ShareGateway is the host of the public subdomain gateway that the
	// links copied in the UI go through. Without one they are ipfs:// links.
	ShareGateway string `json:",omitempty"`
}
