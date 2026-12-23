// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jira "github.com/andygrunwald/go-jira"
	pkgerrors "github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi/actions"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/kvstore"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

const (
	testActingUserID   = "actinguser0000000000000000"
	testServiceUserID  = "serviceuser000000000000000"
	testAssigneeUserID = "assigneeuser00000000000000"
	testOtherUserID    = "otheruser00000000000000000"
	testChannelID      = "channel0000000000000000000"
	testPostID         = "post0000000000000000000000"
	testServiceName    = "jira-service"

	testIssueJSON = `{"id":"10001","key":"ABC-1","fields":{
		"summary":"Login fails","description":"Steps to reproduce","issuetype":{"name":"Bug"},
		"project":{"id":"10000","key":"ABC","name":"Alpha"},
		"status":{"name":"In Progress","statusCategory":{"key":"indeterminate"}},
		"priority":{"name":"High"},"labels":["backend","login"],
		"assignee":{"accountId":"jira-assignee","displayName":"Ann Assignee"},
		"reporter":{"accountId":"jira-acting","displayName":"Ada Acting"},
		"created":"2026-12-01T10:00:00.000+0000","updated":"2026-12-02T11:30:00.000+0000"}}`
	testSecuredIssueJSON = `{"id":"10002","key":"ABC-2","fields":{
		"summary":"Secret","issuetype":{"name":"Bug"},"project":{"id":"10000","key":"ABC","name":"Alpha"},
		"security":{"id":"10100","name":"Internal"}}}`
)

type fakeJiraRequest struct {
	method string
	path   string
	query  url.Values
	body   string
	auth   string
}

// fakeJira answers Jira REST calls from canned responses keyed by "METHOD /path".
type fakeJira struct {
	mu       sync.Mutex
	routes   map[string]fakeJiraRoute
	requests []fakeJiraRequest
}

type fakeJiraRoute struct {
	status int
	body   string
}

func (f *fakeJira) on(method, path string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+path] = fakeJiraRoute{status: status, body: body}
}

func (f *fakeJira) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, fakeJiraRequest{method: r.Method, path: r.URL.Path, query: r.URL.Query(), body: string(body), auth: r.Header.Get("Authorization")})
	route, ok := f.routes[r.Method+" "+r.URL.Path]
	f.mu.Unlock()
	if !ok {
		route = fakeJiraRoute{status: http.StatusNotFound, body: `{"errorMessages":["Issue does not exist or you do not have permission to see it."]}`}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(route.status)
	_, _ = w.Write([]byte(route.body))
}

func (f *fakeJira) request(t *testing.T, method, path string) fakeJiraRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, req := range f.requests {
		if req.method == method && req.path == path {
			return req
		}
	}
	require.Failf(t, "request not sent", "%s %s", method, path)
	return fakeJiraRequest{}
}

func (f *fakeJira) sent(method, path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, req := range f.requests {
		if req.method == method && req.path == path {
			return true
		}
	}
	return false
}

type actionUserStore struct {
	mockUserStore
	mu          sync.Mutex
	users       map[types.ID]*User
	connections map[types.ID]*Connection
}

func (s *actionUserStore) LoadUser(id types.ID) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if user, ok := s.users[id]; ok {
		return user, nil
	}
	return NewUser(id), nil
}

func (s *actionUserStore) LoadConnection(_, id types.ID) (*Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if connection, ok := s.connections[id]; ok {
		return connection, nil
	}
	return nil, pkgerrors.Wrap(kvstore.ErrNotFound, "connection")
}

func (s *actionUserStore) LoadMattermostUserID(_ types.ID, jiraID string) (types.ID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, connection := range s.connections {
		if connection.JiraAccountID().String() == jiraID {
			return id, nil
		}
	}
	return "", kvstore.ErrNotFound
}

type actionInstanceStore struct {
	instances []Instance
}

func (s *actionInstanceStore) LoadInstance(id types.ID) (Instance, error) {
	for _, instance := range s.instances {
		if instance.GetID() == id {
			return instance, nil
		}
	}
	return nil, pkgerrors.Wrap(kvstore.ErrNotFound, "instance")
}

func (s *actionInstanceStore) LoadInstances() (*Instances, error) {
	instances := NewInstances()
	for _, instance := range s.instances {
		instances.Set(instance.Common())
	}
	return instances, nil
}

func (s *actionInstanceStore) DeleteInstance(types.ID) error { return nil }
func (s *actionInstanceStore) LoadInstanceFullKey(string) (Instance, error) {
	return nil, kvstore.ErrNotFound
}
func (s *actionInstanceStore) StoreInstance(Instance) error    { return nil }
func (s *actionInstanceStore) StoreInstances(*Instances) error { return nil }

