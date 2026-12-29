package notify

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

type eventDefinition struct {
	event    contract.EventType
	template contract.Template
	data     *node
	staged   bool
}

type catalog struct {
	events      []contract.EventType
	staged      []contract.EventType
	test        contract.EventType
	definitions map[string]eventDefinition
	err         error
}

var eventCatalog = makeCatalog()

func makeCatalog() catalog {
	catalog := catalog{
		events: slices.Clone(contract.Types), staged: contract.StagedTypes(),
		test:        contract.EventType{ID: contract.Test, Description: "A test notification."},
		definitions: make(map[string]eventDefinition),
	}
	for _, event := range catalog.events {
		catalog.add(event, false)
	}
	catalog.add(catalog.test, false)
	for _, event := range catalog.staged {
		catalog.add(event, true)
	}
	return catalog
}

func (catalog *catalog) add(event contract.EventType, staged bool) {
	if _, exists := catalog.definitions[event.ID]; exists {
		catalog.err = errors.Join(catalog.err, fmt.Errorf("duplicate notification event %q", event.ID))
		return
	}
	template, ok := defaultTemplates[event.ID]
	if !ok || dataSchemas[event.ID] == nil {
		catalog.err = errors.Join(catalog.err, fmt.Errorf("notification event %q needs a default template and data schema", event.ID))
	}
	template.EventType = event.ID
	catalog.definitions[event.ID] = eventDefinition{event: event, template: template, data: dataSchemas[event.ID], staged: staged}
}

// EventTypes returns the subscribable notification types in API order.
func EventTypes(staged bool) []contract.EventType {
	types := slices.Clone(eventCatalog.events)
	if staged {
		types = append(types, eventCatalog.staged...)
	}
	return types
}

func lookupEvent(id string) (contract.EventType, bool) {
	entry, ok := eventCatalog.definitions[id]
	return entry.event, ok && id != eventCatalog.test.ID
}

type transport func(*Service, context.Context, *ent.NotificationTarget, string, contract.Envelope, bool) (outcome, error)

type transportGroup struct {
	drivers []notificationtarget.Impl
	send    transport
}

func registerTransports() (map[notificationtarget.Impl]transport, error) {
	groups := []transportGroup{
		{[]notificationtarget.Impl{notificationtarget.ImplWebhook}, (*Service).sendWebhook},
		{[]notificationtarget.Impl{notificationtarget.ImplScript}, (*Service).sendScript},
		{[]notificationtarget.Impl{notificationtarget.ImplAlertmanager}, func(s *Service, ctx context.Context, target *ent.NotificationTarget, _ string, _ contract.Envelope, test bool) (outcome, error) {
			return s.sendAlerts(ctx, target, test)
		}},
		{[]notificationtarget.Impl{notificationtarget.ImplEmail}, (*Service).sendEmail},
		{slices.DeleteFunc(slices.Clone(MessageDrivers), IsRefreshDriver), func(s *Service, ctx context.Context, target *ent.NotificationTarget, _ string, event contract.Envelope, _ bool) (outcome, error) {
			return s.sendMessage(ctx, target, event)
		}},
		{RefreshDrivers, func(s *Service, ctx context.Context, target *ent.NotificationTarget, _ string, _ contract.Envelope, test bool) (outcome, error) {
			// Durable deliveries use deliverRefresh. This is the test send.
			return s.sendRefresh(ctx, target, nil, test)
		}},
	}
	transports := make(map[notificationtarget.Impl]transport)
	for _, group := range groups {
		for _, driver := range group.drivers {
			if _, exists := transports[driver]; exists {
				return nil, fmt.Errorf("duplicate notification transport %q", driver)
			}
			transports[driver] = group.send
		}
	}
	return transports, nil
}

func (*Service) Name() string { return "notifications" }

func (s *Service) Register(r *registry.Registrar) error {
	if err := errors.Join(eventCatalog.err, s.transportError); err != nil {
		return err
	}
	for _, event := range EventTypes(true) {
		if err := r.Event(event); err != nil {
			return err
		}
	}
	kind := AlertsScheduleKind()
	return errors.Join(
		registry.Job(r, s.RouteWorker(), registry.JobOptions{Queues: []string{ScriptQueue}}),
		registry.Job(r, s.DeliverWorker(), registry.JobOptions{}),
		registry.Job(r, s.AlertsWorker(), registry.JobOptions{Schedule: &kind}),
	)
}

func AlertsScheduleKind() schedule.Kind {
	return schedule.Kind{Name: AlertsKind, Queue: Queue, UniqueOpts: AlertsUnique()}
}
