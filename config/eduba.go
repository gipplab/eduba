package config

import "time"

// DefaultEdubaDropDelay outlasts the 48 hours for which the DHT lists a node
// that left, as the grace period of on-demand pinning does.
const DefaultEdubaDropDelay = 72 * time.Hour

const (
	DefaultEdubaAIEndpoint = "https://generativelanguage.googleapis.com"
	DefaultEdubaAIModel    = "gemini-3.5-flash-lite"
)

// Eduba configures what an Eduba node shows to other nodes, and how it
// follows the ones it collaborates with.
type Eduba struct {
	// Visible publishes the list of this node's on-demand pins under its
	// IPNS name and announces the node, so that other nodes can find it.
	Visible Flag `json:",omitempty"`

	// ShowCollaborators adds to that list whom this node collaborates with and
	// whom it trusts, as far as those are visible themselves.
	ShowCollaborators Flag `json:",omitempty"`

	// Alias is the name that other nodes show for this node.
	Alias string `json:",omitempty"`

	// ShareGateway is the host of the public subdomain gateway that the
	// links copied in the UI go through. Without one they are ipfs:// links.
	ShareGateway string `json:",omitempty"`

	// DropDelay is how long a file stays after the collaborator it was taken
	// from stopped listing it.
	DropDelay OptionalDuration `json:",omitempty"`

	// RememberNodes keeps the nodes that were seen in the list of other
	// nodes while they are offline. The list stays on this node.
	RememberNodes Flag `json:",omitempty"`

	// Search lists the single files behind what this node added, also the
	// ones inside folders, so that other nodes find them by name.
	Search Flag `json:",omitempty"`

	// AI is asked to describe the files, once it has a key.
	AI EdubaAI `json:",omitzero"`
}

// EdubaAI is the service that describes files. It is off without a key, which
// is not part of the config: 'ipfs eduba ai set' stores it.
type EdubaAI struct {
	// Endpoint is the address of a service that speaks the Gemini API.
	Endpoint *OptionalString `json:",omitempty"`

	// Model is the name of the model to ask.
	Model *OptionalString `json:",omitempty"`
}
