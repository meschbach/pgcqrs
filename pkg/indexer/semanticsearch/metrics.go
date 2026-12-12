package semanticsearch

// metrics.go scopes this package's client instruments to its own OpenTelemetry instrumentation
// scope. It must not create instruments or spans; those live in client_metrics.go and the vector
// package.

// instrumentationName is the OpenTelemetry instrumentation scope for this package. Store metrics
// remain on vector.MeterName and service metrics on the service package meter.
const instrumentationName = "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
