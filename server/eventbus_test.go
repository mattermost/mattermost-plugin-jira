// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

const testTrustedPlugin = "com.mattermost.weave"

// memKV is an in-memory plugin KV store with the expiry of each key.
type memKV struct {
	mu       sync.Mutex
	values   map[string][]byte
	expiries map[string]int64
	gets     int
}

func expectKV(api *plugintest.API) *memKV {
	kv := &memKV{values: map[string][]byte{}, expiries: map[string]int64{}}
	api.On("KVGet", mock.AnythingOfType("string")).Return(func(key string) ([]byte, *model.AppError) {
		kv.mu.Lock()
		defer kv.mu.Unlock()
		kv.gets++
		return kv.values[key], nil
	}).Maybe()
	api.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.Anything, mock.Anything).Return(
		func(key string, value []byte, options model.PluginKVSetOptions) (bool, *model.AppError) {
			kv.mu.Lock()
			defer kv.mu.Unlock()
			kv.values[key] = value
			kv.expiries[key] = options.ExpireInSeconds
			return true, nil
		}).Maybe()
	return kv
}

func (kv *memKV) keys() []string {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	keys := make([]string, 0, len(kv.values))
	for key := range kv.values {
		keys = append(keys, key)
	}
	return keys
}

func (kv *memKV) getCount() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.gets
}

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

