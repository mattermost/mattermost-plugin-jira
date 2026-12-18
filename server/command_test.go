// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	jira "github.com/andygrunwald/go-jira"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-jira/server/enterprise"
	"github.com/mattermost/mattermost-plugin-jira/server/utils"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/kvstore"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

const (
	mockUserIDWithNotifications    = "1"
	mockUserIDWithoutNotifications = "2"
	mockUserIDUnknown              = "3"
	mockUserIDSysAdmin             = "4"
	mockUserIDNonSysAdmin          = "5"
	mattermostSiteURL              = "https://somelink.com"
)

type mockUserStoreKV struct {
	mockUserStore
	connections map[types.ID]*Connection
	users       map[types.ID]*User
}

var _ UserStore = (*mockUserStoreKV)(nil)

func (store mockUserStoreKV) LoadConnection(instanceID, mattermostUserID types.ID) (*Connection, error) {
	connection, ok := store.connections[mattermostUserID]
	if !ok {
		return nil, errors.Wrapf(kvstore.ErrNotFound, "TESTING connection %q %q", instanceID, mattermostUserID)
	}
	return connection, nil
}

func (store mockUserStoreKV) LoadUser(mattermostUserID types.ID) (*User, error) {
	user, ok := store.users[mattermostUserID]
	if !ok {
		return nil, errors.Errorf("TESTING user %q not found", mattermostUserID)
	}
	return user, nil
}

func (store mockUserStoreKV) DeleteConnection(instanceID, mattermostUserID types.ID) error {
	delete(store.connections, mattermostUserID)
	return nil
}

func (store mockUserStoreKV) StoreUser(user *User) error {
	store.users[user.MattermostUserID] = user
	return nil
}

func (store mockUserStoreKV) MapUsers(f func(*User) error) (int, error) {
	for _, user := range store.users {
		if err := f(user); err != nil {
			return 0, err
		}
	}
	return 0, nil
}

func getMockUserStoreKV() mockUserStoreKV {
	newuser := func(id types.ID) *User {
		u := NewUser(id)
		u.ConnectedInstances.Set(testInstance1.Common())
		return u
	}

	connection := Connection{
		User: jira.User{
			AccountID: "test-AccountID",
		},
	}

	withNotifications := connection // copy
	withNotifications.Settings = &ConnectionSettings{
		Notifications: true,
		RolesForDMNotification: map[string]bool{
			assigneeRole: true,
			mentionRole:  true,
			reporterRole: true,
			watchingRole: true,
		},
	}

	return mockUserStoreKV{
		users: map[types.ID]*User{
			"connected_user":               newuser("connected_user"),
			"non_connected_user":           NewUser("non_connected_user"),
			mockUserIDWithNotifications:    newuser(mockUserIDWithNotifications),
			mockUserIDWithoutNotifications: newuser(mockUserIDWithoutNotifications),
		},
		connections: map[types.ID]*Connection{
			mockUserIDWithNotifications:    &withNotifications,
			mockUserIDWithoutNotifications: &connection,
			"connected_user":               &connection,
		},
	}
}

func mockUserStoreKVWithConnected(connectedUserIDs ...types.ID) mockUserStoreKV {
	store := getMockUserStoreKV()
	for _, id := range connectedUserIDs {
		store.connections[id] = &Connection{User: jira.User{AccountID: "test-AccountID"}}
	}
	return store
}

type mockInstanceStoreKV struct {
	mockInstanceStore
	kv *sync.Map
	*Instances
	*Plugin
}

var _ InstanceStore = (*mockInstanceStoreKV)(nil)

func (store *mockInstanceStoreKV) LoadInstances() (*Instances, error) {
	return store.Instances, nil
}

func (store *mockInstanceStoreKV) LoadInstance(id types.ID) (Instance, error) {
	v, ok := store.kv.Load(id)
	if !ok {
		return nil, errors.Errorf("instance %q not found", id)
	}
	instance := v.(Instance)
	return instance, nil
}

