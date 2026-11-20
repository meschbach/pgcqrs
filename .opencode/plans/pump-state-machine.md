# Pump State Machine Design

## Problem Statement

The current pump implementation treats lock acquisition as a one-shot operation and exits on any error. This is insufficient for production resilience:

- Multiple deployments compete for the same lock
- Network failures can cause heartbeat failures without actual lock loss
- Lock TTL can expire during extended network outages
- No observability into pump state (setup, watching, failed, etc.)

## Requirements

1. **Resilient lock management**: Re-acquire lock if lost, with exponential backoff
2. **Network resilience**: Distinguish between transient failures and actual lock loss using typed errors
3. **Observable state**: Event emitter for state changes (cheap when not in use)
4. **Backoff strategy**: Use `cenkalti/backoff/v5` with exponential backoff and jitter
5. **Graceful degradation**: Retry on recoverable errors, fail on unrecoverable

## API Analysis

### Lock Management API

The `Wire` interface provides:
- `TryAcquire(ctx, domain, stream, consumer, holder, ttl)`: Attempt to acquire lock
- `NewKeepAlive(ctx, domain, stream, consumer, holder)`: Create lock for heartbeating
- `GetPosition(ctx, domain, stream, consumer)`: Get stored position

The `Lock` interface provides:
- `Heartbeat(ctx, position)`: Send heartbeat, returns typed errors
- `Release(ctx)`: Release the lock

### Typed Errors

The API provides explicit error types for lock management:
- `LockExpiredError`: Lock TTL exceeded, must re-acquire
- `LockNotHeldError`: Lock stolen by another holder
- `HeartbeatConflictError`: Position conflict, refresh and retry
- `TTLTooLowError`: Configuration error
- `LockNotFoundError`: Lock not found

These errors allow precise classification of retryable vs. non-retryable conditions.

### Backoff Library

`github.com/cenkalti/backoff/v5` is already in `go.mod` as an indirect dependency. It provides:
- Exponential backoff with configurable intervals
- Jitter support (±10% randomization)
- `Permanent()` wrapper for non-retryable errors
- `RetryAfter()` for server-suggested delays
- Context-aware retry with `Retry(ctx, operation, opts...)`

## State Machine

### States

```
WaitingForLock    - Blocked waiting to acquire lock
Acquiring         - Lock acquired, setting up watch
Watching          - Actively processing events
LockLost          - Detected lock loss, will re-acquire
Failed            - Unrecoverable error
Closed            - Context done, exiting cleanly
```

### Transitions

```
[Initial] → WaitingForLock
WaitingForLock → Acquiring (lock acquired)
Acquiring → Watching (watch established)
Watching → LockLost (heartbeat failure, lock TTL exceeded)
Watching → Failed (unrecoverable error)
LockLost → WaitingForLock (backoff complete, retry)
Any → Closed (context canceled)
```

## Failure Modes and Recovery

### 1. Lock Not Available (Another Holder)

**Detection**: `TryAcquire` returns `Acquired: false`

**Recovery**:
- Transition to `WaitingForLock`
- Backoff: 1 second ± 10ms jitter
- Retry acquisition

**Implementation**:
```go
for {
    lockResult, err := p.wire.TryAcquire(ctx, domain, stream, consumer, p.holder, ttl)
    if err != nil {
        return err // network error, handled separately
    }
    if lockResult.Acquired {
        break // proceed to setup
    }
    // Lock held by another, wait with backoff
    p.setState(PumpStateWaitingForLock)
    if err := p.backoff(ctx); err != nil {
        return err // context canceled
    }
}
```

### 2. Heartbeat Failure (Lock Lost)

**Detection**: `Heartbeat` returns typed error

**Error types**:
- `LockExpiredError`: Lock TTL exceeded, must re-acquire
- `LockNotHeldError`: Lock stolen by another holder
- `HeartbeatConflictError`: Position conflict, carries `CurrentVersion` with the actual position
- Network errors: Transient, retry

**Recovery**:
- `LockExpiredError` or `LockNotHeldError`: Transition to `LockLost`, re-acquire
- `HeartbeatConflictError`: Use `error.CurrentVersion` as the actual position, retry heartbeat
- Network errors: Retry heartbeat (transient)

**Implementation**:
```go
if err := keepAlive.Heartbeat(ctx, eventID); err != nil {
    var expiredErr *v1.LockExpiredError
    var notHeldErr *v1.LockNotHeldError
    var conflictErr *v1.HeartbeatConflictError
    
    if errors.As(err, &expiredErr) || errors.As(err, &notHeldErr) {
        // Lock lost, must re-acquire
        p.setState(PumpStateLockLost)
        break
    }
    if errors.As(err, &conflictErr) {
        // Position conflict — CurrentVersion tells us the actual position
        // Retry heartbeat with updated position, no GetPosition() call needed
        eventID = conflictErr.CurrentVersion
        continue
    }
    // Network error or other transient issue, retry
    continue
}
```

