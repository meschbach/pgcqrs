package semanticsearch

import (
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/model"
	"go.opentelemetry.io/otel/attribute"
)

const meterName = model.MeterName

func metricsSet() *model.StoreMetrics {
	return model.MetricsSet()
}

func indexAttributes(index Index) []attribute.KeyValue {
	return model.IndexAttributes(index)
}

func encodingAttributes(encoding Encoding) []attribute.KeyValue {
	return model.EncodingAttributes(encoding)
}
