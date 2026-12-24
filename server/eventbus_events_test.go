// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"strings"
	"testing"

	jira "github.com/andygrunwald/go-jira"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

const (
	testInstanceURL = "https://jira.example.com"
	testDeliveryID  = "7a8b0e4c-delivery"
	cloudJiraUserID = "5cedcb4355a88a0fc86388ba"
)

var testMattermostUserID = model.NewId()

// busUserStore maps Jira accounts to Mattermost users for the event tests.
type busUserStore struct {
	mockUserStore
	ids map[string]types.ID
}

func (s busUserStore) LoadMattermostUserID(_ types.ID, jiraUserNameOrID string) (types.ID, error) {
	if id, ok := s.ids[jiraUserNameOrID]; ok {
		return id, nil
	}
	return "", errNotFoundForTest
}

var errNotFoundForTest = assert.AnError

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

// newEmittingPlugin returns a plugin registered with a fake event bus that records emits.
func newEmittingPlugin(t *testing.T, ec externalConfig) (*Plugin, *plugintest.API, *busRecorder) {
	t.Helper()
	p, api := newBusTestPlugin(t, ec)
	expectKV(api)
	p.userStore = busUserStore{ids: map[string]types.ID{cloudJiraUserID: types.ID(testMattermostUserID)}}
	rec := expectEventBus(api)
	expectEmits(api, rec, nil).Maybe()
	p.startEventBus()
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
	return p, api, rec
}

func parseFixture(t *testing.T, filename string) *JiraWebhook {
	t.Helper()
	bb, err := getJiraTestData(filename)
	require.NoError(t, err)
	wh, err := ParseWebhook(bb)
	require.NoError(t, err)
	return wh.(*webhook).JiraWebhook
}

func texts(payload map[string]model.EventValue) map[string]any {
	out := map[string]any{}
	for key, value := range payload {
		out[key] = value.Native()
	}
	return out
}