### 3. Network Failure During Watch

**Detection**: `TickWithID` returns error

**Error types**:
- Network errors (connection reset, timeout, etc.): Transient, retry
- Context cancellation: Exit cleanly

**Recovery**:
- Network errors: Retry `TickWithID` (transient)
- Context cancellation: Exit cleanly
- If network failure persists and lock TTL expires, next heartbeat will detect lock loss

**Implementation**:
```go
eventID, err := watch.TickWithID(ctx)
if err != nil {
    if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
        // Context done, exit cleanly
        return false, nil
    }
    // Network error, retry
    continue
}
```

### 4. Setup Failure (Watch Creation)

**Detection**: `query.Watch(ctx)` returns error

**Recovery**:
- Release lock
- Transition to `WaitingForLock`
- Retry after backoff

**Implementation**:
```go
watch, err := query.Watch(ctx)
if err != nil {
    keepAlive.Release(ctx)
    p.setState(PumpStateWaitingForLock)
    if err := p.backoff(ctx); err != nil {
        return err
    }
    continue
}
```

## Backoff Strategy

**Library**: `github.com/cenkalti/backoff/v5` (already in go.mod)

**Configuration**:
- Initial interval: 1 second
- Max interval: 30 seconds
- Randomization factor: 0.1 (±10% jitter)
- Max elapsed time: 0 (retry forever until context cancellation)

**Implementation**:
```go
import "github.com/cenkalti/backoff/v5"

func (p *Pump) backoff(ctx context.Context) error {
    backoff := backoff.NewExponentialBackOff()
    backoff.InitialInterval = 1 * time.Second
    backoff.MaxInterval = 30 * time.Second
    backoff.MaxElapsedTime = 0
    backoff.RandomizationFactor = 0.1
    
    ticker := backoff.NewTicker(backoff)
    defer ticker.Stop()
    
    select {
    case <-ticker.C:
        return nil
    case <-ctx.Done():
        return ctx.Err()
    }
}
```

**Permanent errors**: Wrap non-retryable errors with `backoff.Permanent(err)` to stop retrying.

## Event Emitter

**Design**: Use `emitter.MutexDispatcher[PumpStateEvent]` from `go-junk-bucket`

**Events**:
```go
type PumpStateEvent struct {
    State    PumpState
    Previous PumpState
    Error    error  // non-nil if transition to Failed
}
```

**API**:
```go
// Subscribe to state changes
func (c *Client) OnStateChange(fn func(PumpStateEvent)) func()

// Get current state
func (c *Client) State() PumpState

// Wait for specific state
func (c *Client) WaitForState(ctx context.Context, state PumpState) error
```

**Implementation**:
```go
type Client struct {
    // ... existing fields
    state     atomic.Value  // PumpState
    emitter   *emitter.MutexDispatcher[PumpStateEvent]
}

func (c *Client) setState(state PumpState, err error) {
    previous := c.state.Load().(PumpState)
    c.state.Store(state)
    c.emitter.Emit(context.Background(), PumpStateEvent{
        State:    state,
        Previous: previous,
        Error:    err,
    })
}
```

## Error Classification

**Decision**: Implement `RetryableError` interface for error classification.

**Retryable errors** (default):
- Network errors (connection reset, timeout, etc.)
- `HeartbeatConflictError` (refresh position and retry)
- Transient server errors

**Non-retryable errors** (wrap in `backoff.Permanent()`):
- `LockExpiredError` (must re-acquire)
- `LockNotHeldError` (lock stolen, must re-acquire)
- `StreamNotFoundError` (configuration error)
- `TTLTooLowError` (configuration error)
- Context cancellation

**Implementation**:
```go
type RetryableError interface {
    Retryable() bool
}

func isRetryable(err error) bool {
    if err == nil {
        return false
    }
    if r, ok := err.(RetryableError); ok {
        return r.Retryable()
    }
    // Default: retry on unknown errors
    return true
}

// Example usage with backoff library
operation := func() (Lock, error) {
    lockResult, err := p.wire.TryAcquire(ctx, domain, stream, consumer, p.holder, ttl)
    if err != nil {
        if !isRetryable(err) {
            return nil, backoff.Permanent(err)
        }
        return nil, err
    }
    if !lockResult.Acquired {
        return nil, fmt.Errorf("lock held by %s", lockResult.HeldBy)
    }
    return lockResult.Lock, nil
}

lock, err := backoff.Retry(ctx, operation, backoff.WithBackOff(backoff))
```

## Pump Loop Structure

