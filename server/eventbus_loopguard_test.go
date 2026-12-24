// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi/actions"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

func TestAutomationMarkerKey(t *testing.T) {
	key := automationMarkerKey(eventIssueLabeled, "https://Jira.Example.com", labelOrigin("ABC-1", "Backend"))
	assert.Equal(t, key, automationMarkerKey(eventIssueLabeled, "https://jira.example.com", labelOrigin("abc-1", "backend")))
	assert.True(t, strings.HasPrefix(key, automationMarkerPrefix))
	assert.LessOrEqual(t, len(key), model.KeyValueKeyMaxRunes)

	assert.NotEqual(t, key, automationMarkerKey(eventIssueCreated, "https://jira.example.com", labelOrigin("ABC-1", "backend")))
	assert.NotEqual(t, key, automationMarkerKey(eventIssueLabeled, "https://other.example.com", labelOrigin("ABC-1", "backend")))
	assert.NotEqual(t, key, automationMarkerKey(eventIssueLabeled, "https://jira.example.com", labelOrigin("ABC-2", "backend")))
	assert.Equal(t, "issue:abc-1:assignee:jira-ann", assigneeOrigin("ABC-1", "Jira-Ann"))
	assert.Equal(t, "comment:10010", commentOrigin("10010"))
}

func TestMapJiraWebhookOrigins(t *testing.T) {
	origins := func(fixture string) map[string][]string {
		out := map[string][]string{}
		for _, m := range mapJiraWebhook(parseFixture(t, fixture)) {
			out[m.name] = append(out[m.name], m.originID)
		}
		return out
	}

	assert.Equal(t, map[string][]string{
		eventIssueCreated:  {"issue:kt-22"},
		eventIssueAssigned: {"issue:kt-22:assignee:" + strings.ToLower(cloudJiraUserID)},
		eventIssueLabeled:  {"issue:kt-22:label:label1", "issue:kt-22:label:label2"},
	}, origins("webhook-cloud-issue-created-many-fields.json"))
	assert.Equal(t, map[string][]string{eventIssueTransitioned: {"issue:tes-4"}}, origins("webhook-server-issue-updated-in-progress.json"))
	assert.Equal(t, map[string][]string{
		eventIssueTransitioned: {"issue:tes-41"},
		eventIssueResolved:     {"issue:tes-41"},
	}, origins("webhook-issue-updated-resolved.json"))
	assert.Equal(t, map[string][]string{eventIssueCommentCreated: {"comment:10019"}}, origins("webhook-cloud-comment-created.json"))
	assert.Equal(t, map[string][]string{eventIssueAssigned: {"issue:prja-37:assignee:admin"}}, origins("webhook-issue-updated-assigned-on-server.json"))

	for _, fixture := range []string{"webhook-issue-deleted.json", "webhook-cloud-comment-updated.json", "webhook-cloud-comment-deleted.json"} {
		for name, ids := range origins(fixture) {
			assert.Equal(t, []string{""}, ids, "%s %s can't be caused by an action", fixture, name)
		}
	}
}

