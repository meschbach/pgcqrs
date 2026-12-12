## MODIFIED Requirements

### Requirement: Projection name defaults to consumer name
The system SHALL use the projection name as the consumer name by default. An optional ConsumerName override is available for migration scenarios. The consumer name SHALL be independent of the holder identity: a custom holder (e.g., `WithHolder`) SHALL only label which instance holds the lock; the lock partition and stored consumer position SHALL be pinned to the consumer name.

#### Scenario: Default consumer name
- **GIVEN** a projection with `NewProjection("inventory", "items")`
- **WHEN** the Pump starts
- **THEN** the consumer name is "inventory"

#### Scenario: Override consumer name
- **GIVEN** a projection with `NewProjection("inventory", "items", ConsumerName("inventory-v2"))`
- **WHEN** the Pump starts
- **THEN** the consumer name is "inventory-v2"

#### Scenario: Custom holder does not change the lock partition
- **GIVEN** a projection with consumer name "inventory" whose stream has stored position 500 under consumer "inventory"
- **WHEN** the Pump starts with `WithHolder("pod-7")`
- **THEN** the lock partition is (domain, stream, "inventory") and the pump resumes from position 500
- **AND** ListLocks shows the lock held by "pod-7"

### Requirement: Pump drives the event processing loop
The system SHALL provide a `Pump` that manages the event processing loop: acquire the consumer lock via `Wire.WaitForLock`, resume from the position returned with the grant, watch events via `query2.Watch.TickWithID`, and heartbeat position after each event. The Pump runs in the developer's process.

#### Scenario: Pump acquires lock and starts processing
- **GIVEN** a Pump with a Wire and Indexer
- **WHEN** `Pump.Run(ctx)` is called
- **THEN** it acquires the consumer lock via `Wire.WaitForLock`, which returns the lock handle, the stored consumer position, and the server-derived heartbeat interval in one call
- **AND** calls `indexer.Query()` to build the query
- **AND** sets After on the query from the stored position
- **AND** starts the Watch loop

#### Scenario: Pump heartbeats after each event
- **GIVEN** a Pump processing events
- **WHEN** `query2.Watch.TickWithID(ctx)` returns event ID 500
- **THEN** the Pump calls `keepAlive.Heartbeat(ctx, 500)` to update position
- **AND** advances to the next event

#### Scenario: Pump resumes from last position
- **GIVEN** a Pump that previously processed events up to ID 500
- **WHEN** the Pump restarts and re-acquires the lock
- **THEN** `WaitForLock` returns the stored position 500 with the grant
- **AND** the Pump sets After=500 on the query
- **AND** resumes from event ID 501

#### Scenario: Recoverable handler error re-acquires and resumes
- **GIVEN** a Pump processing event ID 100 when a handler returns a recoverable error (per `HandlerError` semantics)
- **WHEN** the error surfaces from `TickWithID` dispatch
- **THEN** the Pump releases the lock, backs off, and re-acquires
- **AND** resumes from the stored position so event ID 100 is re-delivered, not skipped

#### Scenario: Pump stops on handler error
- **GIVEN** a Pump processing events
- **WHEN** a handler returns a non-recoverable error during `TickWithID` dispatch
- **THEN** the Pump stops processing
- **AND** returns the error to the caller
- **AND** the position reflects the last successfully processed event

#### Scenario: Pump handles lock loss
- **GIVEN** a Pump processing events
- **WHEN** the consumer lock expires (heartbeat failure)
- **THEN** the Pump signals lock loss, backs off, and re-acquires the lock rather than failing

#### Scenario: Heartbeat conflict reconciles position
- **GIVEN** a Pump heartbeating a position that is behind the server's recorded position
- **WHEN** the heartbeat returns a conflict
- **THEN** the Pump adopts the server's current position and continues
