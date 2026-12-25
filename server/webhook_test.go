// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"errors"
	"sync"
	"testing"
	"time"

	jira "github.com/andygrunwald/go-jira"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest/mock"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

func newTestChannelWebhook() *webhook {
	return &webhook{
		JiraWebhook: &JiraWebhook{
			Issue: jira.Issue{ID: "10001", Key: "PROJ-1"},
		},
		headline: "Actor **commented** on PROJ-1",
	}
}

// isDedupClaimOptions matches the KV options a dedup claim must use: an atomic
// write (no old value expected, since the key shouldn't yet exist) with the
// shared webhook dedup TTL.
func isDedupClaimOptions(opts model.PluginKVSetOptions) bool {
	return opts.Atomic && opts.OldValue == nil && opts.ExpireInSeconds == int64(webhookDedupTTL/time.Second)
}

// isDedupReleaseOptions matches the KV options produced by KV.Delete, which is
// implemented as a plain non-atomic write of a nil value.
func isDedupReleaseOptions(opts model.PluginKVSetOptions) bool {
	return !opts.Atomic && opts.ExpireInSeconds == 0
}

// fakeDedupKV emulates the KV store's atomic-claim semantics keyed on the actual
// dedup key, so tests assert on the dedup identity itself rather than on call
// counts. Returns an accessor for the currently held claims.
func fakeDedupKV(api *plugintest.API) func() []string {
	var mu sync.Mutex
	claimed := map[string]bool{}

	api.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.Anything, mock.MatchedBy(isDedupClaimOptions)).
		Return(func(key string, _ []byte, _ model.PluginKVSetOptions) (bool, *model.AppError) {
			mu.Lock()
			defer mu.Unlock()
			if claimed[key] {
				return false, nil
			}
			claimed[key] = true
			return true, nil
		})

	api.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.Anything, mock.MatchedBy(isDedupReleaseOptions)).
		Return(func(key string, _ []byte, _ model.PluginKVSetOptions) (bool, *model.AppError) {
			mu.Lock()
			defer mu.Unlock()
			delete(claimed, key)
			return true, nil
		}).Maybe()

	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		keys := make([]string, 0, len(claimed))
		for k := range claimed {
			keys = append(keys, k)
		}
		return keys
	}
}

func newTestPluginWithAPI(api *plugintest.API) *Plugin {
	p := &Plugin{}
	p.SetAPI(api)
	p.client = pluginapi.NewClient(api, p.Driver)
	return p
}

func TestPostToChannelDeduplicatesConcurrentDeliveries(t *testing.T) {
	t.Run("concurrent deliveries for the same channel post only once", func(t *testing.T) {
		api := &plugintest.API{}
		claimedKeys := fakeDedupKV(api)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "post1"}, nil).Once()
		api.On("LogDebug", mockAnythingOfTypeBatch("string", 3)...).Return()

		p := newTestPluginWithAPI(api)

		const callers = 25
		var wg sync.WaitGroup
		wg.Add(callers)
		start := make(chan struct{})
		for i := 0; i < callers; i++ {
			go func() {
				defer wg.Done()
				<-start
				_, _, err := newTestChannelWebhook().PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "")
				require.NoError(t, err)
			}()
		}
		close(start)
		wg.Wait()

		// One key means every delivery computed the same dedup identity.
		require.Len(t, claimedKeys(), 1)
		api.AssertExpectations(t)
	})

	t.Run("overlapping subscriptions on the same channel still post only once", func(t *testing.T) {
		// Two subscriptions on the same channel produce identical webhook content
		// but different subscription names; the dedup key must ignore the name.
		api := &plugintest.API{}
		claimedKeys := fakeDedupKV(api)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "post1"}, nil).Once()
		api.On("LogDebug", mockAnythingOfTypeBatch("string", 3)...).Return().Once()

		p := newTestPluginWithAPI(api)

		_, _, err := newTestChannelWebhook().PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "subscription-a")
		require.NoError(t, err)

		post, _, err := newTestChannelWebhook().PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "subscription-b")
		require.NoError(t, err)
		require.Nil(t, post)

		require.Len(t, claimedKeys(), 1)
		api.AssertExpectations(t)
	})

	t.Run("different channels each get their own post", func(t *testing.T) {
		api := &plugintest.API{}
		claimedKeys := fakeDedupKV(api)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "post1"}, nil).Twice()

		p := newTestPluginWithAPI(api)

		_, _, err := newTestChannelWebhook().PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "")
		require.NoError(t, err)
		_, _, err = newTestChannelWebhook().PostToChannel(p, "instance-1", "channel-2", "bot-user-id", "")
		require.NoError(t, err)

		// Two distinct keys means the channel ID is part of the dedup identity.
		require.Len(t, claimedKeys(), 2)
		api.AssertExpectations(t)
	})

	t.Run("a failed post releases the claim so the event can be redelivered", func(t *testing.T) {
		api := &plugintest.API{}
		claimedKeys := fakeDedupKV(api)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).
			Return((*model.Post)(nil), model.NewAppError("CreatePost", "boom", nil, "", 500)).Once()

		p := newTestPluginWithAPI(api)

		_, status, err := newTestChannelWebhook().PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "")
		require.Error(t, err)
		require.Equal(t, 500, status)
		require.Empty(t, claimedKeys(), "the claim should be released when the post fails")

		// A redelivery of the same event now succeeds instead of being skipped.
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "post1"}, nil).Once()

		post, _, err := newTestChannelWebhook().PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "")
		require.NoError(t, err)
		require.NotNil(t, post)
		require.Len(t, claimedKeys(), 1)
		api.AssertExpectations(t)
	})
}