func TestEmitWebhookEventsFromAutomation(t *testing.T) {
	t.Run("marked events are flagged", func(t *testing.T) {
		p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
		p.markAutomation(types.ID(strings.ToUpper(testInstanceURL)), issueOrigin("tes-41"), eventIssueTransitioned)
		p.emitWebhookEvents(parseFixture(t, "webhook-issue-updated-resolved.json"), testInstanceURL, "")

		flags := map[string]bool{}
		for _, e := range rec.emitted() {
			flags[e.name] = e.payload["from_automation"].Bool
		}
		assert.Equal(t, map[string]bool{eventIssueTransitioned: true, eventIssueResolved: false}, flags, "only the marked event is flagged")
	})

	t.Run("markers are per instance", func(t *testing.T) {
		p, _, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
		p.markAutomation("https://other.example.com", issueOrigin("TES-4"), eventIssueTransitioned)
		p.emitWebhookEvents(parseFixture(t, "webhook-server-issue-updated-in-progress.json"), testInstanceURL, "")

		emits := rec.emitted()
		require.Len(t, emits, 1)
		assert.False(t, emits[0].payload["from_automation"].Bool)
	})

	t.Run("events actions can't cause read no marker", func(t *testing.T) {
		p, api, rec := newEmittingPlugin(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
		kv := expectKV(api)
		p.emitWebhookEvents(parseFixture(t, "webhook-issue-deleted.json"), testInstanceURL, "")
		p.emitWebhookEvents(parseFixture(t, "webhook-cloud-comment-updated.json"), testInstanceURL, "")

		require.Len(t, rec.emitted(), 2)
		assert.Zero(t, kv.getCount())
	})
}

func TestActionsMarkAutomation(t *testing.T) {
	marked := func(at *actionTest, event, originID string) bool {
		return at.p.isAutomationEcho(event, at.instance.GetID(), originID)
	}

	t.Run("create issue", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.jira.on("POST", "/rest/api/2/issue", http.StatusCreated, `{"id":"10001","key":"ABC-1"}`)
		at.jira.on("GET", "/rest/api/2/issue/ABC-1", http.StatusOK, testIssueJSON)
		_, appErr := at.callAsUser(t, actionCreateIssue, map[string]model.EventValue{
			"project_key": actions.Text("ABC"), "issue_type": actions.Text("Bug"), "summary": actions.Text("Login fails"),
		})
		require.Nil(t, appErr)

		assert.True(t, marked(at, eventIssueCreated, issueOrigin("ABC-1")))
		assert.True(t, marked(at, eventIssueAssigned, assigneeOrigin("ABC-1", "jira-assignee")), "Jira's default assignee comes from the reloaded issue")
		assert.True(t, marked(at, eventIssueLabeled, labelOrigin("ABC-1", "backend")))
		assert.True(t, marked(at, eventIssueLabeled, labelOrigin("ABC-1", "login")))
		assert.False(t, marked(at, eventIssueTransitioned, issueOrigin("ABC-1")))
		for _, key := range at.kv.keys() {
			assert.Equal(t, int64(automationMarkerTTL.Seconds()), at.kv.expiries[key])
		}
	})

	t.Run("comment, transition and assign", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.jira.on("GET", "/rest/api/2/issue/ABC-1", http.StatusOK, testIssueJSON)
		at.jira.on("POST", "/rest/api/2/issue/ABC-1/comment", http.StatusCreated, `{"id":"10010","body":"Looks good"}`)
		at.jira.on("GET", "/rest/api/2/issue/ABC-1/transitions", http.StatusOK, `{"transitions":[{"id":"21","name":"Done","to":{"name":"Done"}}]}`)
		at.jira.on("POST", "/rest/api/2/issue/ABC-1/transitions", http.StatusNoContent, "")
		at.jira.on("PUT", "/rest/api/2/issue/ABC-1/assignee", http.StatusNoContent, "")
		at.jira.on("GET", "/rest/api/2/user/assignable/search", http.StatusOK, `[{"accountId":"Jira-Ann","displayName":"Ann"}]`)

		_, appErr := at.callAsUser(t, actionAddIssueComment, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "comment": actions.Textarea("Looks good")})
		require.Nil(t, appErr)
		assert.True(t, marked(at, eventIssueCommentCreated, commentOrigin("10010")))

		_, appErr = at.callAsUser(t, actionTransitionIssue, map[string]model.EventValue{"issue_key": actions.Text("abc-1"), "to_status": actions.Text("Done")})
		require.Nil(t, appErr)
		for _, event := range []string{eventIssueTransitioned, eventIssueResolved, eventIssueReopened} {
			assert.True(t, marked(at, event, issueOrigin("ABC-1")), event)
		}

		_, appErr = at.callAsUser(t, actionAssignIssue, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "assignee": actions.Text("ann")})
		require.Nil(t, appErr)
		assert.True(t, marked(at, eventIssueAssigned, assigneeOrigin("ABC-1", "jira-ann")))
	})

	t.Run("failed writes leave no marker", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.jira.on("GET", "/rest/api/2/issue/ABC-1", http.StatusOK, testIssueJSON)
		at.jira.on("POST", "/rest/api/2/issue/ABC-1/comment", http.StatusForbidden, `{"errorMessages":["no"]}`)
		_, appErr := at.callAsUser(t, actionAddIssueComment, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "comment": actions.Textarea("Looks good")})
		require.NotNil(t, appErr)
		assert.Empty(t, at.kv.keys())
	})

	t.Run("the webhook for an action's comment is flagged", func(t *testing.T) {
		at := newActionTest(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
		at.connect(testActingUserID, "jira-acting")
		at.jira.on("GET", "/rest/api/2/issue/TES-41", http.StatusOK, testIssueJSON)
		at.jira.on("POST", "/rest/api/2/issue/TES-41/comment", http.StatusCreated, `{"id":"10019","body":"Added a comment"}`)
		_, appErr := at.callAsUser(t, actionAddIssueComment, map[string]model.EventValue{"issue_key": actions.Text("TES-41"), "comment": actions.Textarea("Added a comment")})
		require.Nil(t, appErr)

		expectEmits(at.api, at.rec, nil).Maybe()
		at.p.emitWebhookEvents(parseFixture(t, "webhook-cloud-comment-created.json"), at.instance.GetID(), "")
		emits := at.rec.emitted()
		require.Len(t, emits, 1)
		assert.Equal(t, eventIssueCommentCreated, emits[0].name)
		assert.True(t, emits[0].payload["from_automation"].Bool)
	})
}
