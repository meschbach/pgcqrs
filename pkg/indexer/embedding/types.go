package embedding

import (
	"context"
	"encoding/json"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// Event wraps a pgcqrs envelope and the raw event body.
type Event struct {
	Envelope v1.Envelope
	Body     json.RawMessage
}

// Specification declares which events the plugin is interested in.
type Specification struct {
	// Domains is the list of domains to watch. If empty, may match all.
	Domains []string
	// Kinds is the list of event kinds to watch.
	Kinds []string
}

// AppendEmbedding adds a new embedding for the given identity.
type AppendEmbedding struct {
	Encoder  string
	Identity string
	Vector   []float32
	Text     string
	Metadata map[string]interface{}
}

// ReplaceEmbeddings removes all embeddings for the identity and inserts new ones.
type ReplaceEmbeddings struct {
	Encoder  string
	Identity string
	Vector   []float32
	Text     string
	Metadata map[string]interface{}
}

// DeleteEmbeddings removes all embeddings for the identity.
type DeleteEmbeddings struct {
	Encoder  string
	Identity string
}

// EmbedAction represents an action to take on embeddings.
type EmbedAction interface {
	isEmbedAction()
}

func (AppendEmbedding) isEmbedAction()   {}
func (ReplaceEmbeddings) isEmbedAction() {}
func (DeleteEmbeddings) isEmbedAction()  {}

// Plugin defines the interface for an embedding indexer plugin.
type Plugin interface {
	// Specification declares event interest.
	Specification() Specification
	// HandleEvent processes a single event in order.
	HandleEvent(ctx context.Context, event Event) ([]EmbedAction, error)
	// EmbedQuery embeds a search query using the specified encoder.
	EmbedQuery(ctx context.Context, query string, encoderName string) ([]float32, error)
}