type assigneeKey struct {
	instanceID   types.ID
	jiraUserName string
}

type stubAssigneeUserStore struct {
	mockUserStore
	jiraToMM map[assigneeKey]types.ID
}

func (s stubAssigneeUserStore) LoadMattermostUserID(instanceID types.ID, jiraUserName string) (types.ID, error) {
	if id, ok := s.jiraToMM[assigneeKey{instanceID, jiraUserName}]; ok {
		return id, nil
	}
	return "", errors.New("not found")
}

func TestPostToChannelAssigneeUsesMattermostHandle(t *testing.T) {
	t.Run("mentions only the connected Cloud assignee and preserves the actor and summary", func(t *testing.T) {
		api := &plugintest.API{}
		fakeDedupKV(api)
		api.On("GetUser", "mm-user-alice").Return(&model.User{Id: "mm-user-alice", Username: "alice"}, nil).Once()

		var createdMsg string
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
			createdMsg = args.Get(0).(*model.Post).Message
		}).Return(&model.Post{Id: "post-1"}, nil).Once()

		p := newTestPluginWithAPI(api)
		p.userStore = stubAssigneeUserStore{
			jiraToMM: map[assigneeKey]types.ID{{"instance-1", "acc-alice"}: "mm-user-alice"},
		}

		jwh := &JiraWebhook{
			User: jira.User{DisplayName: "Bob **assigned** Alice Smith to"},
			Issue: jira.Issue{
				ID:   "10001",
				Key:  "PROJ-1",
				Self: "https://jira.example/rest/api/2/issue/10001",
				Fields: &jira.IssueFields{
					Type:     jira.IssueType{Name: "Story"},
					Summary:  "Check **assigned** Alice Smith to",
					Assignee: &jira.User{AccountID: "acc-alice", DisplayName: "Alice Smith"},
				},
			},
		}
		wh := parseWebhookAssigned(jwh, "", jwh.mdIssueAssignee())
		key := channelPostDedupKey("instance-1", wh, "channel-1")

		_, _, err := wh.PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "")
		require.NoError(t, err)
		assert.Equal(t, "Bob **assigned** Alice Smith to **assigned** @alice to story [PROJ-1: Check **assigned** Alice Smith to](https://jira.example/browse/PROJ-1)", createdMsg)
		assert.Equal(t, key, channelPostDedupKey("instance-1", wh, "channel-1"))
		api.AssertExpectations(t)
	})

	checkNameMatch := func(t *testing.T, accountID string) {
		t.Helper()
		api := &plugintest.API{}
		fakeDedupKV(api)
		api.On("GetUser", "mm-user-bob").Return(&model.User{Id: "mm-user-bob", Username: "bob"}, nil).Once()

		var createdMsg string
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
			createdMsg = args.Get(0).(*model.Post).Message
		}).Return(&model.Post{Id: "post-2"}, nil).Once()

		p := newTestPluginWithAPI(api)
		p.userStore = stubAssigneeUserStore{
			jiraToMM: map[assigneeKey]types.ID{{"instance-1", "bob.jira"}: "mm-user-bob"},
		}

		jwh := &JiraWebhook{
			User: jira.User{DisplayName: "Alice"},
			Issue: jira.Issue{
				ID:   "10002",
				Key:  "PROJ-2",
				Self: "https://jira.example/rest/api/2/issue/10002",
				Fields: &jira.IssueFields{
					Type:     jira.IssueType{Name: "Story"},
					Summary:  "Update docs",
					Assignee: &jira.User{AccountID: accountID, Name: "bob.jira", DisplayName: "Bob Jones"},
				},
			},
		}
		wh := parseWebhookAssigned(jwh, "", jwh.mdIssueAssignee())
		key := channelPostDedupKey("instance-1", wh, "channel-1")

		_, _, err := wh.PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "")
		require.NoError(t, err)
		assert.Equal(t, "Alice **assigned** @bob to story [PROJ-2: Update docs](https://jira.example/browse/PROJ-2)", createdMsg)
		assert.Equal(t, key, channelPostDedupKey("instance-1", wh, "channel-1"))
		api.AssertExpectations(t)
	}
	t.Run("uses connected Mattermost handle when Jira Server Name matches", func(t *testing.T) {
		checkNameMatch(t, "")
	})
	t.Run("falls back to Name when AccountID is not connected", func(t *testing.T) {
		checkNameMatch(t, "unmapped-account")
	})

	t.Run("mentions the new assignee in a merged update without changing dedup inputs", func(t *testing.T) {
		parsed, err := ParseWebhook([]byte(`{
            "webhookEvent": "jira:issue_updated",
            "issue_event_type_name": "issue_updated",
            "user": {"displayName":"Bob"},
            "issue": {"id":"10004", "key":"PROJ-4", "fields":{
                "assignee":{"accountId":"acc-alice", "displayName":"Alice Smith"}
            }},
            "changelog":{"items":[
                {"field":"priority", "fromString":"Low", "toString":"High"},
                {"field":"assignee", "fromString":"Bob", "toString":"Alice Smith"}
            ]}
        }`))
		require.NoError(t, err)
		wh := parsed.(*webhook)
		key := channelPostDedupKey("instance-2", wh, "channel-1")

		api := &plugintest.API{}
		fakeDedupKV(api)
		api.On("GetUser", "mm-user-alice").Return(&model.User{Id: "mm-user-alice", Username: "alice"}, nil).Once()
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
			attachments := args.Get(0).(*model.Post).Attachments()
			require.Len(t, attachments, 1)
			fields := attachments[0].Fields
			require.Len(t, fields, 2)
			assert.Equal(t, "**Priority:** ~~Low~~ High", fields[0].Value)
			assert.Equal(t, "**Assignee:** ~~Bob~~ @alice", fields[1].Value)
		}).Return(&model.Post{Id: "post-4"}, nil).Once()
		p := newTestPluginWithAPI(api)
		p.userStore = stubAssigneeUserStore{
			jiraToMM: map[assigneeKey]types.ID{{"instance-2", "acc-alice"}: "mm-user-alice"},
		}

		_, _, err = wh.PostToChannel(p, "instance-2", "channel-1", "bot-user-id", "")
		require.NoError(t, err)
		assert.Equal(t, "**Assignee:** ~~Bob~~ Alice Smith", wh.fields[1].Value)
		assert.Equal(t, key, channelPostDedupKey("instance-2", wh, "channel-1"))
		api.AssertExpectations(t)
	})

	t.Run("keeps Jira display name when assignee is not connected", func(t *testing.T) {
		api := &plugintest.API{}
		fakeDedupKV(api)

		var createdMsg string
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
			createdMsg = args.Get(0).(*model.Post).Message
		}).Return(&model.Post{Id: "post-3"}, nil).Once()

		p := newTestPluginWithAPI(api)
		p.userStore = stubAssigneeUserStore{jiraToMM: map[assigneeKey]types.ID{}}

		wh := &webhook{
			JiraWebhook: &JiraWebhook{
				Issue: jira.Issue{
					ID:  "10003",
					Key: "PROJ-3",
					Fields: &jira.IssueFields{
						Assignee: &jira.User{AccountID: "acc-charlie", DisplayName: "Charlie Brown"},
					},
				},
			},
			eventTypes: NewStringSet(eventUpdatedAssignee),
			headline:   "Alice **assigned** Charlie Brown to story [PROJ-3: Investigate](https://jira.example/browse/PROJ-3)",
		}

		_, _, err := wh.PostToChannel(p, "instance-1", "channel-1", "bot-user-id", "")
		require.NoError(t, err)
		assert.Equal(t, "Alice **assigned** Charlie Brown to story [PROJ-3: Investigate](https://jira.example/browse/PROJ-3)", createdMsg)
		api.AssertExpectations(t)
	})
}
