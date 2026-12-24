// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi/actions"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

const webhooksPath = "/rest/webhooks/1.0/webhook"

func newWebhookActionTest(t *testing.T) *actionTest {
	t.Helper()
	at := newActionTest(t, externalConfig{})
	at.connect(testActingUserID, "jira-acting")
	at.api.On("HasPermissionTo", testActingUserID, model.PermissionManageSystem).Return(true).Maybe()
	return at
}

func webhookJSON(t *testing.T, hooks ...jiraWebhookConfig) string {
	t.Helper()
	data, err := json.Marshal(hooks)
	require.NoError(t, err)
	return string(data)
}

func TestSameWebhookEndpoint(t *testing.T) {
	base := "https://mm.example.com/plugins/jira/api/v2/webhook?secret=a"
	assert.True(t, sameWebhookEndpoint(base, "HTTPS://MM.example.com/plugins/jira/api/v2/webhook/?secret=b"))
	assert.False(t, sameWebhookEndpoint(base, "https://mm.example.com/plugins/jira/webhook?secret=a"))
	assert.False(t, sameWebhookEndpoint(base, "https://other.example.com/plugins/jira/api/v2/webhook?secret=a"))
	assert.False(t, sameWebhookEndpoint(base, "::"))
}

func TestWebhookStatusAction(t *testing.T) {
	at := newWebhookActionTest(t)
	hookURL := at.p.getSubscriptionsWebhookURL(at.instance.GetID())
	staleURL := strings.Replace(hookURL, "current-secret", "old-secret", 1)

	t.Run("not configured", func(t *testing.T) {
		at.jira.on("GET", webhooksPath, http.StatusOK, webhookJSON(t,
			jiraWebhookConfig{Self: "x/1", Name: "Other", URL: "https://elsewhere.example.com/hook", Enabled: true}))
		out, appErr := at.callAsUser(t, actionGetWebhookStatus, nil)
		require.Nil(t, appErr)
		assert.False(t, out["configured"].Bool)
		assert.Equal(t, strings.Join(requiredWebhookEvents, ", "), out["missing_events"].Text)
		assert.NotContains(t, out, "webhook_id")
	})

	t.Run("healthy webhook preferred over a stale one", func(t *testing.T) {
		at.jira.on("GET", webhooksPath, http.StatusOK, webhookJSON(t,
			jiraWebhookConfig{Self: "https://jira/rest/webhooks/1.0/webhook/3", Name: "Old", URL: staleURL, Enabled: true, Events: requiredWebhookEvents},
			jiraWebhookConfig{Self: "https://jira/rest/webhooks/1.0/webhook/4", Name: "Mattermost", URL: hookURL, Enabled: true, Events: requiredWebhookEvents}))
		out, appErr := at.callAsUser(t, actionGetWebhookStatus, nil)
		require.Nil(t, appErr)
		assert.True(t, out["configured"].Bool)
		assert.True(t, out["enabled"].Bool)
		assert.True(t, out["secret_current"].Bool)
		assert.Equal(t, int64(4), out["webhook_id"].Int)
		assert.Equal(t, "Mattermost", out["webhook_name"].Text)
		assert.NotContains(t, out, "missing_events")
	})

	t.Run("service user may check status", func(t *testing.T) {
		at.withServiceUser()
		out, appErr := at.call(t, actionGetWebhookStatus, model.ActingAsBot, "", nil)
		require.Nil(t, appErr)
		assert.True(t, out["configured"].Bool)
	})

	t.Run("Jira refuses a non-admin", func(t *testing.T) {
		at.jira.on("GET", webhooksPath, http.StatusForbidden, `{"errorMessages":["You are not an administrator"]}`)
		_, appErr := at.callAsUser(t, actionGetWebhookStatus, nil)
		requireAppError(t, appErr, http.StatusForbidden, "forbidden")
	})
}

