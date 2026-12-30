// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

const testTrustedPlugin = "com.mattermost.weave"

// stubLogs accepts log calls with any number of key-value arguments.
func stubLogs(api *plugintest.API) {
	for _, level := range []string{"LogDebug", "LogInfo", "LogWarn", "LogError"} {
		for n := 1; n <= 15; n++ {
			args := make([]any, n)
			for i := range args {
				args[i] = mock.Anything
			}
			api.On(level, args...).Maybe()
		}
	}
}

func newBusTestPlugin(t *testing.T, config *Configuration) (*Plugin, *plugintest.API) {
	t.Helper()
	api := &plugintest.API{}
	stubLogs(api)
	p := NewPlugin()
	p.SetAPI(api)
	p.client = pluginapi.NewClient(api, &plugintest.Driver{})
	p.store = &pluginapi.MemoryStore{}
	if config.EncryptionKey == "" {
		config.EncryptionKey = testNewKey
	}
	p.setConfiguration(config)
	t.Cleanup(func() { api.AssertExpectations(t) })
	return p, api
}

type emittedEvent struct {
	name    string
	payload map[string]model.EventValue
	opts    *model.EmitOptions
}

// busRecorder records what the plugin registers with and emits to a fake event bus.
type busRecorder struct {
	mu      sync.Mutex
	groups  []model.EventGroup
	events  []model.EventDescriptor
	actions []model.ActionDescriptor
	emits   []emittedEvent
}

func (r *busRecorder) event(name string) (model.EventDescriptor, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.events {
		if d.Name == name {
			return d, true
		}
	}
	return model.EventDescriptor{}, false
}

func (r *busRecorder) action(actionType string) (model.ActionDescriptor, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.actions {
		if d.Type == actionType {
			return d, true
		}
	}
	return model.ActionDescriptor{}, false
}

func (r *busRecorder) emitted() []emittedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.emits)
}

func (r *busRecorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.groups, r.events, r.actions, r.emits = nil, nil, nil, nil
}

// expectEventBus makes api answer registrations like a server with the event bus enabled.
func expectEventBus(api *plugintest.API) *busRecorder {
	rec := &busRecorder{}
	api.On("ListEventContributions", (*model.EventCatalogOptions)(nil)).Return(&model.EventCatalog{}, nil).Maybe()
	api.On("RegisterEventGroup", mock.Anything).Run(func(args mock.Arguments) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.groups = append(rec.groups, args.Get(0).(model.EventGroup))
	}).Return(nil).Maybe()
	api.On("RegisterEvent", mock.Anything).Run(func(args mock.Arguments) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.events = append(rec.events, args.Get(0).(model.EventDescriptor))
	}).Return(nil).Maybe()
	api.On("RegisterAction", mock.Anything).Run(func(args mock.Arguments) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.actions = append(rec.actions, args.Get(0).(model.ActionDescriptor))
	}).Return(nil).Maybe()
	return rec
}

// expectEmits records emitted events and answers them with err.
func expectEmits(api *plugintest.API, rec *busRecorder, err error) *mock.Call {
	var result *model.EmitResult
	if err == nil {
		result = &model.EmitResult{}
	}
	return api.On("EmitEvent", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.emits = append(rec.emits, emittedEvent{
			name:    args.String(0),
			payload: args.Get(1).(map[string]model.EventValue),
			opts:    args.Get(3).(*model.EmitOptions),
		})
	}).Return(result, err)
}

// requireValidPayload checks an emitted payload against the event's registered fields, as the
// server does.
func requireValidPayload(t *testing.T, rec *busRecorder, e emittedEvent) {
	t.Helper()
	descriptor, ok := rec.event(e.name)
	require.True(t, ok, "event %s is not registered", e.name)
	_, err := model.ValidateEventPayload(descriptor.Fields, e.payload)
	require.NoError(t, err, "payload of %s", e.name)
}

