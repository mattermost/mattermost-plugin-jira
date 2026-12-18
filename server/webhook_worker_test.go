// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest/mock"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

// TestWebhookWorkerDeliveryGuard covers gating subscription delivery into DM/GM channels
// on a member still being connected, and removing the subscription when none is. The
// "webhook-issue-created.json" fixture skips the notification and watcher code paths,
// leaving the guard as the only thing under test.
func TestWebhookWorkerDeliveryGuard(t *testing.T) {
	const (
		botUserID           = "botuser___________________"
		connectedUserID     = "connecteduser______________"
		disconnectedUserID  = "disconnecteduser___________"
		fixtureIssueID      = "10040"
		fixtureWebhookEvent = "event_created"
	)

	newSub := func(id, channelID string) ChannelSubscription {
		return ChannelSubscription{
			ID:        id,
			ChannelID: channelID,
			Filters: SubscriptionFilters{
				Events: NewStringSet(fixtureWebhookEvent),
			},
		}
	}

	loadWebhookData := func(t *testing.T) []byte {
		data, err := getJiraTestData("webhook-issue-created.json")
		require.NoError(t, err)
		return data
	}

	setup := func(t *testing.T, sub ChannelSubscription) (*plugintest.API, *Plugin) {
		api := &plugintest.API{}
		p := &Plugin{}

		p.updateConfig(func(conf *config) {
			conf.Secret = someSecret
			conf.botUserID = botUserID
			conf.HideDecriptionComment = true
			conf.ThreadedJiraCommentSubscriptionDuration = "30"
		})
		p.SetAPI(api)
		p.client = pluginapi.NewClient(api, p.Driver)
		p.instanceStore = p.getMockInstanceStoreKV(1)
		p.userStore = getMockUserStoreKV()

		existing := withExistingChannelSubscriptions([]ChannelSubscription{sub})
		existingBytes, err := json.Marshal(existing)
		require.NoError(t, err)
		api.On("KVGet", testSubKey).Return(existingBytes, nil)
		api.On("KVGet", keyWithInstanceID(testInstance1.GetID(), teamFieldKeysKey)).Return(nil, nil)
		api.On("KVSetWithOptions", mock.MatchedBy(func(key string) bool {
			return strings.HasPrefix(key, "chan_dedup_")
		}), mock.Anything, mock.Anything).Return(true, nil).Maybe()

		return api, p
	}

	t.Run("skips DM delivery and self-heals when no member is connected", func(t *testing.T) {
		channelID := "dmchannelaaaaaaaaaaaaaaaa"
		api, p := setup(t, newSub("sub1______________________", channelID))

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeDirect}, nil)
		api.On("GetChannelMembers", channelID, 0, maxDMGMChannelMembers).Return(model.ChannelMembers{
			{UserId: botUserID},
			{UserId: disconnectedUserID},
		}, nil)
		api.On("LogInfo", mockAnythingOfTypeBatch("string", 5)...).Return()
		api.On("KVSetWithOptions", testSubKey, mock.MatchedBy(func(data []byte) bool {
			var savedSubs Subscriptions
			if err := json.Unmarshal(data, &savedSubs); err != nil {
				return false
			}
			return len(savedSubs.Channel.ByID) == 0
		}), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil)

		ww := webhookWorker{id: 1, p: p}
		err := ww.process(&webhookMessage{InstanceID: testInstance1.GetID(), Data: loadWebhookData(t)})
		require.NoError(t, err)

		api.AssertNotCalled(t, "CreatePost", mock.Anything)
		api.AssertExpectations(t)
	})

	t.Run("delivers to DM when a member is still connected", func(t *testing.T) {
		channelID := "dmchannelbbbbbbbbbbbbbbbb"
		api, p := setup(t, newSub("sub2______________________", channelID))

		p.userStore = mockUserStoreKVWithConnected(types.ID(connectedUserID))

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeDirect}, nil)
		api.On("GetChannelMembers", channelID, 0, maxDMGMChannelMembers).Return(model.ChannelMembers{
			{UserId: botUserID},
			{UserId: connectedUserID},
		}, nil)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "createdpost1"}, nil)
		api.On("KVSetWithOptions", fmt.Sprintf(ticketRootPostIDKey, fixtureIssueID, channelID), mock.Anything, mock.Anything).Return(true, nil)

		ww := webhookWorker{id: 1, p: p}
		err := ww.process(&webhookMessage{InstanceID: testInstance1.GetID(), Data: loadWebhookData(t)})
		require.NoError(t, err)

		api.AssertCalled(t, "CreatePost", mock.AnythingOfType("*model.Post"))
		api.AssertNotCalled(t, "KVSetWithOptions", testSubKey, mock.Anything, mock.Anything)
		api.AssertExpectations(t)
	})

	t.Run("delivers to regular channels without checking connections", func(t *testing.T) {
		channelID := "openchannelaaaaaaaaaaaaaa"
		api, p := setup(t, newSub("sub3______________________", channelID))

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: emptyChannelMemberScanLimit + 1}, nil)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "createdpost2"}, nil)
		api.On("KVSetWithOptions", fmt.Sprintf(ticketRootPostIDKey, fixtureIssueID, channelID), mock.Anything, mock.Anything).Return(true, nil)

		ww := webhookWorker{id: 1, p: p}
		err := ww.process(&webhookMessage{InstanceID: testInstance1.GetID(), Data: loadWebhookData(t)})
		require.NoError(t, err)

		api.AssertCalled(t, "CreatePost", mock.AnythingOfType("*model.Post"))
		api.AssertNotCalled(t, "GetChannelMembers", mock.Anything, mock.Anything, mock.Anything)
		api.AssertExpectations(t)
	})

	t.Run("skips delivery to an emptied channel and posts a closing message", func(t *testing.T) {
		channelID := "openchannelcccccccccccccc"
		sub := newSub("sub6______________________", channelID)
		sub.Name = "Bugs"
		api, p := setup(t, sub)

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: 1}, nil)
		api.On("GetUsersInChannel", channelID, model.ChannelSortByUsername, 0, emptyChannelScanPageSize).
			Return([]*model.User{{Id: "otherbot", IsBot: true}}, nil)
		api.On("LogInfo", mockAnythingOfTypeBatch("string", 5)...).Return()
		api.On("KVSetWithOptions", testSubKey, mock.MatchedBy(func(data []byte) bool {
			var savedSubs Subscriptions
			if err := json.Unmarshal(data, &savedSubs); err != nil {
				return false
			}
			return len(savedSubs.Channel.ByID) == 0
		}), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil)
		api.On("CreatePost", mock.MatchedBy(func(post *model.Post) bool {
			return post.ChannelId == channelID && strings.Contains(post.Message, `* "Bugs"`)
		})).Return(&model.Post{Id: "closingpost"}, nil).Once()

		ww := webhookWorker{id: 1, p: p}
		err := ww.process(&webhookMessage{InstanceID: testInstance1.GetID(), Data: loadWebhookData(t)})
		require.NoError(t, err)

		api.AssertExpectations(t)
		api.AssertNumberOfCalls(t, "CreatePost", 1)
	})

	t.Run("still delivers to a regular channel when the member check fails", func(t *testing.T) {
		channelID := "openchannelddddddddddddddd"
		api, p := setup(t, newSub("sub7______________________", channelID))

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelStats", channelID).Return(nil, &model.AppError{Message: "db unavailable"})
		api.On("LogWarn", mockAnythingOfTypeBatch("string", 7)...).Return()
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "createdpost4"}, nil)
		api.On("KVSetWithOptions", fmt.Sprintf(ticketRootPostIDKey, fixtureIssueID, channelID), mock.Anything, mock.Anything).Return(true, nil)

		ww := webhookWorker{id: 1, p: p}
		err := ww.process(&webhookMessage{InstanceID: testInstance1.GetID(), Data: loadWebhookData(t)})
		require.NoError(t, err)

		api.AssertCalled(t, "CreatePost", mock.AnythingOfType("*model.Post"))
		api.AssertNotCalled(t, "KVSetWithOptions", testSubKey, mock.Anything, mock.Anything)
	})

	t.Run("keeps the subscription when the connection lookup fails", func(t *testing.T) {
		channelID := "dmchannelcccccccccccccccc"
		api, p := setup(t, newSub("sub4______________________", channelID))
		p.userStore = failingConnectionUserStore{UserStore: p.userStore}

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeDirect}, nil)
		api.On("GetChannelMembers", channelID, 0, maxDMGMChannelMembers).Return(model.ChannelMembers{
			{UserId: botUserID},
			{UserId: disconnectedUserID},
		}, nil)
		api.On("LogWarn", mockAnythingOfTypeBatch("string", 7)...).Return()

		ww := webhookWorker{id: 1, p: p}
		err := ww.process(&webhookMessage{InstanceID: testInstance1.GetID(), Data: loadWebhookData(t)})
		require.NoError(t, err)

		api.AssertNotCalled(t, "CreatePost", mock.Anything)
		api.AssertNotCalled(t, "KVSetWithOptions", testSubKey, mock.Anything, mock.Anything)
	})
}