func TestEmitWebhookEventsFullPayloads(t *testing.T) {
	for name, tc := range map[string]struct {
		fixture  string
		expected map[string]map[string]any
	}{
		"cloud issue created": {
			fixture: "webhook-cloud-issue-created-many-fields.json",
			expected: map[string]map[string]any{eventIssueCreated: {
				"instance_url": testInstanceURL, "project_key": "KT", "project_id": int64(10008), "project_name": "Koch Testing",
				"project_url": testInstanceURL + "/browse/KT", "url": testInstanceURL + "/browse/KT-22", "secured": false,
				"actor_jira_id": cloudJiraUserID, "actor_name": "Sample User", "actor_user_id": testMattermostUserID,
				"actor_is_app": false, "from_automation": false, "timestamp": "2019-08-27T19:43:24Z", "delivery_id": testDeliveryID,
				"issue_key": "KT-22", "issue_id": int64(10509), "issue_type": "Task", "summary": "Lots of fields selected",
				"description": "The good description", "status": "To Do", "status_category": "new", "priority": "Medium",
				"labels": "Label1, Label2", "fix_versions": "version1, version2",
				"assignee_jira_id": cloudJiraUserID, "assignee_name": "Sample User", "assignee_user_id": testMattermostUserID,
				"reporter_jira_id": cloudJiraUserID, "reporter_name": "Sample User", "reporter_user_id": testMattermostUserID,
				"created_at": "2019-08-27T19:43:24Z", "updated_at": "2019-08-27T19:43:24Z",
			}},
		},
		"server transition": {
			fixture: "webhook-server-issue-updated-in-progress.json",
			expected: map[string]map[string]any{eventIssueTransitioned: {
				"instance_url": testInstanceURL, "project_key": "TES", "project_id": int64(10100), "project_name": "Mattermost TEST",
				"project_url": testInstanceURL + "/browse/TES", "url": testInstanceURL + "/browse/TES-4", "secured": false,
				"actor_jira_id": "admin", "actor_name": "Test User", "actor_is_app": false, "from_automation": false,
				"timestamp": "2019-08-14T03:02:33Z", "delivery_id": testDeliveryID,
				"issue_key": "TES-4", "issue_id": int64(10300), "issue_type": "Bug", "summary": "Unit test summary 1",
				"description": "Unit test summary 1", "status": "In Progress", "status_category": "indeterminate", "priority": "Medium",
				"assignee_jira_id": "admin", "assignee_name": "admin", "reporter_jira_id": "admin", "reporter_name": "admin",
				"created_at": "2019-08-12T22:14:23Z", "updated_at": "2019-08-14T03:02:33Z",
				"from_status": "Reopened", "to_status": "In Progress",
			}},
		},
		"cloud comment created": {
			fixture: "webhook-cloud-comment-created.json",
			expected: map[string]map[string]any{eventIssueCommentCreated: {
				"instance_url": testInstanceURL, "project_key": "TES", "project_id": int64(10000), "project_name": "test1",
				"project_url": testInstanceURL + "/browse/TES", "url": testInstanceURL + "/browse/TES-41", "secured": false,
				"actor_jira_id": "5c5f880629be9642ba529340", "actor_name": "Test User", "actor_is_app": false, "from_automation": false,
				"timestamp": "2019-02-16T03:11:18Z", "delivery_id": testDeliveryID,
				"issue_key": "TES-41", "issue_id": int64(10040), "issue_type": "Story", "summary": "Unit test summary 1",
				"status": "To Do", "status_category": "new", "priority": "High",
				"comment_id": int64(10019), "comment": "Added a comment",
				"comment_author_jira_id": "5c5f880629be9642ba529340", "comment_author_name": "Test User",
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
			p.emitWebhookEvents(parseFixture(t, tc.fixture), testInstanceURL, testDeliveryID)

			seen := map[string]bool{}
			for _, e := range rec.emitted() {
				assert.Nil(t, e.opts, "webhook events have no origin user")
				requireValidPayload(t, rec, e)
				if expected, ok := tc.expected[e.name]; ok {
					seen[e.name] = true
					assert.Equal(t, expected, texts(e.payload))
				}
			}
			require.Len(t, seen, len(tc.expected))
		})
	}
}

func TestMapJiraWebhookEvents(t *testing.T) {
	for _, tc := range []struct {
		fixture  string
		expected []string
		extra    map[string]any
	}{
		{fixture: "webhook-issue-created.json", expected: []string{eventIssueCreated, eventIssueLabeled}, extra: map[string]any{"label": "test-label"}},
		{fixture: "webhook-cloud-issue-created-many-fields.json", expected: []string{eventIssueCreated, eventIssueAssigned, eventIssueLabeled, eventIssueLabeled}},
		{fixture: "webhook-issue-updated-labels.json", expected: []string{eventIssueLabeled}, extra: map[string]any{"label": "sad"}},
		{fixture: "webhook-issue-updated-assigned.json", expected: []string{eventIssueAssigned}},
		{fixture: "webhook-issue-updated-assigned-on-server.json", expected: []string{eventIssueAssigned}, extra: map[string]any{"assignee_jira_id": "admin"}},
		{fixture: "webhook-issue-deleted.json", expected: []string{eventIssueDeleted}},
		{fixture: "webhook-issue-updated-resolved.json", expected: []string{eventIssueResolved, eventIssueTransitioned},
			extra: map[string]any{"resolution": "Done", "from_status": "In Progress", "to_status": "Done"}},
		{fixture: "webhook-issue-updated-resolved-one-changelog.json", expected: []string{eventIssueResolved}},
		{fixture: "webhook-issue-updated-reopened.json", expected: []string{eventIssueReopened, eventIssueTransitioned},
			extra: map[string]any{"previous_resolution": "Done", "from_status": "Done", "to_status": "To Do"}},
		{fixture: "webhook-server-issue-updated-resolved.json", expected: []string{eventIssueTransitioned, eventIssueResolved}},
		{fixture: "webhook-server-issue-updated-reopened.json", expected: []string{eventIssueReopened, eventIssueTransitioned}},
		{fixture: "webhook-issue-updated-raised-priority.json", expected: []string{eventIssuePriorityChanged},
			extra: map[string]any{"from_priority": "Low", "to_priority": "High"}},
		{fixture: "webhook-issue-updated-lowered-priority.json", expected: []string{eventIssuePriorityChanged}},
		{fixture: "webhook-cloud-comment-updated.json", expected: []string{eventIssueCommentUpdated}},
		{fixture: "webhook-cloud-comment-deleted.json", expected: []string{eventIssueCommentDeleted}, extra: map[string]any{"comment_id": int64(10757)}},
		{fixture: "webhook-server-issue-updated-commented-1.json", expected: []string{eventIssueCommentCreated}, extra: map[string]any{"comment_id": int64(10082)}},
		{fixture: "webhook-server-issue-updated-comment-edited.json", expected: []string{eventIssueCommentUpdated}},
		{fixture: "webhook-server-issue-updated-comment-deleted.json", expected: []string{eventIssueCommentDeleted}},
		{fixture: "webhook-server-old-issue-updated-no-event-type-commented.json", expected: []string{eventIssueCommentCreated}},
		{fixture: "webhook-server-old-issue-updated-no-event-type-comment-edited.json", expected: []string{eventIssueCommentUpdated}},
		// Changes without a bus event.
		{fixture: "webhook-issue-updated-assigned-nobody.json"},
		{fixture: "webhook-server-issue-updated-many-fields.json"},
		{fixture: "webhook-issue-updated-sprint.json"},
		{fixture: "webhook-issue-updated-rank.json"},
		{fixture: "webhook-issue-updated-renamed.json"},
		{fixture: "webhook-issue-updated-edited.json"},
		{fixture: "webhook-issue-updated-attachments.json"},
		{fixture: "webhook-cloud-issue-updated-custom-field.json"},
		// Jira Server sends no issue with standalone comment webhooks.
		{fixture: "webhook-server-comment-created.json"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
			bb, err := getJiraTestData(tc.fixture)
			require.NoError(t, err)
			wh, err := ParseWebhook(bb)
			if err != nil {
				require.Empty(t, tc.expected)
				return
			}
			p.emitWebhookEvents(wh.(*webhook).JiraWebhook, testInstanceURL, "")

			emits := rec.emitted()
			var names []string
			for _, e := range emits {
				names = append(names, e.name)
				requireValidPayload(t, rec, e)
				assert.NotContains(t, e.payload, "delivery_id")
				for key, value := range tc.extra {
					if descriptor, _ := rec.event(e.name); hasField(descriptor.Fields, key) {
						assert.Equal(t, value, e.payload[key].Native(), "%s.%s", e.name, key)
					}
				}
			}
			assert.Equal(t, tc.expected, names)
		})
	}
}