type actionTest struct {
	p        *Plugin
	api      *plugintest.API
	jira     *fakeJira
	instance *staticClientInstance
	users    *actionUserStore
	kv       *memKV
	rec      *busRecorder
}

func newActionTest(t *testing.T, ec externalConfig) *actionTest {
	t.Helper()
	if ec.EventBusTrustedPluginIds == "" {
		ec.EventBusTrustedPluginIds = testTrustedPlugin
	}
	p, api := newBusTestPlugin(t, ec)
	allowLoopbackConnections(api)
	p.updateConfig(func(conf *config) { conf.Secret = "current-secret" })

	fj := &fakeJira{routes: map[string]fakeJiraRoute{}}
	ts := httptest.NewServer(fj)
	t.Cleanup(ts.Close)
	jiraClient, err := jira.NewClient(ts.Client(), ts.URL)
	require.NoError(t, err)

	instance := &staticClientInstance{
		testInstance: testInstance{InstanceCommon: InstanceCommon{InstanceID: types.ID(ts.URL), Type: ServerInstanceType, Plugin: p}},
		client:       newServerClient(jiraClient),
	}
	p.instanceStore = &actionInstanceStore{instances: []Instance{instance}}
	users := &actionUserStore{users: map[types.ID]*User{}, connections: map[types.ID]*Connection{}}
	p.userStore = users

	kv := expectKV(api)
	rec := expectEventBus(api)
	p.startEventBus()
	require.Equal(t, eventBusRegistered, p.eventBusStatus())

	return &actionTest{p: p, api: api, jira: fj, instance: instance, users: users, kv: kv, rec: rec}
}

func (at *actionTest) connect(userID types.ID, jiraAccountID string) {
	at.users.mu.Lock()
	defer at.users.mu.Unlock()
	user := NewUser(userID)
	user.ConnectedInstances.Set(at.instance.Common())
	user.DefaultInstanceID = at.instance.GetID()
	at.users.users[userID] = user
	at.users.connections[userID] = &Connection{User: jira.User{AccountID: jiraAccountID, DisplayName: "User " + jiraAccountID}}
}

func (at *actionTest) withServiceUser() {
	at.p.updateConfig(func(conf *config) { conf.EventBusServiceUsername = testServiceName })
	at.api.On("GetUserByUsername", testServiceName).Return(&model.User{Id: testServiceUserID, Username: testServiceName}, nil).Maybe()
	at.connect(testServiceUserID, "jira-service")
}

// call sends an action call through OnActionCall and checks that the inputs are what the server
// would accept and the results are exactly what it keeps.
func (at *actionTest) call(t *testing.T, action string, actingAs model.ActingUserKind, actingUserID string, fields map[string]model.EventValue) (map[string]model.EventValue, *model.AppError) {
	t.Helper()
	def, ok := busActionByType(action)
	require.True(t, ok, action)
	if fields == nil {
		fields = map[string]model.EventValue{}
	}
	_, err := model.ValidateActionInputs(def.Descriptor.Fields, fields)
	require.NoError(t, err)

	result, err := at.p.OnActionCall(nil, &model.ActionCall{
		Action:         action,
		Fields:         fields,
		CallerPluginID: testTrustedPlugin,
		ActingUserID:   actingUserID,
		ActingAs:       actingAs,
	})
	if err != nil {
		var appErr *model.AppError
		require.True(t, errors.As(err, &appErr), "unexpected error type %T: %v", err, err)
		return nil, appErr
	}
	filtered, err := model.FilterActionResults(def.Descriptor.Results, result.Fields)
	require.NoError(t, err)
	require.Len(t, filtered, len(result.Fields), "undeclared results")
	return result.Fields, nil
}

func (at *actionTest) callAsUser(t *testing.T, action string, fields map[string]model.EventValue) (map[string]model.EventValue, *model.AppError) {
	t.Helper()
	return at.call(t, action, model.ActingAsOriginUser, testActingUserID, fields)
}

func requireAppError(t *testing.T, appErr *model.AppError, status int, reason string) {
	t.Helper()
	require.NotNil(t, appErr)
	assert.Equal(t, status, appErr.StatusCode, appErr.Error())
	assert.Equal(t, "jira.event_bus."+reason, appErr.Id, appErr.Error())
}