```go
func (p *Pump) RunWithDomainStream(ctx context.Context, domain, stream string) error {
    p.setState(PumpStateWaitingForLock, nil)
    
    for {
        // Phase 1: Acquire lock
        lock, err := p.acquireLock(ctx, domain, stream)
        if err != nil {
            return err // context canceled
        }
        
        // Phase 2: Setup watch
        p.setState(PumpStateAcquiring, nil)
        watch, keepAlive, err := p.setupWatch(ctx, domain, stream, lock)
        if err != nil {
            lock.Release(ctx)
            p.setState(PumpStateWaitingForLock, nil)
            if err := p.backoff(ctx); err != nil {
                return err
            }
            continue
        }
        
        // Phase 3: Watch loop
        p.setState(PumpStateWatching, nil)
        lockLost, err := p.runWatchLoop(ctx, watch, keepAlive)
        if err != nil {
            p.setState(PumpStateFailed, err)
            return err
        }
        
        if lockLost {
            p.setState(PumpStateLockLost, nil)
            p.setState(PumpStateWaitingForLock, nil)
            if err := p.backoff(ctx); err != nil {
                return err
            }
            continue
        }
        
        // Context done
        p.setState(PumpStateClosed, nil)
        return nil
    }
}
```

## Migration Path

1. **Phase 1**: Add state machine and event emitter (no behavior change)
2. **Phase 2**: Implement resilient lock acquisition with backoff
3. **Phase 3**: Implement lock loss detection and recovery
4. **Phase 4**: Add network resilience (retry vs. re-acquire)
5. **Phase 5**: Update tests to use `WaitForState` instead of timeouts

## Testing

### Unit Tests

- State transitions on lock acquisition failure
- State transitions on heartbeat failure
- State transitions on network failure
- Backoff timing and jitter
- Event emission on state changes

### Integration Tests

- Multiple pumps competing for same lock
- Lock loss and re-acquisition
- Network failure recovery
- State observability in tests

## Design Decisions

### 1. Lock TTL Check Granularity

**Decision**: Check lock status on every heartbeat failure, not periodically.

**Rationale**: The heartbeat API already provides explicit lock status responses:
- `RENEWED`: Lock is healthy
- `EXPIRED`: Lock TTL exceeded, must re-acquire
- `STOLEN`: Lock taken by another holder
- `CONFLICT`: Position conflict, refresh and retry

The `Heartbeat()` method returns typed errors (`LockExpiredError`, `LockNotHeldError`, `HeartbeatConflictError`) that directly indicate lock status. No need for separate `GetLock()` calls.

### 2. Backoff Strategy

**Decision**: Use `cenkalti/backoff/v5` library with exponential backoff.

**Rationale**:
- Library already in `go.mod` as indirect dependency
- Provides configurable exponential backoff with jitter
- Supports `Permanent()` errors to stop retrying
- Supports `RetryAfter()` for server-suggested delays

**Configuration**:
```go
backoff := backoff.NewExponentialBackOff()
backoff.InitialInterval = 1 * time.Second
backoff.MaxInterval = 30 * time.Second
backoff.MaxElapsedTime = 0 // retry forever
backoff.RandomizationFactor = 0.1 // ±10% jitter
```

### 3. Error Classification

**Decision**: Implement `RetryableError` interface for error classification.

**Retryable errors** (default):
- Network errors (connection reset, timeout, etc.)
- `HeartbeatConflictError` (refresh position and retry)
- Transient server errors

**Non-retryable errors** (wrap in `Permanent()`):
- `LockExpiredError` (must re-acquire)
- `LockNotHeldError` (lock stolen, must re-acquire)
- `StreamNotFoundError` (configuration error)
- `TTLTooLowError` (configuration error)
- Context cancellation

**Implementation**:
```go
type RetryableError interface {
    Retryable() bool
}

func isRetryable(err error) bool {
    if err == nil {
        return false
    }
    if r, ok := err.(RetryableError); ok {
        return r.Retryable()
    }
    // Default: retry on unknown errors
    return true
}
```

### 4. State Persistence

**Decision**: State does not survive pump restarts. Always start fresh.

**Rationale**:
- Pump is a transient process, not a persistent entity
- Position is persisted in the consumer store (via `GetPosition()`)
- Lock state is managed by the server
- On restart, pump re-acquires lock and resumes from stored position

## Open Questions (Resolved)

### Q1: Heartbeat conflict recovery
**Resolved**: Auto-refresh using `HeartbeatConflictError.CurrentVersion`.

The `CurrentVersion` field carries the server's actual position. The pump uses it directly to update its position and retry — no separate `GetPosition()` call needed.

### Q2: Maximum retry duration
**Resolved**: Retry forever until context cancellation.

The pump is a background loop that transforms events into cache state. It should run indefinitely until explicitly shut down.

### Q3: Lock acquisition timeout
**Resolved**: No timeout — retry forever until context cancellation.

This enables a warm standby pattern:
| Pod | State |
|-----|-------|
| Pod A | `Watching` (holds lock, processes events) |
| Pod B | `WaitingForLock` (retries with exponential backoff) |

With exponential backoff (1s initial, 30s max) and default 30s lock TTL:
- Pod B retries at most every 30s — negligible resource cost
- When Pod A fails, its lock TTL expires (~30s)
- Pod B's next `TryAcquire` succeeds within 1–30s
- Total failover: ~30–60s worst case

This is practical and provides a reasonable RTO for most use cases.