func TestEnsureWebhookAction(t *testing.T) {
	t.Run("creates a missing webhook", func(t *testing.T) {
		at := newWebhookActionTest(t)
		at.jira.on("GET", webhooksPath, http.StatusOK, `[]`)
		at.jira.on("POST", webhooksPath, http.StatusCreated, `{"self":"https://jira/rest/webhooks/1.0/webhook/9","name":"Mattermost"}`)

		out, appErr := at.callAsUser(t, actionEnsureWebhook, nil)
		require.Nil(t, appErr)
		assert.True(t, out["created"].Bool)
		assert.False(t, out["updated"].Bool)
		assert.Equal(t, int64(9), out["webhook_id"].Int)
		assert.True(t, out["secret_current"].Bool)

		var sent jiraWebhookConfig
		require.NoError(t, json.Unmarshal([]byte(at.jira.request(t, "POST", webhooksPath).body), &sent))
		assert.Equal(t, at.p.getSubscriptionsWebhookURL(at.instance.GetID()), sent.URL)
		assert.Equal(t, requiredWebhookEvents, sent.Events)
		assert.True(t, sent.Enabled)
	})

	t.Run("repairs a stale webhook and keeps its filter and extra events", func(t *testing.T) {
		at := newWebhookActionTest(t)
		staleURL := strings.Replace(at.p.getSubscriptionsWebhookURL(at.instance.GetID()), "current-secret", "old-secret", 1)
		at.jira.on("GET", webhooksPath, http.StatusOK, webhookJSON(t, jiraWebhookConfig{
			Self: "https://jira/rest/webhooks/1.0/webhook/7", Name: "Jira to Mattermost", URL: staleURL,
			Events:  []string{"jira:issue_created", "worklog_created"},
			Filters: map[string]string{"issue-related-events-section": "project = ABC"},
		}))
		at.jira.on("PUT", webhooksPath+"/7", http.StatusOK, `{}`)

		out, appErr := at.callAsUser(t, actionEnsureWebhook, nil)
		require.Nil(t, appErr)
		assert.False(t, out["created"].Bool)
		assert.True(t, out["updated"].Bool)
		assert.True(t, out["enabled"].Bool)
		assert.True(t, out["secret_current"].Bool)
		assert.NotContains(t, out, "missing_events")

		var sent jiraWebhookConfig
		require.NoError(t, json.Unmarshal([]byte(at.jira.request(t, "PUT", webhooksPath+"/7").body), &sent))
		assert.Equal(t, "Jira to Mattermost", sent.Name)
		assert.Equal(t, at.p.getSubscriptionsWebhookURL(at.instance.GetID()), sent.URL)
		assert.True(t, sent.Enabled)
		assert.ElementsMatch(t, append([]string{"worklog_created"}, requiredWebhookEvents...), sent.Events)
		assert.Equal(t, "project = ABC", sent.Filters["issue-related-events-section"])
		assert.Empty(t, sent.Self)
	})

	t.Run("leaves a healthy webhook alone", func(t *testing.T) {
		at := newWebhookActionTest(t)
		at.jira.on("GET", webhooksPath, http.StatusOK, webhookJSON(t, jiraWebhookConfig{
			Self: "https://jira/rest/webhooks/1.0/webhook/4", URL: at.p.getSubscriptionsWebhookURL(at.instance.GetID()),
			Enabled: true, Events: requiredWebhookEvents,
		}))
		out, appErr := at.callAsUser(t, actionEnsureWebhook, nil)
		require.Nil(t, appErr)
		assert.False(t, out["created"].Bool)
		assert.False(t, out["updated"].Bool)
		assert.False(t, at.jira.sent("PUT", webhooksPath+"/4"))
	})

	t.Run("system admins only", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.api.On("HasPermissionTo", testActingUserID, model.PermissionManageSystem).Return(false)
		_, appErr := at.callAsUser(t, actionEnsureWebhook, nil)
		requireAppError(t, appErr, http.StatusForbidden, "forbidden")
		assert.False(t, at.jira.sent("GET", webhooksPath))
	})

	t.Run("never through the service user", func(t *testing.T) {
		at := newWebhookActionTest(t)
		at.withServiceUser()
		_, appErr := at.call(t, actionEnsureWebhook, model.ActingAsBot, "", nil)
		requireAppError(t, appErr, http.StatusForbidden, "not_connected")
	})
}

