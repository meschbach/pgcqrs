package embedding

import (
	"encoding/json"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// Event is one pgcqrs event handed to Plugin.HandleEvent: the envelope
// carrying the stream position (the mutation version, analogous to the views
// framework's entity version) and the raw JSON body for the plugin to
// unmarshal as it sees fit.
type Event struct {
	Envelope v1.Envelope
	Body     json.RawMessage
}