func hasField(fields []model.EventField, key string) bool {
	for _, field := range fields {
		if field.Key == key {
			return true
		}
	}
	return false
}

func TestEmitWebhookEventsSeparatePayloads(t *testing.T) {
	p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
	p.emitWebhookEvents(parseFixture(t, "webhook-issue-updated-resolved.json"), testInstanceURL, "")

	emits := rec.emitted()
	require.Len(t, emits, 2)
	assert.NotContains(t, emits[0].payload, "from_status")
	assert.Equal(t, "Done", emits[1].payload["to_status"].Text)
	emits[0].payload["summary"] = model.EventTextValue("changed")
	assert.Equal(t, "Unit test summary 1", emits[1].payload["summary"].Text)
}

func TestEmitWebhookEventsSecuredContent(t *testing.T) {
	t.Run("secured issues are dropped while secured content is hidden", func(t *testing.T) {
		p, api, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
		p.emitWebhookEvents(parseFixture(t, "webhook-issue-created-with-security-level.json"), testInstanceURL, "")
		require.Empty(t, rec.emitted())
		api.AssertNotCalled(t, "EmitEvent", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("secured issues are sent while secured content is shared", func(t *testing.T) {
		p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: false, EventBusTrustedPluginIds: testTrustedPlugin})
		jwh := parseFixture(t, "webhook-issue-created-with-security-level.json")
		jwh.Issue.Fields.Unknowns[securityLevelField] = map[string]any{"id": "10001", "name": "Staff only"}
		p.emitWebhookEvents(jwh, testInstanceURL, "")

		emits := rec.emitted()
		require.Len(t, emits, 2)
		assert.Equal(t, eventIssueCreated, emits[0].name)
		assert.True(t, emits[0].payload["secured"].Bool)
		assert.Equal(t, "Staff only", emits[0].payload["security_level"].Text)
		requireValidPayload(t, rec, emits[0])
		descriptor, _ := rec.event(eventIssueCreated)
		assert.Equal(t, model.EventVisibilityAllowlist, descriptor.Visibility)
	})

	for _, hidden := range []bool{true, false} {
		t.Run("restricted comment, secured content hidden="+map[bool]string{true: "true", false: "false"}[hidden], func(t *testing.T) {
			p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: hidden})
			jwh := parseFixture(t, "webhook-cloud-comment-created.json")
			jwh.Comment.Visibility.Type = "role"
			jwh.Comment.Visibility.Value = "Developers"
			p.emitWebhookEvents(jwh, testInstanceURL, "")

			emits := rec.emitted()
			if hidden {
				require.Empty(t, emits)
				return
			}
			require.Len(t, emits, 1)
			assert.Equal(t, "Developers", emits[0].payload["comment_visibility"].Text)
			requireValidPayload(t, rec, emits[0])
		})
	}
}