func TestEventBusDescriptorsAreValid(t *testing.T) {
	for _, privateRepos := range []bool{false, true} {
		t.Run(map[bool]string{false: "private repos disabled", true: "private repos enabled"}[privateRepos], func(t *testing.T) {
			p, api := newBusTestPlugin(t, &Configuration{
				EnablePrivateRepo:        privateRepos,
				EventBusTrustedPluginIds: "com.mattermost.weave, com.example.other",
			})
			rec := expectEventBus(api)
			p.startEventBus()
			require.Equal(t, eventBusRegistered, p.eventBusStatus())

			require.Len(t, rec.groups, len(eventBusGroups))
			groupNames := map[string]bool{}
			for _, group := range rec.groups {
				require.NoError(t, group.IsValid())
				groupNames[group.Name] = true
			}

			require.Len(t, rec.events, len(busEvents))
			eventNames := map[string]bool{}
			for _, descriptor := range rec.events {
				d := descriptor
				require.NoError(t, d.Validate(), d.Name)
				require.False(t, eventNames[d.Name], "duplicate event %s", d.Name)
				eventNames[d.Name] = true
				require.True(t, groupNames[d.Group], "event %s has unknown group %s", d.Name, d.Group)

				for _, field := range d.Fields {
					if strings.HasSuffix(field.Key, "user_id") {
						require.Equal(t, model.EventFieldFormatID, field.Format, "%s.%s", d.Name, field.Key)
					}
				}

				isAccountEvent := d.Group == busGroupAccounts
				if privateRepos && !isAccountEvent {
					require.Equal(t, model.EventVisibilityAllowlist, d.Visibility, d.Name)
					require.Equal(t, []string{"com.mattermost.weave", "com.example.other"}, d.AllowedSubscribers, d.Name)
				} else {
					require.Equal(t, model.EventVisibilityAny, d.Visibility, d.Name)
					require.Empty(t, d.AllowedSubscribers, d.Name)
				}
			}

			require.Len(t, rec.actions, len(busActionDefs()))
			for _, descriptor := range rec.actions {
				d := descriptor
				require.NoError(t, d.Validate(), d.Type)
				require.True(t, groupNames[d.Group], "action %s has unknown group %s", d.Type, d.Group)
				require.Equal(t, []string{"com.mattermost.weave", "com.example.other"}, d.AllowedCallers, d.Type)
				require.Positive(t, d.TimeoutSeconds, d.Type)
				for _, emitted := range d.Emits {
					require.True(t, eventNames[emitted], "action %s emits unknown event %s", d.Type, emitted)
				}
			}
		})
	}
}

func TestEventBusSkipsActionsWithoutTrustedPlugins(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EnablePrivateRepo: true, EventBusTrustedPluginIds: " , bad/id , ab "})
	rec := expectEventBus(api)
	p.startEventBus()

	require.Equal(t, eventBusRegistered, p.eventBusStatus())
	api.AssertNotCalled(t, "RegisterAction", mock.Anything)
	require.Len(t, rec.events, len(busEvents))
	descriptor, ok := rec.event(eventIssueOpened)
	require.True(t, ok)
	require.Equal(t, model.EventVisibilityAllowlist, descriptor.Visibility)
	require.Empty(t, descriptor.AllowedSubscribers)
	require.NoError(t, descriptor.Validate())
}

func TestEventBusTrustedPlugins(t *testing.T) {
	for name, tc := range map[string]struct {
		value    string
		expected []string
	}{
		"empty":                {value: "", expected: nil},
		"default":              {value: "com.mattermost.weave", expected: []string{"com.mattermost.weave"}},
		"trims and dedupes":    {value: " com.mattermost.weave ,com.example.x\ncom.mattermost.weave ", expected: []string{"com.mattermost.weave", "com.example.x"}},
		"drops invalid IDs":    {value: "com.mattermost.weave, bad/id, ab", expected: []string{"com.mattermost.weave"}},
		"whitespace separated": {value: "com.example.a com.example.b", expected: []string{"com.example.a", "com.example.b"}},
	} {
		t.Run(name, func(t *testing.T) {
			config := &Configuration{EventBusTrustedPluginIds: tc.value}
			require.Equal(t, tc.expected, config.eventBusTrustedPlugins())
			for _, id := range tc.expected {
				require.True(t, config.isEventBusTrustedPlugin(id))
			}
			require.False(t, config.isEventBusTrustedPlugin(""))
		})
	}
}