func TestActionIdentity(t *testing.T) {
	resolve := func(at *actionTest, allowSA bool, actingAs model.ActingUserKind, actingUserID, instanceURL string) (*actionIdentity, *model.AppError) {
		return at.p.resolveActionIdentity(&actions.Context{
			CallerPluginID: testTrustedPlugin,
			ActingUserID:   actingUserID,
			ActingAs:       actingAs,
		}, allowSA, instanceURL)
	}

	t.Run("origin user's own connection", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.withServiceUser()
		identity, appErr := resolve(at, true, model.ActingAsOriginUser, testActingUserID, "")
		require.Nil(t, appErr)
		assert.Equal(t, types.ID(testActingUserID), identity.userID)
		assert.False(t, identity.viaServiceAccount)
		assert.Equal(t, at.instance.GetID(), identity.instance.GetID())
		assert.Equal(t, "jira-acting", identity.connection.JiraAccountID().String())
	})

	t.Run("granted user is treated like the origin user", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		identity, appErr := resolve(at, false, model.ActingAsGrantedUser, testActingUserID, at.instance.GetID().String())
		require.Nil(t, appErr)
		assert.Equal(t, types.ID(testActingUserID), identity.userID)
	})

	t.Run("unconnected user falls back to the service user", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.withServiceUser()
		identity, appErr := resolve(at, true, model.ActingAsOriginUser, testActingUserID, "")
		require.Nil(t, appErr)
		assert.Equal(t, types.ID(testServiceUserID), identity.userID)
		assert.True(t, identity.viaServiceAccount)
	})

	t.Run("bot caller uses the service user", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.withServiceUser()
		identity, appErr := resolve(at, true, model.ActingAsBot, testActingUserID, "")
		require.Nil(t, appErr)
		assert.True(t, identity.viaServiceAccount)
	})

	t.Run("user who didn't connect the requested instance falls back", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.withServiceUser()
		second := &staticClientInstance{testInstance: testInstance{InstanceCommon: InstanceCommon{InstanceID: "https://second.example.com", Type: ServerInstanceType}}}
		at.p.instanceStore.(*actionInstanceStore).instances = append(at.p.instanceStore.(*actionInstanceStore).instances, second)
		at.users.users[testServiceUserID].ConnectedInstances.Set(second.Common())

		identity, appErr := resolve(at, true, model.ActingAsOriginUser, testActingUserID, "https://second.example.com/")
		require.Nil(t, appErr)
		assert.True(t, identity.viaServiceAccount)
		assert.Equal(t, second.GetID(), identity.instance.GetID())

		at.users.users[testServiceUserID].ConnectedInstances.Delete(second.GetID())
		_, appErr = resolve(at, true, model.ActingAsOriginUser, testActingUserID, "https://second.example.com")
		requireAppError(t, appErr, http.StatusForbidden, "service_user_unavailable")
	})

	t.Run("no service user configured", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		_, appErr := resolve(at, true, model.ActingAsBot, "", "")
		requireAppError(t, appErr, http.StatusForbidden, "not_connected")
	})

	t.Run("service user not allowed for the action", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.withServiceUser()
		_, appErr := resolve(at, false, model.ActingAsBot, "", "")
		requireAppError(t, appErr, http.StatusForbidden, "not_connected")
	})

	t.Run("service user missing or not connected", func(t *testing.T) {
		at := newActionTest(t, externalConfig{EventBusServiceUsername: "ghost"})
		at.api.On("GetUserByUsername", "ghost").Return(nil, &model.AppError{Message: "not found"})
		_, appErr := resolve(at, true, model.ActingAsBot, "", "")
		requireAppError(t, appErr, http.StatusForbidden, "service_user_unavailable")

		at = newActionTest(t, externalConfig{EventBusServiceUsername: testServiceName})
		at.api.On("GetUserByUsername", testServiceName).Return(&model.User{Id: testServiceUserID}, nil)
		_, appErr = resolve(at, true, model.ActingAsBot, "", "")
		requireAppError(t, appErr, http.StatusForbidden, "service_user_unavailable")
	})

	t.Run("untrusted caller never gets the service user", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.withServiceUser()
		_, appErr := at.p.resolveActionIdentity(&actions.Context{CallerPluginID: "com.example.untrusted", ActingAs: model.ActingAsBot}, true, "")
		requireAppError(t, appErr, http.StatusForbidden, "caller_not_trusted")
	})

	t.Run("connected instance that is no longer installed", func(t *testing.T) {
		at := newActionTest(t, externalConfig{})
		at.connect(testActingUserID, "jira-acting")
		at.users.users[testActingUserID].ConnectedInstances.Set(&InstanceCommon{InstanceID: "https://removed.example.com"})
		_, appErr := resolve(at, false, model.ActingAsOriginUser, testActingUserID, "https://removed.example.com")
		requireAppError(t, appErr, http.StatusNotFound, "instance_not_found")
	})
}

