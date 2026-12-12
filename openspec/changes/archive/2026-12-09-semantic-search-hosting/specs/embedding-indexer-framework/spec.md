# Spec Delta

## REMOVED Requirements

### Requirement: Plugin can declare event interest
**Reason**: Client-declared kind interest replaces host-compiled plugin interest specifications.
**Migration**: Use `semantic-search-client` declared interest and view-style pump requirements.

### Requirement: Plugin receives events in order
**Reason**: Ordered dispatch is now a property of the shared pump consumed by the semantic-search worker client.
**Migration**: Use `semantic-search-client` view-style pump and one-event-at-a-time callback requirements.

### Requirement: Plugin provides pre-computed vectors
**Reason**: Worker store applies replace plugin `EmbedAction` writes; BYO vectors remain required.
**Migration**: Use `semantic-search-service` atomic mutation and dimension validation requirements.

### Requirement: Consistency model is uniform with the views framework
**Reason**: The vector store moves into `semanticsearch`; current-state, atomic per-event writes and immediate deletes remain service requirements.
**Migration**: Use `semantic-search-service` atomic mutation and position requirements.

### Requirement: Plugin can set an embedding for an identity
**Reason**: `AppendEmbedding` is replaced by worker `Upsert` mutations in store applies.
**Migration**: Use `semantic-search-service` and `semantic-search-client` upsert apply requirements.

### Requirement: Plugin can replace embeddings for an identity
**Reason**: `ReplaceEmbeddings` has no separate wire analogue; upsert converges to current-state replacement.
**Migration**: Use `semantic-search-service` upsert apply requirements.

### Requirement: Plugin can delete embeddings for an identity
**Reason**: `DeleteEmbeddings` is replaced by worker `Delete` mutations scoped by encoding in store applies.
**Migration**: Use `semantic-search-service` and `semantic-search-client` delete apply requirements.

### Requirement: Framework owns database schema via migrations
**Reason**: Schema ownership moves to the semantic-search service and its migrations package.
**Migration**: Use `semantic-search-service` schema ownership requirements.

### Requirement: Normalized schema with join tables
**Reason**: The retired join-table model does not carry dimension-aware encoding scopes.
**Migration**: Use `semantic-search-service` `(encoder name, dimension)` encoding-scope requirements.

### Requirement: Encoder auto-registration on first use
**Reason**: Encoder registration is now first-write encoding-scope upsert with dimension.
**Migration**: Use `semantic-search-service` first-upsert encoding-scope requirements.

### Requirement: Multiple encoders per indexer
**Reason**: Multiple encoding scopes remain supported but are no longer a plugin capability.
**Migration**: Use `semantic-search-service` encoding-scope storage and search requirements.

### Requirement: Index is implicit (created on first write)
**Reason**: Index creation stays write-driven but belongs to the semantic-search store.
**Migration**: Use `semantic-search-service` first-upsert encoding-scope requirements.

### Requirement: Consumer locks prevent duplicate pumps
**Reason**: The PGCQRS consumer lock remains; the plugin-level description is retired.
**Migration**: Use `semantic-search-client` view-style pump consumer-lock requirements.

### Requirement: Indexer acquires lock before consuming events
**Reason**: Lock acquisition is handled by the client pump, not the service or an embedding indexer client.
**Migration**: Use `semantic-search-client` pump/consumer-lock requirements.

### Requirement: Indexer advances position after each event
**Reason**: Position advancement is a client pump and store requirement including skips and no-ops.
**Migration**: Use `semantic-search-client` pump and `semantic-search-service` position requirements.

### Requirement: Plugin errors stop processing
**Reason**: `indexer.HandlerError` recovery semantics are now specified for client pump store applies.
**Migration**: Use `semantic-search-client` recoverable/non-recoverable failure requirements.

### Requirement: Search service is embedded and optional
**Reason**: The embeddable text-query handler is replaced by gRPC store/query services with optional co-hosting.
**Migration**: Use `semantic-search-service` activation and gRPC API requirements.

### Requirement: Plugin provides query embedding for search
**Reason**: v1 search is BYO-vector; server/plugin query embedding is removed.
**Migration**: Supply `query_vector` through `semantic-search-service` query APIs.

### Requirement: Search is scoped to a specific indexer
**Reason**: Scoping is now expressed by `IndexScope` on the query API.
**Migration**: Use `semantic-search-service` scope-scoped search requirements.

### Requirement: Search requires encoder name and dimension
**Reason**: Encoding is a single `Encoding{encoder,dimension}` field; the old encoder/dimension parameters are retired.
**Migration**: Use `semantic-search-service` encoding-scope search requirements.

### Requirement: Search returns matching events
**Reason**: Free-text search is replaced by vector search over stored embeddings.
**Migration**: Use `semantic-search-service` search result requirements.

### Requirement: Search similarity is cosine
**Reason**: Cosine ranking moves with the vector store into the semantic-search service.
**Migration**: Use `semantic-search-service` cosine ranking and `min_score` requirements.

### Requirement: Search lag is reported
**Reason**: Lag reporting moves to `last_indexed_event_id`, version, and status in the semantic-search query API.
**Migration**: Use `semantic-search-service` staleness and version requirements.

### Requirement: Indexer operations emit traces
**Reason**: Tracing is now required for client pump callbacks, store applies, search, and version.
**Migration**: Use `semantic-search-service` and `semantic-search-client` observability requirements.

### Requirement: Indexer operations report metrics
**Reason**: Metrics are now attributed to index scope and encoding by the service and clients.
**Migration**: Use `semantic-search-service` and `semantic-search-client` observability requirements.

### Requirement: Plugin can be built from typed handlers
**Reason**: Typed plugin handlers and registered query encoders are retired with the plugin API.
**Migration**: Use `semantic-search-client` worker callbacks and BYO encoders.

### Requirement: One-call wiring resolves the transport's lock connectivity
**Reason**: The `embedding.With` pump-client constructor is replaced by semantic-search connectivity and clients.
**Migration**: Use `semantic-search-client` connectivity and `WithWorker`/`WithQuery` requirements.