func TestEventBusUnsupportedServer(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	api.On("ListEventContributions", (*model.EventCatalogOptions)(nil)).Return(nil, nil).Once()

	p.startEventBus()
	require.Equal(t, eventBusUnsupported, p.eventBusStatus())
	api.AssertNotCalled(t, "RegisterEventGroup", mock.Anything)

	// Even with a retry long overdue, the emit path makes no calls on an unsupported server.
	p.eventBus.lastAttempt.Store(0)
	p.emitAccountEvent(eventAccountConnected, model.NewId(), "octocat")
	p.emitWebhookEvent(testIssuesEvent("opened"), "delivery")
	api.AssertNumberOfCalls(t, "ListEventContributions", 1)
	api.AssertNotCalled(t, "EmitEvent", mock.Anything, mock.Anything, mock.Anything, mock.Anything)

	// The server was upgraded: the next configuration change registers.
	rec := expectEventBus(api)
	expectOnConfigurationChange(api, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin, EncryptionKey: testNewKey})
	require.NoError(t, p.OnConfigurationChange())
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
	require.Len(t, rec.events, len(busEvents))
}

// expectOnConfigurationChange stubs what OnConfigurationChange needs besides the event bus.
func expectOnConfigurationChange(api *plugintest.API, config *Configuration) {
	api.On("LoadPluginConfiguration", mock.Anything).Run(func(args mock.Arguments) {
		*args.Get(0).(*Configuration) = *config
	}).Return(nil).Maybe()
	api.On("PublishWebSocketEvent", mock.Anything, mock.Anything, mock.Anything).Maybe()
	api.On("GetBundlePath").Return("../..", nil).Maybe()
	api.On("RegisterCommand", mock.Anything).Return(nil).Maybe()
}

func TestEventBusEnabledAfterActivation(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	api.On("ListEventContributions", (*model.EventCatalogOptions)(nil)).Return(&model.EventCatalog{}, nil).Maybe()
	api.On("RegisterEventGroup", mock.Anything).Return(model.ErrEventBusDisabled).Once()

	p.startEventBus()
	require.Equal(t, eventBusUnavailable, p.eventBusStatus())

	// Within the retry interval the emit path doesn't retry.
	p.emitAccountEvent(eventAccountConnected, model.NewId(), "octocat")
	api.AssertNumberOfCalls(t, "RegisterEventGroup", 1)

	// An admin enables the bus, which changes the configuration.
	rec := expectEventBus(api)
	expectEmits(api, rec, nil)
	expectOnConfigurationChange(api, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin, EncryptionKey: testNewKey})
	require.NoError(t, p.OnConfigurationChange())
	require.Equal(t, eventBusRegistered, p.eventBusStatus())

	userID := model.NewId()
	p.emitAccountEvent(eventAccountConnected, userID, "octocat")
	emits := rec.emitted()
	require.Len(t, emits, 1)
	require.Equal(t, eventAccountConnected, emits[0].name)
	require.Equal(t, userID, emits[0].opts.OriginUserID)
	requireValidPayload(t, rec, emits[0])
}

func TestEventBusRetriesLazilyFromEmitPath(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	api.On("ListEventContributions", (*model.EventCatalogOptions)(nil)).Return(&model.EventCatalog{}, nil).Maybe()
	api.On("RegisterEventGroup", mock.Anything).Return(model.ErrEventBusDisabled).Once()
	p.startEventBus()
	require.Equal(t, eventBusUnavailable, p.eventBusStatus())

	rec := expectEventBus(api)
	expectEmits(api, rec, nil)
	p.eventBus.lastAttempt.Store(time.Now().Add(-eventBusRetryInterval).UnixNano())

	p.emitAccountEvent(eventAccountConnected, model.NewId(), "octocat")
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
	require.Len(t, rec.emitted(), 1)
}

func TestEventBusRetrySkipsWhileRegistrationRuns(t *testing.T) {
	p, _ := newBusTestPlugin(t, &Configuration{})
	p.eventBus.activated.Store(true)
	p.eventBus.status.Store(int32(eventBusUnavailable))

	p.eventBus.mu.Lock()
	defer p.eventBus.mu.Unlock()
	require.False(t, p.eventBusReady())
}

func TestEventBusDisabledAtRuntime(t *testing.T) {
	for name, emitErr := range map[string]error{
		"disabled":       model.ErrEventBusDisabled,
		"not registered": model.ErrEventNotRegistered,
	} {
		t.Run(name, func(t *testing.T) {
			p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
			rec := expectEventBus(api)
			expectEmits(api, rec, emitErr)
			p.startEventBus()

			p.emitAccountEvent(eventAccountConnected, model.NewId(), "octocat")
			require.Equal(t, eventBusUnavailable, p.eventBusStatus())

			p.emitAccountEvent(eventAccountConnected, model.NewId(), "octocat")
			p.emitWebhookEvent(testIssuesEvent("opened"), "delivery")
			require.Len(t, rec.emitted(), 1, "no emit while the bus is unavailable")
		})
	}
}