func TestEmitWebhookEventsHidesDescriptionAndComment(t *testing.T) {
	p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true, HideDecriptionComment: true})
	jwh := parseFixture(t, "webhook-cloud-comment-created.json")
	jwh.Issue.Fields.Description = "secret description"
	p.emitWebhookEvents(jwh, testInstanceURL, "")

	emits := rec.emitted()
	require.Len(t, emits, 1)
	assert.NotContains(t, emits[0].payload, "description")
	assert.NotContains(t, emits[0].payload, "comment")
	assert.Equal(t, int64(10019), emits[0].payload["comment_id"].Int)
}

func TestEmitWebhookEventsLimits(t *testing.T) {
	p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
	jwh := parseFixture(t, "webhook-issue-created.json")
	jwh.Issue.Fields.Summary = strings.Repeat("ü", 200)
	jwh.Issue.Fields.Labels = []string{strings.Repeat("a", 60), strings.Repeat("b", 60), strings.Repeat("c", 10), strings.Repeat("d", 200)}
	jwh.JiraBaseURL = "https://jira.example.com/" + strings.Repeat("x", 120)
	p.emitWebhookEvents(jwh, testInstanceURL, "")

	emits := rec.emitted()
	var labeled []string
	for _, e := range emits[1:] {
		require.Equal(t, eventIssueLabeled, e.name)
		labeled = append(labeled, e.payload["label"].Text)
		requireValidPayload(t, rec, e)
	}
	assert.Equal(t, []string{strings.Repeat("a", 60), strings.Repeat("b", 60), strings.Repeat("c", 10)}, labeled,
		"a label too long for an event is skipped rather than cut")
	payload := emits[0].payload
	assert.Equal(t, strings.Repeat("ü", 127)+"…", payload["summary"].Text)
	assert.Equal(t, strings.Repeat("a", 60)+", "+strings.Repeat("b", 60), payload["labels"].Text)
	assert.NotContains(t, payload, "url", "an oversized URL is dropped rather than cut")
	assert.NotContains(t, payload, "project_url")
	requireValidPayload(t, rec, emits[0])
}