func TestWebhookSetupOnCloud(t *testing.T) {
	setup := func(t *testing.T, withToken bool) *actionTest {
		at := newWebhookActionTest(t)
		at.instance.Type = CloudInstanceType
		if withToken {
			token, err := json.Marshal("admin-token")
			require.NoError(t, err)
			at.p.updateConfig(func(conf *config) {
				conf.AdminAPIToken = string(token)
				conf.AdminEmail = "admin@example.com"
				conf.EncryptionKey = ""
			})
		}
		return at
	}

	t.Run("needs the admin API token", func(t *testing.T) {
		at := setup(t, false)
		_, appErr := at.callAsUser(t, actionGetWebhookStatus, nil)
		requireAppError(t, appErr, http.StatusServiceUnavailable, "not_configured")
		assert.False(t, at.jira.sent("GET", webhooksPath))
	})

	t.Run("uses the admin API token", func(t *testing.T) {
		at := setup(t, true)
		at.jira.on("GET", webhooksPath, http.StatusOK, `[]`)
		at.jira.on("POST", webhooksPath, http.StatusCreated, `{"self":"https://site.atlassian.net/rest/webhooks/1.0/webhook/12"}`)

		out, appErr := at.callAsUser(t, actionEnsureWebhook, nil)
		require.Nil(t, appErr)
		assert.True(t, out["created"].Bool)
		assert.Equal(t, int64(12), out["webhook_id"].Int)
		assert.True(t, strings.HasPrefix(at.jira.request(t, "POST", webhooksPath).auth, "Basic "))
	})

	t.Run("reports Jira errors", func(t *testing.T) {
		at := setup(t, true)
		at.jira.on("GET", webhooksPath, http.StatusUnauthorized, `{"message":"Client must be authenticated"}`)
		_, appErr := at.callAsUser(t, actionGetWebhookStatus, nil)
		requireAppError(t, appErr, http.StatusUnauthorized, "jira_unauthorized")
	})
}

func TestEnsureWebhookForAdmin(t *testing.T) {
	t.Run("Server needs the admin's connection", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		err := at.p.ensureWebhookForAdmin(at.instance.GetID(), testActingUserID)
		require.ErrorIs(t, err, errWebhookSetupNotConnected)
	})

	t.Run("Server with the admin's connection", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.jira.on("GET", webhooksPath, http.StatusOK, `[]`)
		at.jira.on("POST", webhooksPath, http.StatusCreated, `{"self":"https://jira/rest/webhooks/1.0/webhook/5"}`)
		require.NoError(t, at.p.ensureWebhookForAdmin(at.instance.GetID(), testActingUserID))
		assert.True(t, at.jira.sent("POST", webhooksPath))
	})

	t.Run("unknown instance", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		require.Error(t, at.p.ensureWebhookForAdmin(types.ID("https://unknown.example.com"), testActingUserID))
	})
}

func TestEnsureWebhookForWizardUser(t *testing.T) {
	t.Run("failure stays on the step and tells the admin why", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.p.updateConfig(func(conf *config) { conf.botUserID = "botuser00000000000000000000" })
		at.api.On("GetDirectChannel", testActingUserID, "botuser00000000000000000000").Return(&model.Channel{Id: testChannelID}, nil)
		var notice *model.Post
		at.api.On("SendEphemeralPost", testActingUserID, mock.Anything).Run(func(args mock.Arguments) {
			notice = args.Get(1).(*model.Post).Clone()
		}).Return(&model.Post{Id: "ephemeral"})

		assert.Equal(t, stepWebhook, at.p.ensureWebhookForWizardUser(at.instance.GetID(), testActingUserID))
		require.NotNil(t, notice)
		assert.Equal(t, testChannelID, notice.ChannelId)
		assert.Empty(t, notice.RootId, "a reply would be hidden with collapsed reply threads")
		assert.Contains(t, notice.Message, "Couldn't create the webhook: "+errWebhookSetupNotConnected.Error())
	})

	t.Run("success moves on", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.jira.on("GET", webhooksPath, http.StatusOK, `[]`)
		at.jira.on("POST", webhooksPath, http.StatusCreated, `{"self":"https://jira/rest/webhooks/1.0/webhook/5"}`)
		assert.Equal(t, stepWebhookDone, at.p.ensureWebhookForWizardUser(at.instance.GetID(), testActingUserID))
	})
}

func TestWebhookResults(t *testing.T) {
	identity := &actionIdentity{instance: &testInstance{InstanceCommon: InstanceCommon{InstanceID: "https://jira.example.com"}}}
	out := webhookResults(identity, webhookStatus{
		Configured: true, ID: 3, Name: strings.Repeat("n", 2000), Enabled: false, MissingEvents: []string{"comment_deleted"},
	})
	def, _ := busActionByType(actionGetWebhookStatus)
	filtered, err := model.FilterActionResults(def.Descriptor.Results, out)
	require.NoError(t, err)
	require.Len(t, filtered, len(out))
	assert.Equal(t, "comment_deleted", out["missing_events"].Text)
	assert.Equal(t, actions.Int(3), out["webhook_id"])
	assert.Equal(t, fmt.Sprint(model.ActionTextMaxRunes), fmt.Sprint(len([]rune(out["webhook_name"].Text))))
}
