package semanticsearch

import "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

// metrics.go does keep client and store metrics on one meter. It must not create instruments or
// spans; those live in client_metrics.go and the vector package.

const meterName = vector.MeterName