func TestOnActionCallGuards(t *testing.T) {
	at := newActionTest(t, externalConfig{})
	at.connect(testActingUserID, "jira-acting")

	_, err := at.p.OnActionCall(nil, &model.ActionCall{Action: "nope", CallerPluginID: testTrustedPlugin})
	var appErr *model.AppError
	require.True(t, errors.As(err, &appErr))
	requireAppError(t, appErr, http.StatusNotFound, "unknown_action")

	_, err = at.p.OnActionCall(nil, &model.ActionCall{Action: actionGetIssue, CallerPluginID: "com.example.untrusted"})
	require.True(t, errors.As(err, &appErr))
	requireAppError(t, appErr, http.StatusForbidden, "caller_not_trusted")

	// Trust is checked again in the handler, after a configuration change.
	at.p.updateConfig(func(conf *config) { conf.EventBusTrustedPluginIds = "com.example.other" })
	def, _ := busActionByType(actionGetIssue)
	_, err = at.p.actionHandler(def)(&actions.Context{CallerPluginID: testTrustedPlugin}, actions.Fields{})
	require.True(t, errors.As(err, &appErr))
	requireAppError(t, appErr, http.StatusForbidden, "caller_not_trusted")

	p := &Plugin{}
	p.updateConfig(func(conf *config) { conf.EventBusTrustedPluginIds = testTrustedPlugin })
	_, err = p.OnActionCall(nil, &model.ActionCall{Action: actionGetIssue, CallerPluginID: testTrustedPlugin})
	require.True(t, errors.As(err, &appErr))
	requireAppError(t, appErr, http.StatusServiceUnavailable, "not_ready")
}

func TestGetIssueAction(t *testing.T) {
	at := newActionTest(t, externalConfig{})
	at.connect(testActingUserID, "jira-acting")
	at.connect(testAssigneeUserID, "jira-assignee")
	longDescription := strings.Repeat("d", 3000)
	at.jira.on("GET", "/rest/api/2/issue/ABC-1", http.StatusOK, strings.Replace(testIssueJSON, "Steps to reproduce", longDescription, 1))

	out, appErr := at.callAsUser(t, actionGetIssue, map[string]model.EventValue{"issue_key": actions.Text("abc-1")})
	require.Nil(t, appErr)
	assert.Equal(t, map[string]any{
		"instance_url":     at.instance.GetID().String(),
		"url":              at.instance.GetID().String() + "/browse/ABC-1",
		"issue_key":        "ABC-1",
		"issue_type":       "Bug",
		"summary":          "Login fails",
		"description":      longDescription,
		"project_key":      "ABC",
		"project_name":     "Alpha",
		"status":           "In Progress",
		"status_category":  "indeterminate",
		"priority":         "High",
		"labels":           "backend, login",
		"assignee_jira_id": "jira-assignee",
		"assignee_name":    "Ann Assignee",
		"assignee_user_id": testAssigneeUserID,
		"reporter_jira_id": "jira-acting",
		"reporter_name":    "Ada Acting",
		"reporter_user_id": testActingUserID,
		"created_at":       "2026-12-01T10:00:00Z",
		"updated_at":       "2026-12-02T11:30:00Z",
		"issue_id":         int64(10001),
		"secured":          false,
	}, texts(out))
	assert.Equal(t, model.EventTypeTextarea, out["description"].Type)

	_, appErr = at.callAsUser(t, actionGetIssue, map[string]model.EventValue{"issue_key": actions.Text("ABC-404")})
	requireAppError(t, appErr, http.StatusNotFound, "not_found")

	_, appErr = at.callAsUser(t, actionGetIssue, nil)
	requireAppError(t, appErr, http.StatusBadRequest, "invalid_input")
}

