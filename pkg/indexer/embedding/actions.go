package embedding

// EmbedAction is the plugin's vocabulary for what changed about an identity's
// embedding — the same separation the views framework keeps between
// ReduceResult and its event ID parameter. Actions do not carry the event ID:
// the indexer adapter applies them with the originating event's ID (the stored
// mutation version), so the plugin stays free of framework bookkeeping.
//
// Every action is scoped to one (index, encoder, identity) grain — the same
// grain as the store's UNIQUE(index_encoder_id, identity) constraint — and
// never affects the identity's embeddings under other encoders.
type EmbedAction interface {
	isEmbedAction()
}

// AppendEmbedding sets the embedding for the identity under the named encoder,
// atomically overwriting any existing embedding within the same index and
// encoder. The vector is plugin-provided and is not validated against any
// encoder-declared dimension; a length with no dimension table fails the store
// write with a clear error.
type AppendEmbedding struct {
	// Encoder names which encoder produced the vector, for journaling.
	Encoder string
	// Identity is the plugin's entity identifier the embedding belongs to.
	Identity string
	// Vector is the plugin-provided embedding.
	Vector []float32
	// Text is the source text stored alongside the vector for context.
	Text string
	// Metadata is plugin-provided JSONB stored with the embedding.
	Metadata map[string]interface{}
}

// ReplaceEmbeddings atomically removes any existing embedding for the identity
// within the same index and encoder and stores the new one. Under the
// single-current-embedding model it converges with AppendEmbedding for
// existing identities. It does not affect the identity's embeddings under
// other encoders.
type ReplaceEmbeddings struct {
	// Encoder names which encoder produced the vector, for journaling.
	Encoder string
	// Identity is the plugin's entity identifier the embedding belongs to.
	Identity string
	// Vector is the plugin-provided embedding.
	Vector []float32
	// Text is the source text stored alongside the vector for context.
	Text string
	// Metadata is plugin-provided JSONB stored with the embedding.
	Metadata map[string]interface{}
}

// DeleteEmbeddings removes the embedding for the identity within the same
// index and encoder immediately — no tombstone, matching the views framework's
// delete semantics. It does not affect the identity's embeddings under other
// encoders; identity-wide removal composes from one delete per encoder the
// plugin uses.
type DeleteEmbeddings struct {
	// Encoder names the encoder whose embedding for the identity is removed.
	Encoder string
	// Identity is the plugin's entity identifier being removed.
	Identity string
}

func (AppendEmbedding) isEmbedAction()   {}
func (ReplaceEmbeddings) isEmbedAction() {}
func (DeleteEmbeddings) isEmbedAction()  {}