type panicOnceInstanceStore struct {
	InstanceStore
	panicked bool
}

func (s *panicOnceInstanceStore) LoadInstance(id types.ID) (Instance, error) {
	if !s.panicked {
		s.panicked = true
		panic("instance store unavailable")
	}
	return s.InstanceStore.LoadInstance(id)
}

func TestWebhookWorkerContinuesAfterPanic(t *testing.T) {
	const (
		botUserID      = "botuser___________________"
		channelID      = "openchannelbbbbbbbbbbbbbb"
		fixtureIssueID = "10040"
	)
	const recoveredMsg = "Recovered from a panic while processing a webhook"

	webhookData, err := getJiraTestData("webhook-issue-created.json")
	require.NoError(t, err)

	setup := func(t *testing.T) (*plugintest.API, *Plugin) {
		api := &plugintest.API{}
		p := &Plugin{}
		p.updateConfig(func(conf *config) {
			conf.Secret = someSecret
			conf.botUserID = botUserID
			conf.HideDecriptionComment = true
			conf.ThreadedJiraCommentSubscriptionDuration = "30"
		})
		p.SetAPI(api)
		p.client = pluginapi.NewClient(api, p.Driver)
		p.instanceStore = &panicOnceInstanceStore{InstanceStore: p.getMockInstanceStoreKV(1)}
		p.userStore = getMockUserStoreKV()

		sub := ChannelSubscription{
			ID:        "sub5______________________",
			ChannelID: channelID,
			Filters:   SubscriptionFilters{Events: NewStringSet("event_created")},
		}
		existingBytes, err := json.Marshal(withExistingChannelSubscriptions([]ChannelSubscription{sub}))
		require.NoError(t, err)
		api.On("KVGet", testSubKey).Return(existingBytes, nil)
		api.On("KVGet", keyWithInstanceID(testInstance1.GetID(), teamFieldKeysKey)).Return(nil, nil)
		api.On("KVSetWithOptions", mock.MatchedBy(func(key string) bool {
			return strings.HasPrefix(key, "chan_dedup_")
		}), mock.Anything, mock.Anything).Return(true, nil).Maybe()
		api.On("LogError", recoveredMsg, mock.Anything, mock.Anything, mock.Anything, mock.Anything,
			mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return()
		api.On("LogError", mock.Anything).Return()
		return api, p
	}

	t.Run("process returns the recovered panic as an error", func(t *testing.T) {
		api, p := setup(t)

		ww := webhookWorker{id: 1, p: p}
		err := ww.process(&webhookMessage{InstanceID: testInstance1.GetID(), Data: webhookData})
		require.ErrorContains(t, err, "recovered from a panic")
		api.AssertCalled(t, "LogError", recoveredMsg, "workerID", 1, "instanceID", testInstance1.GetID().String(),
			"error", "instance store unavailable", mock.Anything, mock.Anything)
	})

	t.Run("work keeps processing the queue after a panic", func(t *testing.T) {
		api, p := setup(t)
		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: emptyChannelMemberScanLimit + 1}, nil)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "createdpost3"}, nil)
		api.On("KVSetWithOptions", fmt.Sprintf(ticketRootPostIDKey, fixtureIssueID, channelID), mock.Anything, mock.Anything).Return(true, nil)

		queue := make(chan *webhookMessage, 2)
		queue <- &webhookMessage{InstanceID: testInstance1.GetID(), Data: webhookData}
		queue <- &webhookMessage{InstanceID: testInstance1.GetID(), Data: webhookData}
		close(queue)

		require.NotPanics(t, webhookWorker{id: 1, p: p, workQueue: queue}.work)
		// One log from the recovery and one from work() reporting the returned error.
		api.AssertNumberOfCalls(t, "LogError", 2)
		api.AssertCalled(t, "LogError", recoveredMsg, "workerID", 1, "instanceID", testInstance1.GetID().String(),
			"error", "instance store unavailable", mock.Anything, mock.Anything)
		api.AssertNumberOfCalls(t, "CreatePost", 1)
	})
}

type failingConnectionUserStore struct {
	UserStore
}

func (failingConnectionUserStore) LoadConnection(types.ID, types.ID) (*Connection, error) {
	return nil, errors.New("kv store unavailable")
}
