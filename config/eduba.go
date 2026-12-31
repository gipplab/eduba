package config

import "time"

// DefaultEdubaDropDelay outlasts the 48 hours for which the DHT lists a node
// that left, as the grace period of on-demand pinning does.
const DefaultEdubaDropDelay = 72 * time.Hour

// Eduba configures what an Eduba node shows to other nodes, and how it
// follows the ones it collaborates with.
type Eduba struct {
	// Visible publishes the list of this node's on-demand pins under its
	// IPNS name and announces the node, so that other nodes can find it.
	Visible Flag `json:",omitempty"`

	// Alias is the name that other nodes show for this node.
	Alias string `json:",omitempty"`

	// ShareGateway is the host of the public subdomain gateway that the
	// links copied in the UI go through. Without one they are ipfs:// links.
	ShareGateway string `json:",omitempty"`

	// DropDelay is how long a file stays after the collaborator it was taken
	// from stopped listing it.
	DropDelay OptionalDuration `json:",omitempty"`

	// Search lists the single files behind what this node added, also the
	// ones inside folders, so that other nodes find them by name.
	Search Flag `json:",omitempty"`
}