func TestActionsSecuredIssues(t *testing.T) {
	setup := func(t *testing.T, hideSecured bool) *actionTest {
		at := newActionTest(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: hideSecured})
		at.connect(testActingUserID, "jira-acting")
		at.withServiceUser()
		at.jira.on("GET", "/rest/api/2/issue/ABC-2", http.StatusOK, testSecuredIssueJSON)
		at.jira.on("GET", "/rest/api/2/issue/ABC-1/comment/10010", http.StatusOK,
			`{"id":"10010","body":"internal","author":{"accountId":"jira-acting"},"visibility":{"type":"role","value":"Developers"}}`)
		at.jira.on("GET", "/rest/api/2/issue/ABC-1", http.StatusOK, testIssueJSON)
		return at
	}
	issue2 := map[string]model.EventValue{"issue_key": actions.Text("ABC-2")}
	comment := map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "comment_id": actions.Int(10010)}

	t.Run("service user refused while secured content is hidden", func(t *testing.T) {
		at := setup(t, true)
		_, appErr := at.call(t, actionGetIssue, model.ActingAsBot, "", issue2)
		requireAppError(t, appErr, http.StatusForbidden, "forbidden")

		_, appErr = at.call(t, actionGetIssueComment, model.ActingAsBot, "", comment)
		requireAppError(t, appErr, http.StatusForbidden, "forbidden")

		_, appErr = at.call(t, actionAddIssueComment, model.ActingAsBot, "", map[string]model.EventValue{
			"issue_key": actions.Text("ABC-2"), "comment": actions.Textarea("hi"),
		})
		requireAppError(t, appErr, http.StatusForbidden, "forbidden")
		assert.False(t, at.jira.sent("POST", "/rest/api/2/issue/ABC-2/comment"))
	})

	t.Run("users keep their own Jira access", func(t *testing.T) {
		at := setup(t, true)
		out, appErr := at.callAsUser(t, actionGetIssue, issue2)
		require.Nil(t, appErr)
		assert.True(t, out["secured"].Bool)
		assert.Equal(t, "Internal", out["security_level"].Text)

		out, appErr = at.callAsUser(t, actionGetIssueComment, comment)
		require.Nil(t, appErr)
		assert.Equal(t, "Developers", out["comment_visibility"].Text)
	})

	t.Run("service user allowed when secured content is shared", func(t *testing.T) {
		at := setup(t, false)
		out, appErr := at.call(t, actionGetIssue, model.ActingAsBot, "", issue2)
		require.Nil(t, appErr)
		assert.True(t, out["secured"].Bool)
	})
}

func TestSearchIssuesAction(t *testing.T) {
	at := newActionTest(t, externalConfig{SecurityLevelEmptyForJiraSubscriptions: true})
	at.connect(testActingUserID, "jira-acting")
	at.withServiceUser()
	at.jira.on("GET", "/rest/api/2/search", http.StatusOK, `{"issues":[
		{"key":"ABC-1","fields":{"summary":"Login fails","status":{"name":"Open"}}},
		{"key":"ABC-2","fields":{"summary":"Secret","status":{"name":"Open"},"security":{"id":"1","name":"Internal"}}}]}`)

	jql := map[string]model.EventValue{"jql": actions.Text("project = ABC"), "limit": actions.Int(5)}
	out, appErr := at.callAsUser(t, actionSearchIssues, jql)
	require.Nil(t, appErr)
	assert.Equal(t, "ABC-1 [Open] Login fails\nABC-2 [Open] Secret", out["issues"].Text)
	assert.Equal(t, "ABC-1, ABC-2", out["issue_keys"].Text)
	assert.Equal(t, int64(2), out["count"].Int)
	req := at.jira.request(t, "GET", "/rest/api/2/search")
	assert.Equal(t, "project = ABC", req.query.Get("jql"))
	assert.Equal(t, "5", req.query.Get("maxResults"))

	out, appErr = at.call(t, actionSearchIssues, model.ActingAsBot, "", jql)
	require.Nil(t, appErr)
	assert.Equal(t, "ABC-1 [Open] Login fails", out["issues"].Text)
	assert.Equal(t, int64(1), out["count"].Int)

	for _, limit := range []int64{0, maxSearchLimit + 1} {
		_, appErr = at.callAsUser(t, actionSearchIssues, map[string]model.EventValue{"jql": actions.Text("x"), "limit": actions.Int(limit)})
		requireAppError(t, appErr, http.StatusBadRequest, "invalid_input")
	}
	_, appErr = at.callAsUser(t, actionSearchIssues, map[string]model.EventValue{"jql": actions.Text(" ")})
	requireAppError(t, appErr, http.StatusBadRequest, "invalid_input")
}

