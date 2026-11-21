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