func (p *Plugin) getMockInstanceStoreKV(n int) *mockInstanceStoreKV {
	kv := sync.Map{}
	instances := NewInstances()

	if n > 2 || n == 0 {
		return &mockInstanceStoreKV{
			kv:        &kv,
			Instances: instances,
			Plugin:    p,
		}
	}

	for i, ti := range []*testInstance{testInstance1, testInstance2} {
		if i >= n {
			break
		}
		instance := *ti
		p.client = pluginapi.NewClient(p.API, p.Driver)
		instance.Plugin = p
		instances.Set(instance.Common())

		kv.Store(instance.GetID(), &instance)
	}

	return &mockInstanceStoreKV{
		kv:        &kv,
		Instances: instances,
		Plugin:    p,
	}
}

func TestPlugin_ExecuteCommand_Settings(t *testing.T) {
	p := &Plugin{}
	tc := TestConfiguration{}
	p.updateConfig(func(conf *config) {
		conf.Secret = tc.Secret
		conf.mattermostSiteURL = mattermostSiteURL
	})
	api := &plugintest.API{}
	api.On("LogError", mock.AnythingOfType("string")).Return(nil)

	tests := map[string]struct {
		commandArgs  *model.CommandArgs
		numInstances int
		expectedMsg  string
	}{
		"no storage": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings", UserId: mockUserIDUnknown},
			numInstances: 2,
			expectedMsg:  "Failed to load your connection to Jira. Error: TESTING user \"3\" not found.",
		},
		"user not found": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings", UserId: mockUserIDUnknown},
			numInstances: 0,
			expectedMsg:  "Failed to load your connection to Jira. Error: TESTING user \"3\" not found.",
		},
		"no params, with notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Current settings:\n\t- Notifications for assignee: on \n\t- Notifications for mention: on \n\t- Notifications for reporter: on \n\t- Notifications for watching: on",
		},
		"no params, without notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Current settings:\n\t- Notifications for assignee: off \n\t- Notifications for mention: off \n\t- Notifications for reporter: off \n\t- Notifications for watching: off",
		},
		"unknown setting": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings" + " test", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Unknown setting.",
		},
		"set notifications without value": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings" + " notifications", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "`/jira settings notifications [assignee|mention|reporter|watching] [value]`\n* Invalid command args.",
		},
		"set notification with unknown value": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications test", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "`/jira settings notifications [assignee|mention|reporter|watching] [value]`\n* Invalid command args.",
		},
		"enable assignee notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications assignee on", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Assignee notifications on.",
		},
		"disable assignee notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications assignee off", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Assignee notifications off.",
		},
		"enable reporter notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications reporter on", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Reporter notifications on.",
		},
		"disable reporter notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications reporter off", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Reporter notifications off.",
		},
		"enable mention notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications mention on", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Mention notifications on.",
		},
		"disable mention notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications mention off", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Mention notifications off.",
		},
		"enable watching notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications watching on", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Watching notifications on.",
		},
		"disable watching notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira settings notifications watching off", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Watching notifications off.",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			isSendEphemeralPostCalled := false

			currentTestAPI := api
			currentTestAPI.On("SendEphemeralPost", mock.AnythingOfType("string"), mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
				isSendEphemeralPostCalled = true

				post := args.Get(1).(*model.Post)
				assert.Equal(t, tt.expectedMsg, post.Message)
			}).Once().Return(&model.Post{})

			p.SetAPI(currentTestAPI)
			p.client = pluginapi.NewClient(p.API, p.Driver)
			p.instanceStore = p.getMockInstanceStoreKV(tt.numInstances)
			p.userStore = getMockUserStoreKV()

			_, err := p.ExecuteCommand(&plugin.Context{}, tt.commandArgs)
			require.Nil(t, err)

			assert.Equal(t, true, isSendEphemeralPostCalled)
		})
	}
}

