// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/mattermost/mattermost/server/public/pluginapi/events"
)

// eventBusRetryInterval bounds how often the emit path retries a failed registration.
const eventBusRetryInterval = 5 * time.Minute

type eventBusStatus int32

const (
	eventBusInactive eventBusStatus = iota
	eventBusUnavailable
	eventBusUnsupported
	eventBusRegistered
)

func (s eventBusStatus) String() string {
	switch s {
	case eventBusUnavailable:
		return "unavailable"
	case eventBusUnsupported:
		return "unsupported"
	case eventBusRegistered:
		return "registered"
	default:
		return "inactive"
	}
}

type eventBusState struct {
	// mu serializes registration and deactivation.
	mu          sync.Mutex
	activated   atomic.Bool
	status      atomic.Int32
	lastAttempt atomic.Int64
}

func (p *Plugin) eventBusStatus() eventBusStatus {
	return eventBusStatus(p.eventBus.status.Load())
}

// startEventBus is called at the end of OnActivate, after the server has reset this plugin's
// registrations.
func (p *Plugin) startEventBus() {
	p.eventBus.activated.Store(true)
	p.registerEventBus()
}

func (p *Plugin) stopEventBus() {
	p.eventBus.mu.Lock()
	defer p.eventBus.mu.Unlock()
	p.eventBus.activated.Store(false)
	p.setEventBusStatus(eventBusInactive, nil)
}

// registerEventBus registers the plugin's groups, events and actions. It does nothing before
// OnActivate, because the server wipes registrations right before OnActivate runs.
func (p *Plugin) registerEventBus() {
	p.eventBus.mu.Lock()
	defer p.eventBus.mu.Unlock()
	p.registerEventBusLocked()
}

func (p *Plugin) registerEventBusLocked() {
	if !p.eventBus.activated.Load() {
		return
	}
	p.eventBus.lastAttempt.Store(time.Now().UnixNano())

	err := p.registerEventBusContributions()
	switch {
	case err == nil:
		p.setEventBusStatus(eventBusRegistered, nil)
	case errors.Is(err, pluginapi.ErrEventBusUnsupported):
		p.setEventBusStatus(eventBusUnsupported, nil)
	default:
		p.setEventBusStatus(eventBusUnavailable, err)
	}
}

func (p *Plugin) registerEventBusContributions() error {
	config := p.getConfiguration()
	trusted := config.eventBusTrustedPlugins()

	for _, group := range eventBusGroups {
		if err := p.client.Events.RegisterGroup(group); err != nil {
			return err
		}
	}
	for _, def := range busEvents {
		if err := p.client.Events.Register(def.descriptor(config.EnablePrivateRepo, trusted)); err != nil {
			return err
		}
	}

	// An action without AllowedCallers is callable by every plugin.
	if len(trusted) == 0 {
		return nil
	}
	for _, def := range busActionDefs() {
		if err := p.client.Actions.Register(def.descriptor(trusted), p.actionHandler(def)); err != nil {
			return err
		}
	}
	return nil
}

func (p *Plugin) setEventBusStatus(status eventBusStatus, err error) {
	previous := eventBusStatus(p.eventBus.status.Swap(int32(status)))
	if previous == status {
		return
	}
	p.logEventBusTransition(status, err)
}

// markEventBusUnavailable records that an emit found the bus gone, so the plugin stops emitting
// until the next registration.
func (p *Plugin) markEventBusUnavailable(err error) {
	if p.eventBus.status.CompareAndSwap(int32(eventBusRegistered), int32(eventBusUnavailable)) {
		p.logEventBusTransition(eventBusUnavailable, err)
	}
}

func (p *Plugin) logEventBusTransition(status eventBusStatus, err error) {
	switch status {
	case eventBusRegistered:
		p.client.Log.Info("Registered with the plugin event bus")
	case eventBusUnsupported:
		p.client.Log.Info("The server does not support the plugin event bus; checking again on the next configuration change")
	case eventBusUnavailable:
		switch {
		case err == nil:
			p.client.Log.Debug("The plugin event bus is unavailable")
		case errors.Is(err, model.ErrEventBusDisabled),
			errors.Is(err, model.ErrEventNotRegistered),
			errors.Is(err, pluginapi.ErrEventBusUnsupported):
			p.client.Log.Debug("The plugin event bus is unavailable", "reason", err.Error())
		default:
			p.client.Log.Warn("Failed to register with the plugin event bus", "error", err.Error())
		}
	case eventBusInactive:
		p.client.Log.Debug("Stopped using the plugin event bus")
	}
}

// eventBusReady reports whether events can be emitted. Callers check it before doing any work to
// build a payload. An unavailable bus is retried at most every eventBusRetryInterval, without
// waiting for a registration already in progress.
func (p *Plugin) eventBusReady() bool {
	switch p.eventBusStatus() {
	case eventBusRegistered:
		return true
	case eventBusUnavailable:
		if !p.eventBusRetryDue() || !p.eventBus.mu.TryLock() {
			return false
		}
		defer p.eventBus.mu.Unlock()
		if p.eventBusStatus() == eventBusUnavailable && p.eventBusRetryDue() {
			p.registerEventBusLocked()
		}
		return p.eventBusStatus() == eventBusRegistered
	default:
		return false
	}
}

func (p *Plugin) eventBusRetryDue() bool {
	return time.Since(time.Unix(0, p.eventBus.lastAttempt.Load())) >= eventBusRetryInterval
}

// emitRootEvent emits an event that starts a new chain. originUserID names the Mattermost user the
// chain acts for; the server refuses it unless an admin allowed this plugin to act on behalf of
// users, in which case the event is emitted without it.
func (p *Plugin) emitRootEvent(name string, payload events.Fields, originUserID string) {
	payload = p.dropOversizedValues(name, payload)

	var opts *model.EmitOptions
	if originUserID != "" {
		opts = &model.EmitOptions{OriginUserID: originUserID}
	}
	_, err := p.client.Events.EmitRoot(name, payload, opts)
	if opts != nil && errors.Is(err, model.ErrActingUserNotAllowed) {
		_, err = p.client.Events.EmitRoot(name, payload, nil)
	}

	switch {
	case err == nil:
	case errors.Is(err, model.ErrEventRootRateLimited):
		p.client.Log.Debug("Dropped an event refused by the event bus rate limit", "event", name)
	case errors.Is(err, model.ErrEventBusDisabled),
		errors.Is(err, model.ErrEventNotRegistered),
		errors.Is(err, pluginapi.ErrEventBusUnsupported):
		p.markEventBusUnavailable(err)
	default:
		p.client.Log.Warn("Failed to emit event", "event", name, "error", err.Error())
	}
}

// dropOversizedValues removes text values over the event cap. Truncating would silently point
// subscribers at a different ref or ID.
func (p *Plugin) dropOversizedValues(name string, payload events.Fields) events.Fields {
	var dropped []string
	for key, value := range payload {
		if value.Type.Normalize() == model.EventTypeText && utf8.RuneCountInString(value.Text) > model.EventTextMaxRunes {
			delete(payload, key)
			dropped = append(dropped, key)
		}
	}
	if len(dropped) > 0 {
		p.client.Log.Debug("Dropped event values over the length limit", "event", name, "keys", dropped)
	}
	return payload
}