func TestEmitDerivedEvents(t *testing.T) {
	p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
	jwh := parseFixture(t, "webhook-issue-updated-labels.json")
	jwh.ChangeLog.Items = append(jwh.ChangeLog.Items, jwh.ChangeLog.Items[0])
	jwh.ChangeLog.Items[1].Field, jwh.ChangeLog.Items[1].To, jwh.ChangeLog.Items[1].ToString = "assignee", cloudJiraUserID, "Sample User"
	jwh.Issue.Fields.Assignee = &jira.User{AccountID: cloudJiraUserID, DisplayName: "Sample User"}
	jwh.ChangeLog.Items[0].ToString = "sad test-label urgent"
	p.emitWebhookEvents(jwh, testInstanceURL, "")

	emits := rec.emitted()
	require.Len(t, emits, 3)
	assert.Equal(t, eventIssueLabeled, emits[0].name)
	assert.Equal(t, "sad", emits[0].payload["label"].Text)
	assert.Equal(t, eventIssueLabeled, emits[1].name)
	assert.Equal(t, "urgent", emits[1].payload["label"].Text)
	assert.Equal(t, eventIssueAssigned, emits[2].name)
	assert.Equal(t, testMattermostUserID, emits[2].payload["assignee_user_id"].Text)
	assert.NotContains(t, emits[2].payload, "label")
	for _, e := range emits {
		requireValidPayload(t, rec, e)
	}
}

func TestAddedLabels(t *testing.T) {
	assert.Equal(t, []string{"sad"}, addedLabels("bad test-label", "sad test-label"))
	assert.Equal(t, []string{"a", "b"}, addedLabels("", "a b a"))
	assert.Empty(t, addedLabels("a b", "a"))
}

func TestJoinWhole(t *testing.T) {
	assert.Equal(t, "", joinWhole(nil, 10))
	assert.Equal(t, "a, b", joinWhole([]string{"a", " ", "b"}, 10))
	assert.Equal(t, "abc, def", joinWhole([]string{"abc", "def", "ghi"}, 9))
	assert.Equal(t, "", joinWhole([]string{"abcdefghijk"}, 10))
	assert.Equal(t, "üü, öö", joinWhole([]string{"üü", "öö"}, 6))
}

func TestEmitWebhookEventsDoesNoWorkWhenBusIsOff(t *testing.T) {
	p, api := newBusTestPlugin(t, externalConfig{})
	p.emitWebhookEvents(parseFixture(t, "webhook-cloud-issue-created-many-fields.json"), testInstanceURL, "")
	api.AssertNotCalled(t, "EmitEvent", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	api.AssertNotCalled(t, "KVGet", mock.Anything)
}

func TestEmitAccountEvents(t *testing.T) {
	connection := &Connection{User: jira.User{AccountID: cloudJiraUserID, DisplayName: "Sample User"}}

	t.Run("user-initiated connect sets the origin user", func(t *testing.T) {
		p, _, rec := newEmittingPlugin(t, externalConfig{})
		p.emitAccountEvent(eventAccountConnected, types.ID(testMattermostUserID), testInstanceURL, connection, testMattermostUserID)

		emits := rec.emitted()
		require.Len(t, emits, 1)
		assert.Equal(t, map[string]any{
			"user_id": testMattermostUserID, "instance_url": testInstanceURL, "jira_id": cloudJiraUserID, "jira_name": "Sample User",
		}, texts(emits[0].payload))
		assert.Equal(t, testMattermostUserID, emits[0].opts.OriginUserID)
		requireValidPayload(t, rec, emits[0])
	})

	t.Run("disconnect by the plugin has no origin user", func(t *testing.T) {
		p, _, rec := newEmittingPlugin(t, externalConfig{})
		p.emitAccountEvent(eventAccountDisconnected, types.ID(testMattermostUserID), testInstanceURL, &Connection{}, "")

		emits := rec.emitted()
		require.Len(t, emits, 1)
		assert.Nil(t, emits[0].opts)
		assert.Equal(t, map[string]any{"user_id": testMattermostUserID, "instance_url": testInstanceURL}, texts(emits[0].payload))
		requireValidPayload(t, rec, emits[0])
	})

	t.Run("retries without the origin user when the server refuses it", func(t *testing.T) {
		p, api := newBusTestPlugin(t, externalConfig{})
		rec := expectEventBus(api)
		expectEmits(api, rec, model.ErrActingUserNotAllowed).Once()
		expectEmits(api, rec, nil).Once()
		p.startEventBus()

		p.emitAccountEvent(eventAccountDisconnected, types.ID(testMattermostUserID), testInstanceURL, connection, testMattermostUserID)
		emits := rec.emitted()
		require.Len(t, emits, 2)
		assert.Equal(t, testMattermostUserID, emits[0].opts.OriginUserID)
		assert.Nil(t, emits[1].opts)
		requireValidPayload(t, rec, emits[1])
		assert.Equal(t, eventBusRegistered, p.eventBusStatus())
	})

	t.Run("ignores invalid users", func(t *testing.T) {
		p, _, rec := newEmittingPlugin(t, externalConfig{})
		p.emitAccountEvent(eventAccountConnected, "not-an-id", testInstanceURL, connection, "")
		assert.Empty(t, rec.emitted())
	})
}

func TestEmitSubscriptionEvents(t *testing.T) {
	channelID, teamID := model.NewId(), model.NewId()
	sub := &ChannelSubscription{
		ID:        model.NewId(),
		ChannelID: channelID,
		Name:      "Backend bugs",
		Filters: SubscriptionFilters{
			Events:     NewStringSet("event_created", "event_updated_status"),
			Projects:   NewStringSet("ZED", "ABC"),
			IssueTypes: NewStringSet("10001"),
		},
	}

	for _, privateContent := range []bool{false, true} {
		t.Run(map[bool]string{false: "secured content hidden", true: "secured content shared"}[privateContent], func(t *testing.T) {
			p, api, rec := newEmittingPlugin(t, externalConfig{
				SecurityLevelEmptyForJiraSubscriptions: !privateContent,
				EventBusTrustedPluginIds:               testTrustedPlugin,
			})
			api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, TeamId: teamID}, nil)

			p.emitSubscriptionEvent(eventSubscriptionCreated, sub, testInstanceURL, testMattermostUserID)

			emits := rec.emitted()
			require.Len(t, emits, 1)
			assert.Equal(t, map[string]any{
				"subscription_id": sub.ID, "subscription_name": "Backend bugs", "channel_id": channelID, "team_id": teamID,
				"instance_url": testInstanceURL, "projects": "ABC, ZED", "issue_types": "10001",
				"events": "event_created, event_updated_status", "changed_by_user_id": testMattermostUserID,
			}, texts(emits[0].payload))
			assert.Equal(t, testMattermostUserID, emits[0].opts.OriginUserID)
			requireValidPayload(t, rec, emits[0])

			descriptor, _ := rec.event(eventSubscriptionCreated)
			if privateContent {
				assert.Equal(t, model.EventVisibilityAllowlist, descriptor.Visibility)
			} else {
				assert.Equal(t, model.EventVisibilityAny, descriptor.Visibility)
			}
		})
	}
}