func TestPlugin_ExecuteCommand_Instance_Settings(t *testing.T) {
	p := &Plugin{}
	tc := TestConfiguration{}
	p.updateConfig(func(conf *config) {
		conf.Secret = tc.Secret
		conf.mattermostSiteURL = mattermostSiteURL
	})
	api := &plugintest.API{}
	api.On("LogError", mock.AnythingOfType("string")).Return(nil)

	tests := map[string]struct {
		commandArgs  *model.CommandArgs
		numInstances int
		expectedMsg  string
	}{
		"no storage": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings", UserId: mockUserIDUnknown},
			numInstances: 2,
			expectedMsg:  "Failed to load your connection to Jira. Error: TESTING user \"3\" not found.",
		},
		"user not found": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings", UserId: mockUserIDUnknown},
			numInstances: 0,
			expectedMsg:  "Failed to load your connection to Jira. Error: TESTING user \"3\" not found.",
		},
		"no params, with notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Current settings:\n\t- Notifications for assignee: on \n\t- Notifications for mention: on \n\t- Notifications for reporter: on \n\t- Notifications for watching: on",
		},
		"no params, without notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Current settings:\n\t- Notifications for assignee: off \n\t- Notifications for mention: off \n\t- Notifications for reporter: off \n\t- Notifications for watching: off",
		},
		"unknown setting": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings" + " test", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Unknown setting.",
		},
		"set notifications without value": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings" + " notifications", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "`/jira settings notifications [assignee|mention|reporter|watching] [value]`\n* Invalid command args.",
		},
		"set notification with unknown value": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications test", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "`/jira settings notifications [assignee|mention|reporter|watching] [value]`\n* Invalid command args.",
		},
		"enable assignee notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications assignee on", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Assignee notifications on.",
		},
		"disable assignee notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications assignee off", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Assignee notifications off.",
		},
		"enable reporter notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications reporter on", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Reporter notifications on.",
		},
		"disable reporter notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications reporter off", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Reporter notifications off.",
		},
		"enable mention notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications mention on", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Mention notifications on.",
		},
		"disable mention notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications mention off", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Mention notifications off.",
		},
		"enable watching notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications watching on", UserId: mockUserIDWithoutNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Watching notifications on.",
		},
		"disable watching notifications": {
			commandArgs:  &model.CommandArgs{Command: "/jira instance settings notifications watching off", UserId: mockUserIDWithNotifications},
			numInstances: 1,
			expectedMsg:  "Settings updated:\n* Watching notifications off.",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			isSendEphemeralPostCalled := false

			currentTestAPI := api
			currentTestAPI.On("SendEphemeralPost", mock.AnythingOfType("string"), mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
				isSendEphemeralPostCalled = true

				post := args.Get(1).(*model.Post)
				assert.Equal(t, tt.expectedMsg, post.Message)
			}).Once().Return(&model.Post{})

			p.SetAPI(currentTestAPI)
			p.client = pluginapi.NewClient(p.API, p.Driver)
			p.instanceStore = p.getMockInstanceStoreKV(tt.numInstances)
			p.userStore = getMockUserStoreKV()

			_, err := p.ExecuteCommand(&plugin.Context{}, tt.commandArgs)
			require.Nil(t, err)

			assert.Equal(t, true, isSendEphemeralPostCalled)
		})
	}
}

