package daemon

import (
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/store"
)

// connectorDetail is the detail of a connector's change: whether the
// connector's url changed (GLOSSARY: Connector). A url change re-binds
// the connector's tokens (RFC 8707), where a change of any other setting
// does not, so the detail says which of the two the change was.
type connectorDetail struct {
	URLChanged bool `json:"url_changed"`
}

// connectorEvents is the connector events of one reload's Changes (ADR
// 0027, Connectors): one per connector the config gained or lost, and one
// per configured connector whose settings changed, each connector by
// name, in the order added, then changed, the url changes first, then
// removed, each list in the order config.Diff sorted it. A rename is a
// removal and an addition, so two events, and an unchanged connector
// makes none. A connector event sets no definition hash: it is about the
// connector, not a tool's definition. The startup apply is a diff from no
// config, whose table names every connector as Added; the caller records
// none of it. At and UserID are left for the writer.
func connectorEvents(ch config.Changes) []store.Event {
	events := make([]store.Event, 0, len(ch.Added)+len(ch.URLChanged)+len(ch.Changed)+len(ch.Removed))

	for _, name := range ch.Added {
		events = append(events, store.Event{Kind: store.EventConnectorAdded, Connector: name, Subject: name})
	}

	for _, name := range ch.URLChanged {
		events = append(events, store.Event{
			Kind: store.EventConnectorChanged, Connector: name, Subject: name,
			Detail: eventDetail(connectorDetail{URLChanged: true}),
		})
	}

	for _, name := range ch.Changed {
		events = append(events, store.Event{
			Kind: store.EventConnectorChanged, Connector: name, Subject: name,
			Detail: eventDetail(connectorDetail{URLChanged: false}),
		})
	}

	for _, name := range ch.Removed {
		events = append(events, store.Event{Kind: store.EventConnectorRemoved, Connector: name, Subject: name})
	}

	return events
}