func newBusTestPlugin(t *testing.T, ec externalConfig) (*Plugin, *plugintest.API) {
	t.Helper()
	api := &plugintest.API{}
	stubLogs(api)
	p := &Plugin{}
	p.SetAPI(api)
	p.client = pluginapi.NewClient(api, &plugintest.Driver{})
	p.updateConfig(func(conf *config) {
		conf.externalConfig = ec
		conf.mattermostSiteURL = "https://mattermost.example.com"
	})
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

// expectOnConfigurationChange stubs what OnConfigurationChange needs besides the event bus.
func expectOnConfigurationChange(api *plugintest.API, ec externalConfig) {
	api.On("LoadPluginConfiguration", mock.Anything).Run(func(args mock.Arguments) {
		*args.Get(0).(*externalConfig) = ec
	}).Return(nil).Maybe()
	api.On("GetConfig").Return(&model.Config{}).Maybe()
}

func TestEventBusDescriptorsAreValid(t *testing.T) {
	for _, privateContent := range []bool{false, true} {
		t.Run(map[bool]string{false: "secured content hidden", true: "secured content shared"}[privateContent], func(t *testing.T) {
			p, api := newBusTestPlugin(t, externalConfig{
				SecurityLevelEmptyForJiraSubscriptions: !privateContent,
				EventBusTrustedPluginIds:               "com.mattermost.weave, com.example.other",
			})
			rec := expectEventBus(api)
			p.startEventBus()
			require.Equal(t, eventBusRegistered, p.eventBusStatus())

			groupNames := map[string]bool{}
			for _, group := range rec.groups {
				require.NoError(t, group.IsValid())
				require.False(t, groupNames[group.Name], "duplicate group %s", group.Name)
				groupNames[group.Name] = true
			}

			require.Len(t, rec.events, len(busEvents))
			eventNames := map[string]bool{}
			usedGroups := map[string]bool{}
			for _, descriptor := range rec.events {
				d := descriptor
				require.NoError(t, d.Validate(), d.Name)
				require.False(t, eventNames[d.Name], "duplicate event %s", d.Name)
				eventNames[d.Name] = true
				require.True(t, groupNames[d.Group], "event %s has unknown group %s", d.Name, d.Group)
				usedGroups[d.Group] = true

				for _, field := range d.Fields {
					require.NotEmpty(t, field.Description, "%s.%s", d.Name, field.Key)
					if strings.HasSuffix(field.Key, "user_id") || field.Key == "channel_id" || field.Key == "team_id" {
						require.Equal(t, model.EventFieldFormatID, field.Format, "%s.%s", d.Name, field.Key)
					}
				}

				if privateContent && d.Group != busGroupAccounts {
					require.Equal(t, model.EventVisibilityAllowlist, d.Visibility, d.Name)
					require.Equal(t, []string{"com.mattermost.weave", "com.example.other"}, d.AllowedSubscribers, d.Name)
				} else {
					require.Equal(t, model.EventVisibilityAny, d.Visibility, d.Name)
					require.Empty(t, d.AllowedSubscribers, d.Name)
				}
			}

			require.Len(t, rec.actions, len(busActionDefs()))
			actionTypes := map[string]bool{}
			for _, descriptor := range rec.actions {
				d := descriptor
				require.NoError(t, d.Validate(), d.Type)
				require.False(t, actionTypes[d.Type], "duplicate action %s", d.Type)
				actionTypes[d.Type] = true
				require.True(t, groupNames[d.Group], "action %s has unknown group %s", d.Type, d.Group)
				usedGroups[d.Group] = true
				require.Equal(t, 1, d.Version, d.Type)
				require.Equal(t, []string{"com.mattermost.weave", "com.example.other"}, d.AllowedCallers, d.Type)
				require.NotZero(t, d.TimeoutSeconds, d.Type)
				for _, name := range d.Emits {
					require.True(t, eventNames[name], "action %s emits unknown event %s", d.Type, name)
				}
				for _, field := range slices.Concat(d.Fields, d.Results) {
					require.NotEmpty(t, field.Description, "%s.%s", d.Type, field.Key)
					if strings.HasSuffix(field.Key, "user_id") || strings.HasSuffix(field.Key, "post_id") || field.Key == "channel_id" {
						require.Equal(t, model.EventFieldFormatID, field.Format, "%s.%s", d.Type, field.Key)
					}
				}
			}

			for name := range groupNames {
				require.True(t, usedGroups[name], "group %s is registered but unused", name)
			}
		})
	}
}

func TestEventBusActionsNeedTrustedCallers(t *testing.T) {
	p, api := newBusTestPlugin(t, externalConfig{EventBusTrustedPluginIds: " "})
	rec := expectEventBus(api)
	p.startEventBus()
	require.Equal(t, eventBusRegistered, p.eventBusStatus())

	require.Empty(t, rec.actions)
	require.Len(t, rec.events, len(busEvents))
	var groups []string
	for _, group := range rec.groups {
		groups = append(groups, group.Name)
	}
	require.ElementsMatch(t, []string{busGroupIssues, busGroupAccounts, busGroupSubscriptions}, groups)
}

func TestEventBusUnsupportedServer(t *testing.T) {
	p, api := newBusTestPlugin(t, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	api.On("ListEventContributions", (*model.EventCatalogOptions)(nil)).Return(nil, nil).Once()

	p.startEventBus()
	require.Equal(t, eventBusUnsupported, p.eventBusStatus())
	api.AssertNotCalled(t, "RegisterEventGroup", mock.Anything)

	// Even with a retry long overdue, the emit path makes no calls on an unsupported server.
	p.eventBus.lastAttempt.Store(0)
	require.False(t, p.eventBusReady())
	api.AssertNumberOfCalls(t, "ListEventContributions", 1)

	// The server was upgraded: the next configuration change registers.
	rec := expectEventBus(api)
	expectOnConfigurationChange(api, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	require.NoError(t, p.OnConfigurationChange())
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
	require.Len(t, rec.events, len(busEvents))
}

func TestEventBusEnabledAfterActivation(t *testing.T) {
	p, api := newBusTestPlugin(t, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	api.On("ListEventContributions", (*model.EventCatalogOptions)(nil)).Return(&model.EventCatalog{}, nil).Maybe()
	api.On("RegisterEventGroup", mock.Anything).Return(model.ErrEventBusDisabled).Once()

	p.startEventBus()
	require.Equal(t, eventBusUnavailable, p.eventBusStatus())

	// Within the retry interval the emit path doesn't retry.
	require.False(t, p.eventBusReady())
	api.AssertNumberOfCalls(t, "RegisterEventGroup", 1)

	// An admin enables the bus, which changes the configuration.
	rec := expectEventBus(api)
	expectOnConfigurationChange(api, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	require.NoError(t, p.OnConfigurationChange())
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
	require.Len(t, rec.events, len(busEvents))
}

func TestEventBusRetriesLazilyFromEmitPath(t *testing.T) {
	p, api := newBusTestPlugin(t, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	api.On("ListEventContributions", (*model.EventCatalogOptions)(nil)).Return(&model.EventCatalog{}, nil).Maybe()
	api.On("RegisterEventGroup", mock.Anything).Return(model.ErrEventBusDisabled).Once()
	p.startEventBus()
	require.Equal(t, eventBusUnavailable, p.eventBusStatus())

	expectEventBus(api)
	p.eventBus.lastAttempt.Store(time.Now().Add(-eventBusRetryInterval).UnixNano())

	require.True(t, p.eventBusReady())
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
}

func TestEventBusRetrySkipsWhileRegistrationRuns(t *testing.T) {
	p, _ := newBusTestPlugin(t, externalConfig{})
	p.eventBus.activated.Store(true)
	p.eventBus.status.Store(int32(eventBusUnavailable))

	p.eventBus.mu.Lock()
	defer p.eventBus.mu.Unlock()
	require.False(t, p.eventBusReady())
}

func TestEventBusNoRegistrationAfterDeactivation(t *testing.T) {
	p, api := newBusTestPlugin(t, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	rec := expectEventBus(api)
	p.startEventBus()
	registrations := len(rec.events)

	p.stopEventBus()
	require.Equal(t, eventBusInactive, p.eventBusStatus())

	p.registerEventBus()
	expectOnConfigurationChange(api, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	require.NoError(t, p.OnConfigurationChange())

	require.Len(t, rec.events, registrations)
	require.Equal(t, eventBusInactive, p.eventBusStatus())
	require.False(t, p.eventBusReady())
}

func TestEventBusNotRegisteredBeforeActivation(t *testing.T) {
	p, api := newBusTestPlugin(t, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	expectOnConfigurationChange(api, externalConfig{EventBusTrustedPluginIds: testTrustedPlugin})
	require.NoError(t, p.OnConfigurationChange())
	api.AssertNotCalled(t, "ListEventContributions", mock.Anything)
	require.Equal(t, eventBusInactive, p.eventBusStatus())
}

func TestEventBusConfigurationChangeUpdatesDescriptors(t *testing.T) {
	p, api := newBusTestPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true, EventBusTrustedPluginIds: testTrustedPlugin})
	rec := expectEventBus(api)
	p.startEventBus()
	descriptor, _ := rec.event(eventIssueCreated)
	require.Equal(t, model.EventVisibilityAny, descriptor.Visibility)

	rec.reset()
	expectOnConfigurationChange(api, externalConfig{SecurityLevelEmptyForJiraSubscriptions: false, EventBusTrustedPluginIds: testTrustedPlugin})
	require.NoError(t, p.OnConfigurationChange())
	descriptor, _ = rec.event(eventIssueCreated)
	require.Equal(t, model.EventVisibilityAllowlist, descriptor.Visibility)
	require.Equal(t, []string{testTrustedPlugin}, descriptor.AllowedSubscribers)
	descriptor, _ = rec.event(eventAccountConnected)
	require.Equal(t, model.EventVisibilityAny, descriptor.Visibility)
}