func TestIssueCommentActions(t *testing.T) {
	at := newActionTest(t, externalConfig{})
	at.connect(testActingUserID, "jira-acting")
	commentJSON := `{"id":"10010","body":"Looks good","author":{"accountId":"jira-acting","displayName":"Ada Acting"},
		"created":"2026-12-03T09:00:00.000+0000","updated":"2026-12-03T09:05:00.000+0000"}`
	at.jira.on("GET", "/rest/api/2/issue/ABC-1/comment/10010", http.StatusOK, commentJSON)
	at.jira.on("POST", "/rest/api/2/issue/ABC-1/comment", http.StatusCreated, commentJSON)

	want := map[string]any{
		"instance_url":           at.instance.GetID().String(),
		"issue_key":              "ABC-1",
		"url":                    at.instance.GetID().String() + "/browse/ABC-1?focusedCommentId=10010",
		"comment":                "Looks good",
		"comment_author_jira_id": "jira-acting",
		"comment_author_name":    "Ada Acting",
		"comment_author_user_id": testActingUserID,
		"created_at":             "2026-12-03T09:00:00Z",
		"updated_at":             "2026-12-03T09:05:00Z",
		"comment_id":             int64(10010),
	}

	out, appErr := at.callAsUser(t, actionGetIssueComment, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "comment_id": actions.Int(10010)})
	require.Nil(t, appErr)
	assert.Equal(t, want, texts(out))

	out, appErr = at.callAsUser(t, actionAddIssueComment, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "comment": actions.Textarea("Looks good")})
	require.Nil(t, appErr)
	assert.Equal(t, want, texts(out))
	assert.Contains(t, at.jira.request(t, "POST", "/rest/api/2/issue/ABC-1/comment").body, `"body":"Looks good"`)

	_, appErr = at.callAsUser(t, actionAddIssueComment, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "comment": actions.Textarea(" ")})
	requireAppError(t, appErr, http.StatusBadRequest, "invalid_input")

	at.jira.on("POST", "/rest/api/2/issue/ABC-3/comment", http.StatusForbidden, `{"errorMessages":["You do not have the permission to comment on this issue."]}`)
	_, appErr = at.callAsUser(t, actionAddIssueComment, map[string]model.EventValue{"issue_key": actions.Text("ABC-3"), "comment": actions.Textarea("hi")})
	requireAppError(t, appErr, http.StatusForbidden, "forbidden")
}

func TestTransitionActions(t *testing.T) {
	at := newActionTest(t, externalConfig{})
	at.connect(testActingUserID, "jira-acting")
	at.jira.on("GET", "/rest/api/2/issue/ABC-1", http.StatusOK, testIssueJSON)
	at.jira.on("GET", "/rest/api/2/issue/ABC-1/transitions", http.StatusOK, `{"transitions":[
		{"id":"11","name":"Start review","to":{"name":"In Review"}},
		{"id":"21","name":"Done","to":{"name":"Done"}},
		{"id":"31","name":"Close","to":{"name":"Done"}}]}`)
	at.jira.on("POST", "/rest/api/2/issue/ABC-1/transitions", http.StatusNoContent, "")

	out, appErr := at.callAsUser(t, actionGetIssueTransitions, map[string]model.EventValue{"issue_key": actions.Text("ABC-1")})
	require.Nil(t, appErr)
	assert.Equal(t, "Start review: In Review\nDone: Done\nClose: Done", out["transitions"].Text)
	assert.Equal(t, "In Review, Done", out["to_statuses"].Text)
	assert.Equal(t, "In Progress", out["status"].Text)
	assert.Equal(t, int64(3), out["count"].Int)

	out, appErr = at.callAsUser(t, actionTransitionIssue, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "to_status": actions.Text("in rev")})
	require.Nil(t, appErr)
	assert.Equal(t, "ABC-1", out["issue_key"].Text)
	assert.Contains(t, at.jira.request(t, "POST", "/rest/api/2/issue/ABC-1/transitions").body, `"id":"11"`)

	_, appErr = at.callAsUser(t, actionTransitionIssue, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "to_status": actions.Text("Blocked")})
	requireAppError(t, appErr, http.StatusBadRequest, "invalid_input")
}

func TestListProjectsAction(t *testing.T) {
	at := newActionTest(t, externalConfig{})
	at.connect(testActingUserID, "jira-acting")
	at.jira.on("GET", "/rest/api/2/project", http.StatusOK, `[{"key":"ABC","name":"Alpha"},{"key":"XYZ","name":"Zeta"},{"key":"QQQ","name":"Queue"}]`)

	out, appErr := at.callAsUser(t, actionListProjects, map[string]model.EventValue{"limit": actions.Int(2)})
	require.Nil(t, appErr)
	assert.Equal(t, "ABC: Alpha\nXYZ: Zeta", out["projects"].Text)
	assert.Equal(t, "ABC, XYZ", out["project_keys"].Text)
	assert.Equal(t, int64(2), out["count"].Int)
}