func TestEventBusEmitErrors(t *testing.T) {
	for name, emitErr := range map[string]error{
		"disabled":       model.ErrEventBusDisabled,
		"not registered": model.ErrEventNotRegistered,
	} {
		t.Run(name, func(t *testing.T) {
			p, api := newBusTestPlugin(t, externalConfig{})
			rec := expectEventBus(api)
			expectEmits(api, rec, emitErr)
			p.startEventBus()

			p.emitAccountEvent(eventAccountConnected, types.ID(testMattermostUserID), testInstanceURL, nil, "")
			require.Equal(t, eventBusUnavailable, p.eventBusStatus())

			p.emitAccountEvent(eventAccountConnected, types.ID(testMattermostUserID), testInstanceURL, nil, "")
			p.emitWebhookEvents(parseFixture(t, "webhook-issue-created.json"), testInstanceURL, "")
			require.Len(t, rec.emitted(), 1, "no emit while the bus is unavailable")
		})
	}

	t.Run("rate limited keeps the status", func(t *testing.T) {
		p, api := newBusTestPlugin(t, externalConfig{})
		rec := expectEventBus(api)
		expectEmits(api, rec, model.ErrEventRootRateLimited.Wrapf("publisher jira"))
		p.startEventBus()

		p.emitAccountEvent(eventAccountConnected, types.ID(testMattermostUserID), testInstanceURL, nil, "")
		require.Equal(t, eventBusRegistered, p.eventBusStatus())
		p.emitAccountEvent(eventAccountConnected, types.ID(testMattermostUserID), testInstanceURL, nil, "")
		require.Len(t, rec.emitted(), 2)
	})
}