func TestPlugin_ExecuteCommand_Installation(t *testing.T) {
	api := &plugintest.API{}
	api.On("LogError", mock.AnythingOfType("string")).Return(nil)
	api.On("LogDebug", mockAnythingOfTypeBatch("string", 11)...).Return(nil)
	api.On("KVSet", mock.AnythingOfType("string"), mock.Anything, mock.Anything).Return(nil)
	api.On("KVSetWithExpiry", mock.AnythingOfType("string"), mock.Anything, mock.Anything).Return(nil)
	api.On("KVGet", keyInstances).Return(nil, nil)
	api.On("KVGet", "rsa_key").Return(nil, nil)
	api.On("PublishWebSocketEvent", mock.AnythingOfType("string"), mock.Anything, mock.Anything)
	api.On("UnregisterCommand", mock.AnythingOfType("string"), mock.AnythingOfType("string")).Return(nil)

	sysAdminUser := &model.User{
		Id:    mockUserIDSysAdmin,
		Roles: "system_admin",
	}
	api.On("GetUser", mockUserIDSysAdmin).Return(sysAdminUser, nil)
	nonSysAdminUser := &model.User{
		Id:    mockUserIDNonSysAdmin,
		Roles: "",
	}
	api.On("GetUser", mockUserIDNonSysAdmin).Return(nonSysAdminUser, nil)

	statusResponses := map[string]struct {
		code int
		body string
	}{
		"/jiralink/status":     {http.StatusOK, `{"state": "RUNNING"}`},
		"/inaccessible/status": {http.StatusNotFound, ``},
		"/starting/status":     {http.StatusOK, `{"state": "STARTING"}`},
		"/broken-json/status":  {http.StatusOK, `{"invalid-json": }`},
	}
	jiraServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, ok := statusResponses[r.URL.Path]
		if !ok {
			resp.code = http.StatusNotFound
		}
		w.WriteHeader(resp.code)
		_, _ = w.Write([]byte(resp.body))
	}))
	defer jiraServer.Close()

	mmConfig := &model.Config{}
	mmConfig.ServiceSettings.AllowedUntrustedInternalConnections = model.NewPointer("127.0.0.1/32")
	api.On("GetConfig").Return(mmConfig)

	tests := map[string]struct {
		commandArgs       *model.CommandArgs
		numInstances      int
		expectedMsgPrefix string
	}{
		"no params - user is sys admin": {
			commandArgs:       &model.CommandArgs{Command: "/jira install", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: strings.TrimSpace(helpTextHeader + commonHelpText + sysAdminHelpText),
		},
		"no params - user is not sys admin": {
			commandArgs:       &model.CommandArgs{Command: "/jira install", UserId: mockUserIDNonSysAdmin},
			expectedMsgPrefix: strings.TrimSpace(helpTextHeader + commonHelpText),
		},
		"install server without URL": {
			commandArgs:       &model.CommandArgs{Command: "/jira install server", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: strings.TrimSpace(helpTextHeader + commonHelpText + sysAdminHelpText),
		},
		"install cloud instance without URL": {
			commandArgs:       &model.CommandArgs{Command: "/jira install cloud", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: "Installing Jira Cloud with the Atlassian Connect app is no longer supported.",
		},
		"install cloud instance as server": {
			commandArgs:       &model.CommandArgs{Command: "/jira install server https://mmtest.atlassian.net", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: "`https://mmtest.atlassian.net` is not a Jira server URL, it refers to Jira Cloud",
		},
		"install server instance using mattermost site URL": {
			commandArgs:       &model.CommandArgs{Command: "/jira install server https://somelink.com", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: "https://somelink.com is the Mattermost site URL. Please use your Jira URL",
		},
		"install cloud instance with Atlassian Connect": {
			numInstances:      0,
			commandArgs:       &model.CommandArgs{Command: "/jira install cloud https://mmtest.atlassian.net", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: "Installing Jira Cloud with the Atlassian Connect app is no longer supported. Atlassian is ending support for Connect apps on January 31, 2027",
		},
		"install valid server instance 1 preinstalled": {
			numInstances:      1,
			commandArgs:       &model.CommandArgs{Command: "/jira install server " + jiraServer.URL + "/jiralink", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: jiraServer.URL + "/jiralink has been successfully added",
		},
		"install valid server instance 2 preinstalled": {
			numInstances:      2,
			commandArgs:       &model.CommandArgs{Command: "/jira install server " + jiraServer.URL + "/jiralink", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: jiraServer.URL + "/jiralink has been successfully added",
		},
		"install inaccessible server instance": {
			numInstances:      0,
			commandArgs:       &model.CommandArgs{Command: "/jira install server " + jiraServer.URL + "/inaccessible", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: (&utils.JiraURLCheckError{}).Error(),
		},
		"install valid server instance in wrong state": {
			numInstances:      0,
			commandArgs:       &model.CommandArgs{Command: "/jira install server " + jiraServer.URL + "/starting", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: (&utils.JiraURLCheckError{}).Error(),
		},
		"install valid server instance with broken json response": {
			numInstances:      0,
			commandArgs:       &model.CommandArgs{Command: "/jira install server " + jiraServer.URL + "/broken-json", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: (&utils.JiraURLCheckError{}).Error(),
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			p := Plugin{}
			p.updateConfig(func(conf *config) {
				conf.mattermostSiteURL = mattermostSiteURL
				conf.rsaKey, _ = rsa.GenerateKey(rand.Reader, 1024) // #nosec G403
			})
			isSendEphemeralPostCalled := false

			// add valid license
			var license model.License
			license.SkuShortName = "professional"

			api.On("GetLicense").Return(&license)
			api.On("RegisterCommand", mock.Anything).Return(nil)
			api.On("GetBundlePath").Return("", nil)
			api.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Maybe()
			api.On("SendEphemeralPost", mock.AnythingOfType("string"), mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
				isSendEphemeralPostCalled = true

				post := args.Get(1).(*model.Post)
				actual := strings.TrimSpace(post.Message)
				assert.True(t, strings.HasPrefix(actual, tt.expectedMsgPrefix), "Expected returned message to start with: \n%s\nActual:\n%s", tt.expectedMsgPrefix, actual)
			}).Once().Return(&model.Post{})

			path, err := filepath.Abs("..")
			require.Nil(t, err)
			api.On("GetBundlePath").Return(path, nil)

			p.SetAPI(api)
			p.client = pluginapi.NewClient(p.API, p.Driver)
			_, filename, _, _ := runtime.Caller(0)
			htmlTemplates, textTemplates, err := p.loadTemplates(filepath.Dir(filename) + "/../assets/templates")
			require.NoError(t, err)
			p.htmlTemplates = htmlTemplates
			p.textTemplates = textTemplates

			store := NewStore(&p)
			p.instanceStore = p.getMockInstanceStoreKV(tt.numInstances)
			p.secretsStore = store
			p.userStore = getMockUserStoreKV()
			p.enterpriseChecker = enterprise.NewEnterpriseChecker(api)

			cmdResponse, err := p.ExecuteCommand(&plugin.Context{}, tt.commandArgs)
			require.Nil(t, err)
			require.NotNil(t, cmdResponse)
			assert.True(t, isSendEphemeralPostCalled)
		})
	}
}

func TestPlugin_ExecuteCommand_Uninstall(t *testing.T) {
	api := &plugintest.API{}

	sysAdminUser := &model.User{
		Id:    mockUserIDSysAdmin,
		Roles: "system_admin",
	}
	api.On("GetUser", mockUserIDSysAdmin).Return(sysAdminUser, nil)
	nonSysAdminUser := &model.User{
		Id:    mockUserIDNonSysAdmin,
		Roles: "",
	}
	api.On("GetUser", mockUserIDNonSysAdmin).Return(nonSysAdminUser, nil)

	tests := map[string]struct {
		commandArgs       *model.CommandArgs
		expectedMsgPrefix string
	}{
		"no params - user is sys admin": {
			commandArgs:       &model.CommandArgs{Command: "/jira uninstall", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: strings.TrimSpace(helpTextHeader + commonHelpText + sysAdminHelpText),
		},
		"no params - user is not sys admin": {
			commandArgs:       &model.CommandArgs{Command: "/jira uninstall", UserId: mockUserIDNonSysAdmin},
			expectedMsgPrefix: "`/jira uninstall` can only be run by a System Administrator.",
		},
		"uninstall with invalid option": {
			commandArgs:       &model.CommandArgs{Command: "/jira uninstall foo", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: strings.TrimSpace(helpTextHeader + commonHelpText + sysAdminHelpText),
		},
		"uninstall server instance without URL": {
			commandArgs:       &model.CommandArgs{Command: "/jira uninstall server", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: strings.TrimSpace(helpTextHeader + commonHelpText + sysAdminHelpText),
		},
		"uninstall cloud instance without URL": {
			commandArgs:       &model.CommandArgs{Command: "/jira uninstall cloud", UserId: mockUserIDSysAdmin},
			expectedMsgPrefix: strings.TrimSpace(helpTextHeader + commonHelpText + sysAdminHelpText),
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			p := Plugin{}
			p.updateConfig(func(conf *config) {
				conf.mattermostSiteURL = mattermostSiteURL
			})
			isSendEphemeralPostCalled := false
			currentTestAPI := api
			currentTestAPI.On("SendEphemeralPost", mock.AnythingOfType("string"), mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
				isSendEphemeralPostCalled = true

				post := args.Get(1).(*model.Post)
				actual := strings.TrimSpace(post.Message)
				assert.True(t, strings.HasPrefix(actual, tt.expectedMsgPrefix), "Expected returned message to start with: \n%s\nActual:\n%s", tt.expectedMsgPrefix, actual)
			}).Once().Return(&model.Post{})

			p.SetAPI(currentTestAPI)
			p.client = pluginapi.NewClient(p.API, p.Driver)

			cmdResponse, err := p.ExecuteCommand(&plugin.Context{}, tt.commandArgs)
			require.Nil(t, err)
			require.NotNil(t, cmdResponse)
			assert.True(t, isSendEphemeralPostCalled)
		})
	}
}

func TestUninstallCleanupWarnings(t *testing.T) {
	assert.Empty(t, uninstallCleanupWarnings(testInstance1.GetID(), UninstallCleanup{}),
		"a clean uninstall must not warn about anything")

	warnings := uninstallCleanupWarnings(testInstance1.GetID(), UninstallCleanup{
		FailedDisconnects: 1,
		UnreadableRecords: 2,
		SweepErr:          errors.New("TESTING kv store unavailable"),
		DeleteInstanceErr: errors.New("TESTING instance blob locked"),
	})
	require.Len(t, warnings, 4, "every cleanup failure has to reach the admin who ran the uninstall")
	assert.Contains(t, warnings[0], "TESTING kv store unavailable")
	assert.Contains(t, warnings[1], "disconnect 1 user(s)")
	assert.Contains(t, warnings[2], "read 2 Jira user record(s)")
	assert.Contains(t, warnings[3], "TESTING instance blob locked")

	// A bare `/jira disconnect` would pick a still-installed instance instead.
	disconnectCommand := "`/jira disconnect " + testInstance1.GetID().String() + "`"
	for _, warning := range warnings[:3] {
		assert.Contains(t, warning, disconnectCommand)
	}
}

func TestPlugin_ExecuteCommand_Assign(t *testing.T) {
	p := &Plugin{}
	tc := TestConfiguration{}
	p.updateConfig(func(conf *config) {
		conf.Secret = tc.Secret
		conf.mattermostSiteURL = mattermostSiteURL
	})

	tests := map[string]struct {
		commandArgs       *model.CommandArgs
		expectedMsgPrefix string
		SetupAPI          func(api *plugintest.API)
	}{
		"assign with no issue": {
			commandArgs: &model.CommandArgs{
				Command: "/jira assign",
				UserId:  mockUserIDWithNotifications,
			},
			expectedMsgPrefix: "Please specify an issue key and an assignee search string, in the form `/jira assign <issue-key> <assignee>`",
			SetupAPI:          func(api *plugintest.API) {},
		},
		"assign to valid issue but no user": {
			commandArgs: &model.CommandArgs{
				Command: "/jira assign INVALID",
				UserId:  mockUserIDWithNotifications,
			},
			expectedMsgPrefix: "Please specify an issue key and an assignee search string, in the form `/jira assign <issue-key> <assignee>`",
			SetupAPI:          func(api *plugintest.API) {},
		},
		"assign the valid issue to a non-existing user": {
			commandArgs: &model.CommandArgs{
				Command: "/jira assign VALID @unknownUser",
				UserId:  mockUserIDWithNotifications,
			},
			expectedMsgPrefix: "the mentioned user was not found",
			SetupAPI:          func(api *plugintest.API) {},
		},
		"assign the valid issue to a non-connected user": {
			commandArgs: &model.CommandArgs{
				Command: "/jira assign VALID @non_connected_user",
				UserId:  mockUserIDWithNotifications,
				UserMentions: model.UserMentionMap{
					"non_connected_user": "non_connected_user",
				},
			},
			expectedMsgPrefix: "the mentioned user is not connected to Jira",
			SetupAPI: func(api *plugintest.API) {
				api.On("LogWarn", mockAnythingOfTypeBatch("string", 5)...).Return(nil)
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}
			defer api.AssertExpectations(t)

			tt.SetupAPI(api)
			isSendEphemeralPostCalled := false
			api.On("SendEphemeralPost", mock.AnythingOfType("string"), mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
				isSendEphemeralPostCalled = true

				post := args.Get(1).(*model.Post)
				actual := strings.TrimSpace(post.Message)
				assert.True(
					t,
					strings.HasPrefix(actual, tt.expectedMsgPrefix),
					"Expected returned message to start with: \n %s\nActual:\n%s", tt.expectedMsgPrefix, actual)
			}).Once().Return(&model.Post{})

			p.SetAPI(api)
			p.instanceStore = p.getMockInstanceStoreKV(1)
			p.userStore = getMockUserStoreKV()

			cmdResponse, appError := p.ExecuteCommand(&plugin.Context{}, tt.commandArgs)
			require.Nil(t, appError)
			require.NotNil(t, cmdResponse)
			assert.True(t, isSendEphemeralPostCalled)
		})
	}
}