func TestCreateIssueAction(t *testing.T) {
	at := newActionTest(t, externalConfig{})
	at.connect(testActingUserID, "jira-acting")
	at.jira.on("POST", "/rest/api/2/issue", http.StatusCreated, `{"id":"10001","key":"ABC-1"}`)
	at.jira.on("GET", "/rest/api/2/issue/ABC-1", http.StatusOK, testIssueJSON)

	out, appErr := at.callAsUser(t, actionCreateIssue, map[string]model.EventValue{
		"project_key": actions.Text("abc"),
		"issue_type":  actions.Text("Bug"),
		"summary":     actions.Text("Login fails"),
		"description": actions.Textarea("Steps to reproduce"),
		"priority":    actions.Text("High"),
		"labels":      actions.Text("backend, login\nbackend"),
	})
	require.Nil(t, appErr)
	assert.Equal(t, "ABC-1", out["issue_key"].Text)

	var sent struct {
		Fields map[string]any `json:"fields"`
	}
	require.NoError(t, json.Unmarshal([]byte(at.jira.request(t, "POST", "/rest/api/2/issue").body), &sent))
	assert.Equal(t, map[string]any{"key": "ABC"}, sent.Fields["project"])
	assert.Equal(t, map[string]any{"name": "Bug"}, sent.Fields["issuetype"])
	assert.Equal(t, map[string]any{"name": "High"}, sent.Fields["priority"])
	assert.Equal(t, []any{"backend", "login"}, sent.Fields["labels"])
	assert.Equal(t, "Steps to reproduce", sent.Fields["description"])

	for name, fields := range map[string]map[string]model.EventValue{
		"missing summary": {"project_key": actions.Text("ABC"), "issue_type": actions.Text("Bug")},
		"label with space": {
			"project_key": actions.Text("ABC"), "issue_type": actions.Text("Bug"), "summary": actions.Text("s"),
			"labels": actions.Text("two words"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, appErr := at.callAsUser(t, actionCreateIssue, fields)
			requireAppError(t, appErr, http.StatusBadRequest, "invalid_input")
		})
	}

	at.jira.on("POST", "/rest/api/2/issue", http.StatusBadRequest, `{"errors":{"components":"Component/s is required."}}`)
	_, appErr = at.callAsUser(t, actionCreateIssue, map[string]model.EventValue{
		"project_key": actions.Text("ABC"), "issue_type": actions.Text("Bug"), "summary": actions.Text("s"),
	})
	requireAppError(t, appErr, http.StatusBadRequest, "invalid_input")
}

func TestActionsCheckActingUserCanPost(t *testing.T) {
	at := newActionTest(t, externalConfig{})
	at.withServiceUser()
	at.api.On("GetPost", testPostID).Return(&model.Post{Id: testPostID, ChannelId: testChannelID}, nil)
	at.api.On("HasPermissionToChannel", testOtherUserID, testChannelID, model.PermissionReadChannel).Return(false)

	// The origin user hasn't connected Jira, so the service user would post for them.
	_, appErr := at.call(t, actionAttachPostToIssue, model.ActingAsOriginUser, testOtherUserID, map[string]model.EventValue{
		"issue_key": actions.Text("ABC-1"), "post_id": actions.Text(testPostID),
	})
	requireAppError(t, appErr, http.StatusForbidden, "forbidden")

	_, appErr = at.call(t, actionCreateIssue, model.ActingAsGrantedUser, testOtherUserID, map[string]model.EventValue{
		"project_key": actions.Text("ABC"), "issue_type": actions.Text("Bug"), "summary": actions.Text("s"),
		"channel_id": actions.Text(testChannelID),
	})
	requireAppError(t, appErr, http.StatusForbidden, "forbidden")
	assert.False(t, at.jira.sent("POST", "/rest/api/2/issue"))
}