func TestEventBusRootRateLimitKeepsStatus(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	rec := expectEventBus(api)
	expectEmits(api, rec, model.ErrEventRootRateLimited.Wrapf("publisher github"))
	p.startEventBus()

	p.emitAccountEvent(eventAccountConnected, model.NewId(), "octocat")
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
	p.emitAccountEvent(eventAccountConnected, model.NewId(), "octocat")
	require.Len(t, rec.emitted(), 2)
}

func TestEventBusNoRegistrationAfterDeactivation(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	rec := expectEventBus(api)
	expectEmits(api, rec, nil).Maybe()
	p.startEventBus()
	registrations := len(rec.events)

	p.stopEventBus()
	require.Equal(t, eventBusInactive, p.eventBusStatus())

	p.registerEventBus()
	expectOnConfigurationChange(api, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin, EncryptionKey: testNewKey})
	require.NoError(t, p.OnConfigurationChange())
	p.emitAccountEvent(eventAccountConnected, model.NewId(), "octocat")

	require.Len(t, rec.events, registrations)
	require.Empty(t, rec.emitted())
	require.Equal(t, eventBusInactive, p.eventBusStatus())
}

func TestEventBusNotRegisteredBeforeActivation(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	expectOnConfigurationChange(api, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin, EncryptionKey: testNewKey})
	require.NoError(t, p.OnConfigurationChange())
	api.AssertNotCalled(t, "ListEventContributions", mock.Anything)
	require.Equal(t, eventBusInactive, p.eventBusStatus())
}

func TestEventBusConfigurationChangeUpdatesDescriptors(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	rec := expectEventBus(api)
	p.startEventBus()
	descriptor, _ := rec.event(eventPush)
	require.Equal(t, model.EventVisibilityAny, descriptor.Visibility)

	rec.reset()
	expectOnConfigurationChange(api, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin, EnablePrivateRepo: true, EncryptionKey: testNewKey})
	require.NoError(t, p.OnConfigurationChange())
	descriptor, _ = rec.event(eventPush)
	require.Equal(t, model.EventVisibilityAllowlist, descriptor.Visibility)
	require.Equal(t, []string{testTrustedPlugin}, descriptor.AllowedSubscribers)
}

func TestEmitAccountEventRetriesWithoutOriginUser(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	rec := expectEventBus(api)
	expectEmits(api, rec, model.ErrActingUserNotAllowed).Once()
	expectEmits(api, rec, nil).Once()
	p.startEventBus()

	userID := model.NewId()
	p.emitAccountEvent(eventAccountDisconnected, userID, "octocat")

	emits := rec.emitted()
	require.Len(t, emits, 2)
	require.Equal(t, userID, emits[0].opts.OriginUserID)
	require.Nil(t, emits[1].opts)
	require.Equal(t, userID, emits[1].payload["user_id"].Text)
	require.Equal(t, "octocat", emits[1].payload["github_login"].Text)
	requireValidPayload(t, rec, emits[1])
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
}

func TestEmitAccountEventIgnoresInvalidUser(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{})
	rec := expectEventBus(api)
	expectEmits(api, rec, nil).Maybe()
	p.startEventBus()

	p.emitAccountEvent(eventAccountConnected, "not-an-id", "octocat")
	require.Empty(t, rec.emitted())
}

func TestEmitDropsOversizedValues(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{})
	rec := expectEventBus(api)
	expectEmits(api, rec, nil)
	p.startEventBus()

	event := testPushEvent()
	longRef := "refs/heads/" + strings.Repeat("ü", model.EventTextMaxRunes)
	event.Ref = &longRef
	p.emitWebhookEvent(event, "delivery")

	emits := rec.emitted()
	require.Len(t, emits, 1)
	assert.NotContains(t, emits[0].payload, "ref")
	assert.Equal(t, "mattermost", emits[0].payload["owner"].Text)
	requireValidPayload(t, rec, emits[0])
}
