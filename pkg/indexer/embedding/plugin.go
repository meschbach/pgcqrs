package embedding

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// Specification declares which events the plugin is interested in.
type Specification struct {
	// Domains is a dispatch guard, not a fan-out: the framework never spawns
	// pumps across domains itself — the host's binary decides which partitions
	// to run — so when a non-empty domain list is declared, the indexer skips
	// (does not dispatch) events from partitions outside the list, protecting
	// a plugin from being wired to a partition it did not ask for. An empty
	// list matches every domain the host runs the pump for.
	Domains []string
	// Kinds selects which events are dispatched to the plugin: the indexer
	// registers one query handler per declared kind. Only declared kinds reach
	// HandleEvent.
	Kinds []string
}

// Plugin is the extension point for building an embedding indexer. The host
// binary implements it and compiles the framework around it.
type Plugin interface {
	// Specification declares event interest: the kinds that drive dispatch,
	// and the domains guarding it.
	Specification() Specification
	// HandleEvent processes a single event, in stream order, one at a time.
	// The plugin maintains its own projection state; replay from the consumer
	// position rebuilds it. The returned actions are the plugin's vocabulary
	// for what changed; the originating event's ID travels separately.
	//
	// Error semantics follow indexer.HandlerError: returning a recoverable
	// error (e.g. *indexer.RecoverableError) releases the lock and resumes
	// from the stored position after backoff; any other error fails the pump.
	// The framework never skips a failed event.
	HandleEvent(ctx context.Context, event Event) ([]EmbedAction, error)
	// EmbedQuery embeds search query text using the named encoder. The search
	// handler calls this to embed incoming queries; the framework keeps no
	// encoder registry of its own.
	EmbedQuery(ctx context.Context, query string, encoderName string) ([]float32, error)
}

// PluginOption configures a plugin built by NewPlugin.
type PluginOption func(*builtPlugin)

// OnKind registers a typed handler for the given event kind: the handler
// receives the JSON-decoded event payload and the envelope, mirroring
// views.OnKind. Registering the same kind twice replaces the prior handler.
func OnKind[T any](kind string, handler func(ctx context.Context, e v1.Envelope, evt *T) ([]EmbedAction, error)) PluginOption {
	return func(p *builtPlugin) {
		p.handlers[kind] = func(ctx context.Context, e v1.Envelope, raw json.RawMessage) ([]EmbedAction, error) {
			var evt T
			if err := json.Unmarshal(raw, &evt); err != nil {
				return nil, fmt.Errorf("unmarshal event %s: %w", kind, err)
			}
			return handler(ctx, e, &evt)
		}
	}
}

// OnEncoder registers the query-embedding function for an encoder name: the
// plugin routes EmbedQuery here by name. Registering the same name twice
// replaces the prior function.
func OnEncoder(name string, embed func(ctx context.Context, query string) ([]float32, error)) PluginOption {
	return func(p *builtPlugin) {
		p.encoders[name] = embed
	}
}

// WithDomains sets the domain guard: the built plugin skips dispatch for
// partitions outside the list. An empty list (the default) matches every
// domain the host runs the pump for.
func WithDomains(domains ...string) PluginOption {
	return func(p *builtPlugin) {
		p.domains = domains
	}
}

// NewPlugin builds a Plugin from typed handler and encoder registrations, the
// pattern of views.NewProjection: the specification's kind list derives from
// the registered handlers, so the host never repeats it. The Plugin interface
// remains the low-level escape hatch for plugins wanting full control.
func NewPlugin(opts ...PluginOption) Plugin {
	p := &builtPlugin{
		handlers: make(map[string]func(context.Context, v1.Envelope, json.RawMessage) ([]EmbedAction, error)),
		encoders: make(map[string]func(context.Context, string) ([]float32, error)),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// builtPlugin is the plugin NewPlugin assembles.
type builtPlugin struct {
	domains  []string
	handlers map[string]func(context.Context, v1.Envelope, json.RawMessage) ([]EmbedAction, error)
	encoders map[string]func(context.Context, string) ([]float32, error)
}

// Specification declares the built interest: kinds derive from the registered
// handlers, domains from WithDomains.
func (p *builtPlugin) Specification() Specification {
	kinds := make([]string, 0, len(p.handlers))
	for kind := range p.handlers {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return Specification{Domains: p.domains, Kinds: kinds}
}

// HandleEvent dispatches one event to the handler registered for its kind.
// The pump delivers events one at a time, in stream order.
func (p *builtPlugin) HandleEvent(ctx context.Context, event Event) ([]EmbedAction, error) {
	handler, ok := p.handlers[event.Envelope.Kind]
	if !ok {
		return nil, fmt.Errorf("unexpected kind %q", event.Envelope.Kind)
	}
	return handler(ctx, event.Envelope, event.Body)
}

// EmbedQuery embeds the query with the function registered for the encoder.
func (p *builtPlugin) EmbedQuery(ctx context.Context, query, encoderName string) ([]float32, error) {
	embed, ok := p.encoders[encoderName]
	if !ok {
		return nil, fmt.Errorf("unknown encoder %q", encoderName)
	}
	return embed(ctx, query)
}

// compile-time check that the builder's product satisfies the extension point.
var _ Plugin = (*builtPlugin)(nil)