func TestAssignActions(t *testing.T) {
	at := newActionTest(t, externalConfig{})
	at.connect(testActingUserID, "jira-acting")
	at.connect(testAssigneeUserID, "jira-assignee")
	at.jira.on("GET", "/rest/api/2/issue/ABC-1", http.StatusOK, testIssueJSON)
	at.jira.on("PUT", "/rest/api/2/issue/ABC-1/assignee", http.StatusNoContent, "")
	at.jira.on("GET", "/rest/api/2/user/assignable/search", http.StatusOK, `[{"accountId":"jira-ann","displayName":"Ann"}]`)

	out, appErr := at.callAsUser(t, actionAssignIssue, map[string]model.EventValue{
		"issue_key": actions.Text("ABC-1"), "assignee_user_id": actions.Text(testAssigneeUserID),
	})
	require.Nil(t, appErr)
	assert.Equal(t, "ABC-1", out["issue_key"].Text)
	assert.Contains(t, at.jira.request(t, "PUT", "/rest/api/2/issue/ABC-1/assignee").body, `"accountId":"jira-assignee"`)

	for name, fields := range map[string]map[string]model.EventValue{
		"neither":       {"issue_key": actions.Text("ABC-1")},
		"both":          {"issue_key": actions.Text("ABC-1"), "assignee": actions.Text("ann"), "assignee_user_id": actions.Text(testAssigneeUserID)},
		"short search":  {"issue_key": actions.Text("ABC-1"), "assignee": actions.Text("an")},
		"not connected": {"issue_key": actions.Text("ABC-1"), "assignee_user_id": actions.Text(testOtherUserID)},
	} {
		t.Run(name, func(t *testing.T) {
			_, appErr := at.callAsUser(t, actionAssignIssue, fields)
			requireAppError(t, appErr, http.StatusBadRequest, "invalid_input")
		})
	}

	_, appErr = at.callAsUser(t, actionAssignIssue, map[string]model.EventValue{"issue_key": actions.Text("ABC-1"), "assignee": actions.Text("ann")})
	require.Nil(t, appErr)

	_, appErr = at.callAsUser(t, actionAssignIssue, map[string]model.EventValue{"issue_key": actions.Text("ABC-9"), "assignee": actions.Text("ann")})
	requireAppError(t, appErr, http.StatusNotFound, "not_found")

	_, appErr = at.callAsUser(t, actionUnassignIssue, map[string]model.EventValue{"issue_key": actions.Text("ABC-1")})
	require.Nil(t, appErr)
}

func TestJiraAppError(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		reason string
	}{
		{RESTError{errors.New("bad"), http.StatusBadRequest}, http.StatusBadRequest, "invalid_input"},
		{RESTError{errors.New("expired"), http.StatusUnauthorized}, http.StatusUnauthorized, "jira_unauthorized"},
		{pkgerrors.WithMessage(RESTError{errors.New("no"), http.StatusForbidden}, "wrapped"), http.StatusForbidden, "forbidden"},
		{assignNotice{RESTError{errors.New("missing"), http.StatusNotFound}}, http.StatusNotFound, "not_found"},
		{RESTError{errors.New("down"), http.StatusInternalServerError}, http.StatusBadGateway, "jira_error"},
		{RESTError{errors.New("conflict"), http.StatusConflict}, http.StatusBadGateway, "jira_error"},
		{errors.New("connection refused"), http.StatusBadGateway, "jira_error"},
		{errWebhookSetupNoAdminToken, http.StatusServiceUnavailable, "not_configured"},
		{busError("x", "custom", http.StatusTeapot, ""), http.StatusTeapot, "custom"},
	} {
		requireAppError(t, jiraAppError("test", tc.err), tc.status, tc.reason)
	}
}

func TestActionDeadline(t *testing.T) {
	assert.Equal(t, 13*time.Second, actionDeadline(readActionTimeoutSeconds))
	assert.Equal(t, 18*time.Second, actionDeadline(0))
	assert.Equal(t, time.Second, actionDeadline(2))
}

func TestClampActionResults(t *testing.T) {
	p, _ := newBusTestPlugin(t, externalConfig{})
	out := p.clampActionResults("test", actions.Fields{
		"ok":       actions.Text(strings.Repeat("a", model.ActionTextMaxRunes)),
		"too_long": actions.Text(strings.Repeat("a", model.ActionTextMaxRunes+1)),
		"body":     actions.Textarea(strings.Repeat("a", 5000)),
	})
	assert.Contains(t, out, "ok")
	assert.NotContains(t, out, "too_long")
	assert.Contains(t, out, "body")
}

func TestActionResultFieldsMatchEvents(t *testing.T) {
	// Results reuse event keys, so a caller can feed an event's issue_key or comment_id straight
	// into an action.
	keys := func(fields []model.EventField) map[string]bool {
		out := map[string]bool{}
		for _, f := range fields {
			out[f.Key] = true
		}
		return out
	}
	results := keys(issueResultFields)
	for _, f := range issueFields {
		assert.True(t, results[f.Key], f.Key)
	}
	results = keys(commentResultFields)
	for _, f := range commentFields {
		assert.True(t, results[f.Key], f.Key)
	}
}
