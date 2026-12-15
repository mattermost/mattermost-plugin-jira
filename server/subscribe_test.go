// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest/mock"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

func TestValidateSubscription(t *testing.T) {
	p := &Plugin{}

	p.instanceStore = p.getMockInstanceStoreKV(0)

	api := &plugintest.API{}
	p.SetAPI(api)

	for name, tc := range map[string]struct {
		subscription          *ChannelSubscription
		errorMessage          string
		disableSecurityConfig bool
	}{
		"no event selected": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet(),
					Projects:   NewStringSet("project"),
					IssueTypes: NewStringSet("10001"),
				},
			},
			errorMessage: "please provide at least one event type",
		},
		"no project selected": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet("issue_created"),
					Projects:   NewStringSet(),
					IssueTypes: NewStringSet("10001"),
				},
			},
			errorMessage: "please provide a project identifier",
		},
		"no issue type selected": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet("issue_created"),
					Projects:   NewStringSet("project"),
					IssueTypes: NewStringSet(),
				},
			},
			errorMessage: "please provide at least one issue type",
		},
		"valid subscription": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet("issue_created"),
					Projects:   NewStringSet("project"),
					IssueTypes: NewStringSet("10001"),
				},
			},
			errorMessage: "",
		},
		"valid subscription with security level": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet("issue_created"),
					Projects:   NewStringSet("TEST"),
					IssueTypes: NewStringSet("10001"),
					Fields: []FieldFilter{
						{
							Key:       "security",
							Inclusion: FilterIncludeAll,
							Values:    NewStringSet("10001"),
						},
					},
				},
			},
			errorMessage: "",
		},
		"invalid 'Exclude' of security level": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet("issue_created"),
					Projects:   NewStringSet("TEST"),
					IssueTypes: NewStringSet("10001"),
					Fields: []FieldFilter{
						{
							Key:       "security",
							Inclusion: FilterExcludeAny,
							Values:    NewStringSet("10001"),
						},
					},
				},
			},
			errorMessage: "security level does not allow for an \"Exclude\" clause",
		},
		"security config disabled, valid 'Exclude' of security level": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet("issue_created"),
					Projects:   NewStringSet("TEST"),
					IssueTypes: NewStringSet("10001"),
					Fields: []FieldFilter{
						{
							Key:       "security",
							Inclusion: FilterExcludeAny,
							Values:    NewStringSet("10001"),
						},
					},
				},
			},
			disableSecurityConfig: true,
			errorMessage:          "",
		},
		"invalid access to security level": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet("issue_created"),
					Projects:   NewStringSet("TEST"),
					IssueTypes: NewStringSet("10001"),
					Fields: []FieldFilter{
						{
							Key:       "security",
							Inclusion: FilterIncludeAll,
							Values:    NewStringSet("10002"),
						},
					},
				},
			},
			errorMessage: "invalid access to security level",
		},
		"user does not have read access to the project": {
			subscription: &ChannelSubscription{
				ID:         "id",
				Name:       "name",
				ChannelID:  "channelid",
				InstanceID: "instance_id",
				Filters: SubscriptionFilters{
					Events:     NewStringSet("issue_created"),
					Projects:   NewStringSet(nonExistantProjectKey),
					IssueTypes: NewStringSet("10001"),
				},
			},
			errorMessage: "failed to get project \"FP\": Project FP not found",
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}
			p.SetAPI(api)
			p.client = pluginapi.NewClient(p.API, p.Driver)

			api.On("KVGet", testSubKey).Return(nil, nil)

			p.updateConfig(func(conf *config) {
				conf.SecurityLevelEmptyForJiraSubscriptions = !tc.disableSecurityConfig
			})

			client := testClient{}
			err := p.validateSubscription(testInstance1.InstanceID, tc.subscription, client)

			if tc.errorMessage == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.Equal(t, tc.errorMessage, err.Error())
			}
		})
	}
}

func TestListChannelSubscriptions(t *testing.T) {
	p := &Plugin{}
	p.updateConfig(func(conf *config) {
		conf.Secret = someSecret
	})
	p.client = pluginapi.NewClient(p.API, p.Driver)
	p.instanceStore = p.getMockInstanceStoreKV(0)

	for name, tc := range map[string]struct {
		Subs          *Subscriptions
		RunAssertions func(t *testing.T, actual string)
	}{
		"one subscription": {
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        model.NewId(),
					ChannelID: "channel1",
					Name:      "Sub Name X",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("PROJ"),
					},
					InstanceID: testInstance1.GetID(),
				},
			}),
			RunAssertions: func(t *testing.T, actual string) {
				expected := "The following channels have subscribed to Jira notifications. To modify a subscription, navigate to the channel and type `/jira subscribe edit`\n\n#### Team 1 Display Name\n* **~channel-1-name** (1):\n\t* (1) https://jiraurl1.com\n\t\t* PROJ - Sub Name X"
				assert.Equal(t, expected, actual)
			},
		},
		"zero subscriptions": {
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{}),
			RunAssertions: func(t *testing.T, actual string) {
				expected := "There are currently no channels subcriptions to Jira notifications. To add a subscription, navigate to a channel and type `/jira subscribe edit`\n"
				assert.Equal(t, expected, actual)
			},
		},
		"one subscription in DM channel": {
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        model.NewId(),
					ChannelID: "channel2",
					Name:      "Sub Name X",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("PROJ"),
					},
					InstanceID: testInstance1.GetID(),
				},
			}),
			RunAssertions: func(t *testing.T, actual string) {
				expected := "The following channels have subscribed to Jira notifications. To modify a subscription, navigate to the channel and type `/jira subscribe edit`\n\n#### Group and Direct Messages\n* **channel-2-name-DM** (1):\n\t* (1) https://jiraurl1.com\n\t\t* PROJ - Sub Name X"
				assert.Equal(t, expected, actual)
			},
		},
		"one channel with three subscriptions": {
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        model.NewId(),
					ChannelID: "channel1",
					Name:      "Sub Name X",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("PROJ"),
					},
					InstanceID: testInstance1.GetID(),
				},
				{
					ID:        model.NewId(),
					ChannelID: "channel1",
					Name:      "Sub Name Y",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("EXT"),
					},
					InstanceID: testInstance1.GetID(),
				},
				{
					ID:        model.NewId(),
					ChannelID: "channel1",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("EXT"),
					},
					InstanceID: testInstance1.GetID(),
				},
			}),
			RunAssertions: func(t *testing.T, actual string) {
				numlines := strings.Count(actual, "\n") + 1
				assert.Equal(t, 8, numlines)
				assert.NotContains(t, actual, "\n#### Group and Direct Messages")
				assert.Contains(t, actual, "\n#### Team 1 Display Name")
				assert.Contains(t, actual, `**~channel-1-name** (3):`)
				assert.Contains(t, actual, `* PROJ - Sub Name X`)
				assert.Contains(t, actual, `* EXT - Sub Name Y`)
				assert.Contains(t, actual, `* EXT - (No Name)`)
			},
		},
		"two channels with multiple subscriptions": {
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        model.NewId(),
					ChannelID: "channel1",
					Name:      "Sub Name X",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("PROJ"),
					},
				},
				{
					ID:        model.NewId(),
					ChannelID: "channel1",
					Name:      "Sub Name Y",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("EXT"),
					},
				},
				{
					ID:        model.NewId(),
					ChannelID: "channel2",
					Name:      "Sub Name Z",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("EXT"),
					},
				},
			}),
			RunAssertions: func(t *testing.T, actual string) {
				numlines := strings.Count(actual, "\n") + 1
				assert.Equal(t, 12, numlines)
				assert.Contains(t, actual, "\n#### Group and Direct Messages")
				assert.Contains(t, actual, "\n#### Team 1 Display Name")
				assert.Contains(t, actual, `Group and Direct Messages`)
				assert.Contains(t, actual, `**~channel-1-name** (2):`)
				assert.Contains(t, actual, `* PROJ - Sub Name X`)
				assert.Contains(t, actual, `* EXT - Sub Name Y`)
				assert.Contains(t, actual, `**channel-2-name-DM** (1):`)
				assert.Contains(t, actual, `* EXT - Sub Name Z`)
			},
		},
		"two teams with two channels with multiple subscriptions": {
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "SubID1a",
					ChannelID: "channel1",
					Name:      "Sub Name 1",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("PROJ"),
					},
				},
				{
					ID:        "SubID2",
					ChannelID: "channel2",
					Name:      "Sub Name 2",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("EXT"),
					},
				},
				{
					ID:        "SubID3",
					ChannelID: "channel3",
					Name:      "Sub Name 3",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("EXT"),
					},
				},
				{
					ID:        "SubID4",
					ChannelID: "channel4",
					Name:      "Sub Name 4",
					Filters: SubscriptionFilters{
						Projects: NewStringSet("EXT"),
					},
				},
			}),
			RunAssertions: func(t *testing.T, actual string) {
				// test that team names are ordered and channels per team are also shown
				re := regexp.MustCompile("(?s)(.*)Team 1.*channel-1.*Team 2.*channel-(3|4).*channel-(3|4).*Group and Direct Messages.*channel-2")
				assert.Regexp(t, re, actual)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}

			p.updateConfig(func(conf *config) {
				conf.Secret = someSecret
			})
			p.SetAPI(api)

			subscriptionBytes, err := json.Marshal(tc.Subs)
			assert.Nil(t, err)

			api.On("KVGet", testSubKey).Return(subscriptionBytes, nil)

			channel1 := &model.Channel{
				Id:          "channel1",
				TeamId:      "team1Id",
				Name:        "channel-1-name",
				DisplayName: "Channel 1 Display Name",
			}
			api.On("GetChannel", "channel1").Return(channel1, nil)

			channel2 := &model.Channel{
				Id:          "channel2",
				TeamId:      "",
				Name:        "channel-2-name-DM",
				DisplayName: "Channel 2 Display Name",
			}

			channel3 := &model.Channel{
				Id:          "channel3",
				TeamId:      "team2Id",
				Name:        "channel-3-name",
				DisplayName: "Channel 3 Display Name",
			}

			channel4 := &model.Channel{
				Id:          "channel4",
				TeamId:      "team2Id",
				Name:        "channel-4",
				DisplayName: "Channel 4 Display Name",
			}

			api.On("GetChannel", "channel1").Return(channel1, nil)
			api.On("GetChannel", "channel2").Return(channel2, nil)
			api.On("GetChannel", "channel3").Return(channel3, nil)
			api.On("GetChannel", "channel4").Return(channel4, nil)

			team1 := &model.Team{
				Id:          "team1Id",
				Name:        "team-1-name",
				DisplayName: "Team 1 Display Name",
			}
			api.On("GetTeam", "team1Id").Return(team1, nil)

			team2 := &model.Team{
				Id:          "team2Id",
				Name:        "team-2-name",
				DisplayName: "Team 2 Display Name",
			}
			api.On("GetTeam", "team2Id").Return(team2, nil)

			api.On("KVCompareAndSet", testSubKey, subscriptionBytes, mock.MatchedBy(func(data []byte) bool {
				return true
			})).Return(nil)

			p.client = pluginapi.NewClient(api, p.Driver)
			actual, err := p.listChannelSubscriptions(testInstance1.InstanceID, team1.Id)
			assert.Nil(t, err)
			assert.NotNil(t, actual)

			tc.RunAssertions(t, actual)
		})
	}
}

func TestExecuteSubscribeList(t *testing.T) {
	const userID = "connected_user"
	subscriptionBytes, err := json.Marshal(withExistingChannelSubscriptions([]ChannelSubscription{
		{
			ID:         model.NewId(),
			ChannelID:  "channel1",
			Name:       "Sub In This Channel",
			Filters:    SubscriptionFilters{Projects: NewStringSet("PROJ")},
			InstanceID: testInstance1.GetID(),
		},
		{
			ID:         model.NewId(),
			ChannelID:  "channel2",
			Name:       "Sub In Other Channel",
			Filters:    SubscriptionFilters{Projects: NewStringSet("EXT")},
			InstanceID: testInstance1.GetID(),
		},
	}))
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		userRoles            string
		rolesAllowed         string
		hasChannelPermission bool
		assertMessage        func(t *testing.T, msg string)
	}{
		"system admin sees subscriptions across channels": {
			userRoles: "system_user system_admin",
			assertMessage: func(t *testing.T, msg string) {
				assert.Contains(t, msg, "Sub In This Channel")
				assert.Contains(t, msg, "Sub In Other Channel")
			},
		},
		"channel admin sees only the current channel's subscriptions": {
			userRoles:            "system_user",
			rolesAllowed:         "channel_admin",
			hasChannelPermission: true,
			assertMessage: func(t *testing.T, msg string) {
				assert.Equal(t, "This channel has subscribed to the following Jira notifications. To modify a subscription, type `/jira subscribe edit`\n"+
					"* (1) https://jiraurl1.com\n\t* PROJ - Sub In This Channel", msg)
			},
		},
		"non channel admin is told the configured role is required": {
			userRoles:    "system_user",
			rolesAllowed: "channel_admin",
			assertMessage: func(t *testing.T, msg string) {
				assert.Equal(t, "You don't have permission to manage subscriptions in this channel (is not channel admin).", msg)
			},
		},
		"non system admin is refused when only system admins are allowed": {
			userRoles: "system_user",
			assertMessage: func(t *testing.T, msg string) {
				assert.Equal(t, "You don't have permission to manage subscriptions in this channel (is not system admin).", msg)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}
			api.On("GetUser", userID).Return(&model.User{Id: userID, Roles: tc.userRoles}, nil)
			api.On("KVGet", testSubKey).Return(subscriptionBytes, nil)
			api.On("GetChannel", "channel1").Return(&model.Channel{Id: "channel1", TeamId: "team1Id", Name: "channel-1-name", Type: model.ChannelTypeOpen}, nil)
			api.On("GetChannel", "channel2").Return(&model.Channel{Id: "channel2", TeamId: "team1Id", Name: "channel-2-name", Type: model.ChannelTypeOpen}, nil)
			api.On("GetTeam", "team1Id").Return(&model.Team{Id: "team1Id", DisplayName: "Team 1 Display Name"}, nil)
			api.On("HasPermissionTo", userID, model.PermissionManageSystem).Return(false)
			api.On("HasPermissionToChannel", userID, "channel1", model.PermissionManagePublicChannelProperties).Return(tc.hasChannelPermission)

			var msg string
			api.On("SendEphemeralPost", userID, mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
				msg = args.Get(1).(*model.Post).Message
			}).Return(&model.Post{}).Once()

			p := &Plugin{}
			p.SetAPI(api)
			p.client = pluginapi.NewClient(api, p.Driver)
			p.updateConfig(func(conf *config) {
				conf.RolesAllowedToEditJiraSubscriptions = tc.rolesAllowed
			})
			p.instanceStore = p.getMockInstanceStoreKV(1)
			p.userStore = getMockUserStoreKV()

			executeSubscribeList(p, nil, &model.CommandArgs{UserId: userID, ChannelId: "channel1", TeamId: "team1Id"})

			tc.assertMessage(t, msg)
		})
	}
}

func TestGetChannelsSubscribed(t *testing.T) {
	p := &Plugin{}
	p.updateConfig(func(conf *config) {
		conf.Secret = someSecret
	})
	p.instanceStore = p.getMockInstanceStoreKV(0)

	for name, tc := range map[string]struct {
		WebhookTestData       string
		Subs                  *Subscriptions
		ChannelSubscriptions  []ChannelSubscription
		disableSecurityConfig bool
	}{
		"no filters selected": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet(),
						Projects:   NewStringSet(),
						IssueTypes: NewStringSet(),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"fields match": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"project does not match": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("NOPE"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"no project selected": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet(),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet(),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"multiple projects selected": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES", "OTHER"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES", "OTHER"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"issue type does not match": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10002"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"no issue type selected": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet(),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet(),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"event type does not match": {
			WebhookTestData: "webhook-issue-deleted.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_summary"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"updated all selected": {
			WebhookTestData: "webhook-issue-updated-labels.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"updated all selected, wrong incoming event": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"CLOUD - components selected": {
			WebhookTestData: "webhook-issue-updated-components.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{{
							Key:       "components",
							Values:    NewStringSet("10000"),
							Inclusion: "include_any",
						}},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{{
							Key:       "components",
							Values:    NewStringSet("10000"),
							Inclusion: "include_any",
						}},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"CLOUD - custom field selected": {
			WebhookTestData: "webhook-cloud-issue-updated-custom-field.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_customfield_10072"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_customfield_10072"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"SERVER - custom field selected": {
			WebhookTestData: "webhook-server-updated-custom-field.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_numfield"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_numfield"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"CLOUD - custom field selected, wrong field": {
			WebhookTestData: "webhook-cloud-issue-updated-custom-field.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_customfield_10002"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"SERVER - custom field selected, wrong field": {
			WebhookTestData: "webhook-server-updated-custom-field.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{

				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_numfield2"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"custom field selected is the second of two custom fields in webhook": {
			WebhookTestData: "webhook-issue-updated-multiple-custom-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_customfield_10002"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_customfield_10002"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"updated all selected, custom field": {
			WebhookTestData: "webhook-cloud-issue-updated-custom-field.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"multiple subscriptions, both acceptable": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId1",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
				{
					ID:        "8hduqxgiwiyi5fw3q4d6q56uho",
					ChannelID: "sampleChannelId2",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId1",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
				{
					ID:        "8hduqxgiwiyi5fw3q4d6q56uho",
					ChannelID: "sampleChannelId2",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"multiple subscriptions, one acceptable": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId1",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
				{
					ID:        "8hduqxgiwiyi5fw3q4d6q56uho",
					ChannelID: "sampleChannelId2",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_deleted"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId1",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
					InstanceID: "https://jiraurl1.com",
				}},
		},
		"multiple subscriptions, neither acceptable": {
			WebhookTestData: "webhook-issue-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId1",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_deleted"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
				{
					ID:        "8hduqxgiwiyi5fw3q4d6q56uho",
					ChannelID: "sampleChannelId2",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_deleted"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"status field filter configured, matches": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "status", Values: NewStringSet("10004"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "status", Values: NewStringSet("10004"), Inclusion: FilterIncludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"status field filter configured, does not match": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "status", Values: NewStringSet("10005"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"status field filter configured to include all values, all are present": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10068", Values: NewStringSet("10033", "10034"), Inclusion: FilterIncludeAll},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10068", Values: NewStringSet("10033", "10034"), Inclusion: FilterIncludeAll},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"field filter configured to include all values, one is missing": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10068", Values: NewStringSet("10033", "10035"), Inclusion: FilterIncludeAll},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"field filter configured to exclude, field is present": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "status", Values: NewStringSet("10004"), Inclusion: FilterExcludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"status field filter configured to exclude, field is not present": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "status", Values: NewStringSet("10005"), Inclusion: FilterExcludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "status", Values: NewStringSet("10005"), Inclusion: FilterExcludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"filter configured to empty, field is not present": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10060", Values: NewStringSet(), Inclusion: FilterEmpty},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10060", Values: NewStringSet(), Inclusion: FilterEmpty},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"filter configured to empty, field is present": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "status", Values: NewStringSet(), Inclusion: FilterEmpty},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"custom multi-select field filter configured, matches": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10068", Values: NewStringSet("10033"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10068", Values: NewStringSet("10033"), Inclusion: FilterIncludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"custom multi-select field filter configured, does not match": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10068", Values: NewStringSet("10001"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"custom single-select field filter configured, matches": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10076", Values: NewStringSet("10039"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10076", Values: NewStringSet("10039"), Inclusion: FilterIncludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"custom single-select field filter configured, does not match": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10076", Values: NewStringSet("10001"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"custom string field filter configured, matches": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10078", Values: NewStringSet("some value"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10078", Values: NewStringSet("some value"), Inclusion: FilterIncludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"custom string field filter configured, does not match": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10078", Values: NewStringSet("wrong value"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"custom string array field filter configured, matches": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10071", Values: NewStringSet("value1"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10071", Values: NewStringSet("value1"), Inclusion: FilterIncludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"two filters, custom string array field filter with multiple values configured, one matches": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10071", Values: NewStringSet("value1", "value3"), Inclusion: FilterIncludeAny},
							{Key: "customfield_10071", Values: NewStringSet("value4"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"custom string array field filter with multiple values configured, one matches": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10071", Values: NewStringSet("value1", "value3"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10071", Values: NewStringSet("value1", "value3"), Inclusion: FilterIncludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"custom string array field filter configured, does not match": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10071", Values: NewStringSet("wrong value"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"fixVersions filter configured, matches": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "fixVersions", Values: NewStringSet("10000"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "fixVersions", Values: NewStringSet("10000"), Inclusion: FilterIncludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"priority filter configured, matches": {
			WebhookTestData: "webhook-server-issue-updated-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("HEY"),
						IssueTypes: NewStringSet("10001"),
						Fields: []FieldFilter{
							{Key: "Priority", Values: NewStringSet("1"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("HEY"),
						IssueTypes: NewStringSet("10001"),
						Fields: []FieldFilter{
							{Key: "Priority", Values: NewStringSet("1"), Inclusion: FilterIncludeAny},
						},
					},
					InstanceID: "https://jiraurl1.com",
				},
			},
		},
		"custom string field filter configured, field is not present in issue metadata": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "labels2", Values: NewStringSet("some value"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"custom string field filter configured, field is null in issue metadata": {
			WebhookTestData: "webhook-cloud-issue-created-many-fields.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields: []FieldFilter{
							{Key: "customfield_10026", Values: NewStringSet("some value"), Inclusion: FilterIncludeAny},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"subscribed any issue update, comment added, matches": {
			WebhookTestData: "webhook-cloud-comment-created.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
						Fields:     []FieldFilter{},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{{ChannelID: "sampleChannelId"}},
		},
		"subscribed any issue update, comment updated, matches": {
			WebhookTestData: "webhook-cloud-comment-updated.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
						Fields:     []FieldFilter{},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{{ChannelID: "sampleChannelId"}},
		},
		"subscribed any issue update, comment deleted, matches": {
			WebhookTestData: "webhook-cloud-comment-deleted.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_updated_any"),
						Projects:   NewStringSet("KT"),
						IssueTypes: NewStringSet("10002"),
						Fields:     []FieldFilter{},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{{ChannelID: "sampleChannelId"}},
		},
		"no security level provided in subscription, but security level is present in issue": {
			WebhookTestData: "webhook-issue-created-with-security-level.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
						Fields:     []FieldFilter{},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"security config disabled, no security level provided in subscription, but security level is present in issue": {
			WebhookTestData: "webhook-issue-created-with-security-level.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
						Fields:     []FieldFilter{},
					},
				},
			}),
			ChannelSubscriptions:  []ChannelSubscription{{ChannelID: "sampleChannelId"}},
			disableSecurityConfig: true,
		},
		"security level provided in subscription, but different security level is present in issue": {
			WebhookTestData: "webhook-issue-created-with-security-level.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
						Fields: []FieldFilter{
							{
								Key:       "security",
								Inclusion: FilterIncludeAll,
								Values:    NewStringSet("10002"),
							},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{},
		},
		"security level provided in subscription, and same security level is present in issue": {
			WebhookTestData: "webhook-issue-created-with-security-level.json",
			Subs: withExistingChannelSubscriptions([]ChannelSubscription{
				{
					ID:        "rg86cd65efdjdjezgisgxaitzh",
					ChannelID: "sampleChannelId",
					Filters: SubscriptionFilters{
						Events:     NewStringSet("event_created"),
						Projects:   NewStringSet("TES"),
						IssueTypes: NewStringSet("10001"),
						Fields: []FieldFilter{
							{
								Key:       "security",
								Inclusion: FilterIncludeAll,
								Values:    NewStringSet("10001"),
							},
						},
					},
				},
			}),
			ChannelSubscriptions: []ChannelSubscription{{ChannelID: "sampleChannelId"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}

			p.updateConfig(func(conf *config) {
				conf.Secret = someSecret
				conf.SecurityLevelEmptyForJiraSubscriptions = !tc.disableSecurityConfig
			})
			p.SetAPI(api)

			subscriptionBytes, err := json.Marshal(tc.Subs)
			assert.Nil(t, err)

			api.On("KVGet", testSubKey).Return(subscriptionBytes, nil)
			api.On("KVGet", mock.AnythingOfType("string")).Return(nil, (*model.AppError)(nil))

			api.On("KVCompareAndSet", testSubKey, subscriptionBytes, mock.MatchedBy(func(data []byte) bool {
				return true
			})).Return(nil)

			p.client = pluginapi.NewClient(api, p.Driver)

			data, err := getJiraTestData(tc.WebhookTestData)
			assert.Nil(t, err)

			r := bytes.NewReader(data)
			bb, err := io.ReadAll(r)
			require.Nil(t, err)

			wh, err := ParseWebhook(bb)
			assert.Nil(t, err)

			actual, err := p.getChannelsSubscribed(wh.(*webhook), testInstance1.InstanceID)
			assert.Nil(t, err)
			assert.Equal(t, len(tc.ChannelSubscriptions), len(actual))
			actualChannelIDs := NewStringSet()
			for _, channelID := range actual {
				actualChannelIDs.Add(channelID.ChannelID)
			}

			channelIDs := NewStringSet()
			for _, channelID := range tc.ChannelSubscriptions {
				channelIDs.Add(channelID.ChannelID)
			}
			assert.EqualValues(t, actualChannelIDs, channelIDs)
		})
	}
}

func TestChannelHasConnectedMember(t *testing.T) {
	botUserID := "botuser___________________"
	connectedUserID := types.ID("connecteduser______________")
	disconnectedUserID := types.ID("disconnecteduser___________")
	emptyConnectionUserID := types.ID("emptyconnuser______________")

	for name, tc := range map[string]struct {
		channel            *model.Channel
		members            model.ChannelMembers
		expectHasConnected bool
	}{
		"non-DM/GM channels are always allowed without checking membership": {
			channel:            &model.Channel{Id: "openchannel", Type: model.ChannelTypeOpen},
			expectHasConnected: true,
		},
		"DM with a connected member": {
			channel: &model.Channel{Id: "dmchannel", Type: model.ChannelTypeDirect},
			members: model.ChannelMembers{
				{UserId: botUserID},
				{UserId: connectedUserID.String()},
			},
			expectHasConnected: true,
		},
		"DM with no connected member": {
			channel: &model.Channel{Id: "dmchannel", Type: model.ChannelTypeDirect},
			members: model.ChannelMembers{
				{UserId: botUserID},
				{UserId: disconnectedUserID.String()},
			},
			expectHasConnected: false,
		},
		"GM with one connected member out of three": {
			channel: &model.Channel{Id: "gmchannel", Type: model.ChannelTypeGroup},
			members: model.ChannelMembers{
				{UserId: botUserID},
				{UserId: disconnectedUserID.String()},
				{UserId: connectedUserID.String()},
			},
			expectHasConnected: true,
		},
		"GM with no connected members": {
			channel: &model.Channel{Id: "gmchannel", Type: model.ChannelTypeGroup},
			members: model.ChannelMembers{
				{UserId: botUserID},
				{UserId: disconnectedUserID.String()},
			},
			expectHasConnected: false,
		},
		// The KV store reads a missing connection back as an empty one rather than an error.
		"DM whose member has an empty stored connection": {
			channel: &model.Channel{Id: "dmchannel", Type: model.ChannelTypeDirect},
			members: model.ChannelMembers{
				{UserId: botUserID},
				{UserId: emptyConnectionUserID.String()},
			},
			expectHasConnected: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}
			p := Plugin{}

			p.updateConfig(func(conf *config) {
				conf.Secret = someSecret
				conf.botUserID = botUserID
			})
			p.SetAPI(api)
			p.client = pluginapi.NewClient(api, p.Driver)

			userStore := mockUserStoreKVWithConnected(connectedUserID)
			userStore.connections[emptyConnectionUserID] = &Connection{}
			p.userStore = userStore

			if isDirectOrGroupChannel(tc.channel) {
				api.On("GetChannelMembers", tc.channel.Id, 0, maxDMGMChannelMembers).Return(tc.members, nil)
			}

			hasConnected, err := p.channelHasConnectedMember(testInstance1.GetID(), tc.channel)
			require.NoError(t, err)
			assert.Equal(t, tc.expectHasConnected, hasConnected)
		})
	}
}

func TestRemoveSubscriptionsForChannelIndexDrift(t *testing.T) {
	dmChannelID := "dmchannelaaaaaaaaaaaaaaaa"

	api := &plugintest.API{}
	p := Plugin{}

	p.updateConfig(func(conf *config) {
		conf.Secret = someSecret
	})
	p.SetAPI(api)
	p.client = pluginapi.NewClient(api, p.Driver)
	p.instanceStore = p.getMockInstanceStoreKV(1)

	// Simulate index drift: the subscription is present in ByID but missing
	// from IDByChannelID, which removeSubscriptionsForChannel must not rely on.
	existing := NewSubscriptions()
	existing.Channel.ByID["sub1______________________"] = ChannelSubscription{
		ID:         "sub1______________________",
		ChannelID:  dmChannelID,
		InstanceID: testInstance1.GetID(),
		Filters: SubscriptionFilters{
			Events:     NewStringSet("jira:issue_created"),
			Projects:   NewStringSet("myproject"),
			IssueTypes: NewStringSet("10001"),
		},
	}
	require.Equal(t, 0, existing.Channel.IDByChannelID[dmChannelID].Len())

	existingBytes, err := json.Marshal(existing)
	require.NoError(t, err)

	api.On("KVGet", testSubKey).Return(existingBytes, nil)
	api.On("KVSetWithOptions", testSubKey, mock.MatchedBy(func(data []byte) bool {
		var savedSubs Subscriptions
		if unmarshalErr := json.Unmarshal(data, &savedSubs); unmarshalErr != nil {
			return false
		}
		return len(savedSubs.Channel.ByID) == 0
	}), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil)

	removed, err := p.removeSubscriptionsForChannel(testInstance1.GetID(), dmChannelID)
	assert.NoError(t, err)
	assert.Len(t, removed, 1)
	api.AssertExpectations(t)
}

func TestRemoveSubscriptionsForChannel(t *testing.T) {
	dmChannelID := "dmchannelaaaaaaaaaaaaaaaa"
	otherChannelID := "otherchannelbbbbbbbbbbbbbb"

	for name, tc := range map[string]struct {
		existingSubs          []ChannelSubscription
		expectedRemainingByID map[string]bool
	}{
		"no subscriptions to remove": {
			existingSubs:          []ChannelSubscription{},
			expectedRemainingByID: nil,
		},
		"remove single DM subscription": {
			existingSubs: []ChannelSubscription{
				{
					ID:        "sub1______________________",
					ChannelID: dmChannelID,
					Filters: SubscriptionFilters{
						Events:     NewStringSet("jira:issue_created"),
						Projects:   NewStringSet("myproject"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			},
			expectedRemainingByID: map[string]bool{},
		},
		"remove DM subscription but keep other channel subscriptions": {
			existingSubs: []ChannelSubscription{
				{
					ID:        "sub1______________________",
					ChannelID: dmChannelID,
					Filters: SubscriptionFilters{
						Events:     NewStringSet("jira:issue_created"),
						Projects:   NewStringSet("myproject"),
						IssueTypes: NewStringSet("10001"),
					},
				},
				{
					ID:        "sub2______________________",
					ChannelID: otherChannelID,
					Filters: SubscriptionFilters{
						Events:     NewStringSet("jira:issue_created"),
						Projects:   NewStringSet("myproject"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			},
			expectedRemainingByID: map[string]bool{
				"sub2______________________": true,
			},
		},
		"remove multiple DM subscriptions": {
			existingSubs: []ChannelSubscription{
				{
					ID:        "sub1______________________",
					ChannelID: dmChannelID,
					Filters: SubscriptionFilters{
						Events:     NewStringSet("jira:issue_created"),
						Projects:   NewStringSet("myproject"),
						IssueTypes: NewStringSet("10001"),
					},
				},
				{
					ID:        "sub2______________________",
					ChannelID: dmChannelID,
					Filters: SubscriptionFilters{
						Events:     NewStringSet("jira:issue_updated"),
						Projects:   NewStringSet("otherproject"),
						IssueTypes: NewStringSet("10002"),
					},
				},
				{
					ID:        "sub3______________________",
					ChannelID: otherChannelID,
					Filters: SubscriptionFilters{
						Events:     NewStringSet("jira:issue_created"),
						Projects:   NewStringSet("myproject"),
						IssueTypes: NewStringSet("10001"),
					},
				},
			},
			expectedRemainingByID: map[string]bool{
				"sub3______________________": true,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}
			p := Plugin{}

			p.updateConfig(func(conf *config) {
				conf.Secret = someSecret
			})
			p.SetAPI(api)
			p.client = pluginapi.NewClient(api, p.Driver)
			p.instanceStore = p.getMockInstanceStoreKV(1)

			existing := withExistingChannelSubscriptions(tc.existingSubs)
			existingBytes, err := json.Marshal(existing)
			require.NoError(t, err)

			api.On("KVGet", testSubKey).Return(existingBytes, nil)

			if tc.expectedRemainingByID != nil {
				api.On("KVSetWithOptions", testSubKey, mock.MatchedBy(func(data []byte) bool {
					var savedSubs Subscriptions
					unmarshalErr := json.Unmarshal(data, &savedSubs)
					if unmarshalErr != nil {
						return false
					}

					for id := range savedSubs.Channel.ByID {
						if !tc.expectedRemainingByID[id] {
							return false
						}
					}
					return len(savedSubs.Channel.ByID) == len(tc.expectedRemainingByID)
				}), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil)
			}

			removed, err := p.removeSubscriptionsForChannel(testInstance1.GetID(), dmChannelID)
			assert.NoError(t, err)
			assert.Len(t, removed, len(tc.existingSubs)-len(tc.expectedRemainingByID))
		})
	}
}

func TestChannelHasActiveHumanMember(t *testing.T) {
	const channelID = "openchannelaaaaaaaaaaaaaa"

	deactivatedPage := func() []*model.User {
		users := make([]*model.User, emptyChannelScanPageSize)
		for i := range users {
			users[i] = &model.User{Id: "inactive" + strconv.Itoa(i), DeleteAt: 1}
		}
		return users
	}

	for name, tc := range map[string]struct {
		memberCount      int64
		memberCountAfter *int64
		pages            [][]*model.User
		expected         bool
	}{
		"member joins during the scan": {
			memberCount:      1,
			memberCountAfter: model.NewPointer(int64(2)),
			pages:            [][]*model.User{{{Id: "bot1", IsBot: true}}},
			expected:         true,
		},
		"human skipped by a page shift": {
			memberCount: 2,
			pages:       [][]*model.User{deactivatedPage(), {{Id: "bot1", IsBot: true}}},
			expected:    true,
		},
		"bot seen twice across a page shift is counted once": {
			memberCount: 2,
			pages: [][]*model.User{
				append(deactivatedPage()[:emptyChannelScanPageSize-1], &model.User{Id: "bot1", IsBot: true}),
				{{Id: "bot1", IsBot: true}},
			},
			expected: true,
		},
		"no members": {
			memberCount: 0,
			expected:    false,
		},
		"only bots": {
			memberCount: 2,
			pages:       [][]*model.User{{{Id: "bot1", IsBot: true}, {Id: "bot2", IsBot: true}}},
			expected:    false,
		},
		"bot and deactivated user": {
			memberCount: 1,
			pages:       [][]*model.User{{{Id: "bot1", IsBot: true}, {Id: "user1", DeleteAt: 1}}},
			expected:    false,
		},
		"bot and active user": {
			memberCount: 2,
			pages:       [][]*model.User{{{Id: "bot1", IsBot: true}, {Id: "user1"}}},
			expected:    true,
		},
		"active user after a full page of deactivated users": {
			memberCount: 1,
			pages:       [][]*model.User{deactivatedPage(), {{Id: "zoe"}}},
			expected:    true,
		},
		"assumes occupied when the scan limit is reached": {
			memberCount: 1,
			pages: func() [][]*model.User {
				pages := make([][]*model.User, emptyChannelMaxScanPages)
				for i := range pages {
					pages[i] = deactivatedPage()
				}
				return pages
			}(),
			expected: true,
		},
		"large channel skips the member scan": {
			memberCount: emptyChannelMemberScanLimit + 1,
			expected:    true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}
			p := Plugin{}
			p.SetAPI(api)
			p.client = pluginapi.NewClient(api, p.Driver)

			api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: tc.memberCount}, nil).Once()
			memberCountAfter := tc.memberCount
			if tc.memberCountAfter != nil {
				memberCountAfter = *tc.memberCountAfter
			}
			api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: memberCountAfter}, nil).Maybe()
			for page, users := range tc.pages {
				api.On("GetUsersInChannel", channelID, model.ChannelSortByUsername, page, emptyChannelScanPageSize).Return(users, nil)
			}

			hasMember, err := p.channelHasActiveHumanMember(channelID)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, hasMember)
			api.AssertNumberOfCalls(t, "GetUsersInChannel", len(tc.pages))
		})
	}
}

func TestCleanupSubscriptionsInEmptiedChannel(t *testing.T) {
	const (
		botUserID      = "botuser___________________"
		channelID      = "openchannelaaaaaaaaaaaaaa"
		otherChannelID = "otherchannelbbbbbbbbbbbbbb"
	)

	newSub := func(id, name, channelID string) ChannelSubscription {
		return ChannelSubscription{
			ID:        id,
			Name:      name,
			ChannelID: channelID,
			Filters:   SubscriptionFilters{Events: NewStringSet("jira:issue_created")},
		}
	}

	setup := func(t *testing.T, subs []ChannelSubscription) (*plugintest.API, *Plugin) {
		api := &plugintest.API{}
		p := &Plugin{}
		p.updateConfig(func(conf *config) {
			conf.Secret = someSecret
			conf.botUserID = botUserID
		})
		p.SetAPI(api)
		p.client = pluginapi.NewClient(api, p.Driver)
		p.instanceStore = p.getMockInstanceStoreKV(1)

		existingBytes, err := json.Marshal(withExistingChannelSubscriptions(subs))
		require.NoError(t, err)
		api.On("KVGet", testSubKey).Return(existingBytes, nil)
		return api, p
	}

	t.Run("removes subscriptions and posts a closing message when the last member leaves", func(t *testing.T) {
		api, p := setup(t, []ChannelSubscription{
			newSub("sub1______________________", "Bugs", channelID),
			newSub("sub2______________________", "Tasks", channelID),
			newSub("sub3______________________", "Other", otherChannelID),
		})

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: 0}, nil)
		api.On("KVSetWithOptions", testSubKey, mock.MatchedBy(func(data []byte) bool {
			var savedSubs Subscriptions
			if unmarshalErr := json.Unmarshal(data, &savedSubs); unmarshalErr != nil {
				return false
			}
			_, hasOther := savedSubs.Channel.ByID["sub3______________________"]
			return hasOther && len(savedSubs.Channel.ByID) == 1
		}), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil)
		api.On("CreatePost", mock.MatchedBy(func(post *model.Post) bool {
			return post.ChannelId == channelID &&
				post.UserId == botUserID &&
				strings.Contains(post.Message, `* "Bugs"`) &&
				strings.Contains(post.Message, `* "Tasks"`) &&
				!strings.Contains(post.Message, "Other")
		})).Return(&model.Post{Id: "closingpost"}, nil)

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		api.AssertExpectations(t)
	})

	emptyChannel := func(api *plugintest.API) {
		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: 0}, nil)
		api.On("KVSetWithOptions", testSubKey, mock.Anything, mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil)
	}

	t.Run("lists subscription names in the closing message without escaping them", func(t *testing.T) {
		api, p := setup(t, []ChannelSubscription{newSub("sub1______________________", `Ops "night" watch`, channelID)})
		emptyChannel(api)

		var message string
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
			message = args.Get(0).(*model.Post).Message
		}).Return(&model.Post{Id: "closingpost"}, nil)

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		assert.Contains(t, message, `* "Ops "night" watch"`)
		assert.NotContains(t, message, `\"`)
	})

	noRetryDelay := func(t *testing.T) {
		previous := closingPostRetryDelay
		closingPostRetryDelay = 0
		t.Cleanup(func() { closingPostRetryDelay = previous })
	}

	t.Run("retries a failed closing post", func(t *testing.T) {
		noRetryDelay(t)
		api, p := setup(t, []ChannelSubscription{newSub("sub1______________________", "Bugs", channelID)})
		emptyChannel(api)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(nil, &model.AppError{Message: "post failed"}).Once()
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "closingpost"}, nil).Once()

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		api.AssertNumberOfCalls(t, "CreatePost", 2)
		api.AssertNotCalled(t, "LogWarn", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("logs a closing post that keeps failing separately from a failed removal", func(t *testing.T) {
		noRetryDelay(t)
		api, p := setup(t, []ChannelSubscription{newSub("sub1______________________", "Bugs", channelID)})
		emptyChannel(api)
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(nil, &model.AppError{Message: "post failed"})
		api.On("LogWarn", "Removed subscriptions from empty channel but failed to post the closing message",
			mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return()

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		api.AssertNumberOfCalls(t, "CreatePost", closingPostAttempts)
		api.AssertExpectations(t)
		api.AssertNotCalled(t, "LogWarn", "Failed to remove subscriptions from empty channel",
			mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("keeps subscriptions when a member joins and subscribes during the removal", func(t *testing.T) {
		api, p := setup(t, []ChannelSubscription{newSub("sub1______________________", "Bugs", channelID)})
		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: 0}, nil).Twice()
		api.On("KVSetWithOptions", testSubKey, mock.Anything, mock.AnythingOfType("model.PluginKVSetOptions")).Return(false, nil).Once()
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: 1}, nil)
		api.On("GetUsersInChannel", channelID, model.ChannelSortByUsername, 0, emptyChannelScanPageSize).
			Return([]*model.User{{Id: "joineduser"}}, nil)

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		api.AssertNumberOfCalls(t, "KVSetWithOptions", 1)
		api.AssertNotCalled(t, "CreatePost", mock.Anything)
	})

	t.Run("keeps the next instance's subscriptions when a member joins during the first instance's cleanup", func(t *testing.T) {
		api, p := setup(t, []ChannelSubscription{newSub("sub1______________________", "Bugs", channelID)})
		p.instanceStore = p.getMockInstanceStoreKV(2)
		secondBytes, err := json.Marshal(withExistingChannelSubscriptions([]ChannelSubscription{newSub("sub2______________________", "Tasks", channelID)}))
		require.NoError(t, err)
		api.On("KVGet", keyWithInstanceID(mockInstance2URL, JiraSubscriptionsKey)).Return(secondBytes, nil)

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: 0}, nil).Twice()
		api.On("KVSetWithOptions", mock.Anything, mock.Anything, mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Once()
		api.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{Id: "closingpost"}, nil).Once()
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: 1}, nil)
		api.On("GetUsersInChannel", channelID, model.ChannelSortByUsername, 0, emptyChannelScanPageSize).
			Return([]*model.User{{Id: "joineduser"}}, nil)

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		api.AssertNumberOfCalls(t, "KVSetWithOptions", 1)
		api.AssertNumberOfCalls(t, "CreatePost", 1)
	})

	t.Run("keeps subscriptions while a human member remains", func(t *testing.T) {
		api, p := setup(t, []ChannelSubscription{newSub("sub1______________________", "Bugs", channelID)})

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypePrivate}, nil)
		api.On("GetChannelStats", channelID).Return(&model.ChannelStats{ChannelId: channelID, MemberCount: 1}, nil)
		api.On("GetUsersInChannel", channelID, model.ChannelSortByUsername, 0, emptyChannelScanPageSize).
			Return([]*model.User{{Id: "user1"}}, nil)

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		api.AssertNotCalled(t, "KVSetWithOptions", mock.Anything, mock.Anything, mock.Anything)
		api.AssertNotCalled(t, "CreatePost", mock.Anything)
	})

	t.Run("does nothing for channels without subscriptions", func(t *testing.T) {
		api, p := setup(t, []ChannelSubscription{newSub("sub1______________________", "Bugs", otherChannelID)})

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		api.AssertNotCalled(t, "GetChannel", mock.Anything)
		api.AssertNotCalled(t, "GetChannelStats", mock.Anything)
	})

	t.Run("leaves DM/GM channels to the connection-based cleanup", func(t *testing.T) {
		api, p := setup(t, []ChannelSubscription{newSub("sub1______________________", "Bugs", channelID)})

		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeGroup}, nil)

		p.cleanupSubscriptionsInEmptiedChannel(channelID)

		api.AssertNotCalled(t, "GetChannelStats", mock.Anything)
		api.AssertNotCalled(t, "KVSetWithOptions", mock.Anything, mock.Anything, mock.Anything)
	})
}

func TestCleanupDMSubscriptionsOnDisconnect(t *testing.T) {
	botUserID := "botuser___________________"
	mattermostUserID := "mmuser____________________"
	otherMemberID := "othermember________________"
	dmChannelID := "dmchannelaaaaaaaaaaaaaaaa"
	gmChannelID := "gmchannelbbbbbbbbbbbbbbbb"
	otherChannelID := "otherchannelbbbbbbbbbbbbbb"

	newSub := func(id, channelID string) ChannelSubscription {
		return ChannelSubscription{
			ID:        id,
			ChannelID: channelID,
			Filters: SubscriptionFilters{
				Events:     NewStringSet("jira:issue_created"),
				Projects:   NewStringSet("myproject"),
				IssueTypes: NewStringSet("10001"),
			},
		}
	}

	setup := func() (*plugintest.API, *Plugin) {
		api := &plugintest.API{}
		p := &Plugin{}

		p.updateConfig(func(conf *config) {
			conf.Secret = someSecret
			conf.botUserID = botUserID
		})
		p.SetAPI(api)
		p.client = pluginapi.NewClient(api, p.Driver)
		p.instanceStore = p.getMockInstanceStoreKV(1)
		p.userStore = getMockUserStoreKV()
		api.On("LogWarn", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
		return api, p
	}

	t.Run("removes DM subscription and leaves unrelated channel subscription alone", func(t *testing.T) {
		api, p := setup()

		existing := withExistingChannelSubscriptions([]ChannelSubscription{
			newSub("sub1______________________", dmChannelID),
			newSub("sub2______________________", otherChannelID),
		})
		existingBytes, err := json.Marshal(existing)
		require.NoError(t, err)
		api.On("KVGet", testSubKey).Return(existingBytes, nil)

		api.On("GetChannel", dmChannelID).Return(&model.Channel{Id: dmChannelID, Type: model.ChannelTypeDirect}, nil)
		api.On("GetChannel", otherChannelID).Return(&model.Channel{Id: otherChannelID, Type: model.ChannelTypeOpen}, nil)
		api.On("GetChannelMember", dmChannelID, mattermostUserID).Return(&model.ChannelMember{ChannelId: dmChannelID, UserId: mattermostUserID}, nil)
		api.On("GetChannelMembers", dmChannelID, 0, maxDMGMChannelMembers).Return(model.ChannelMembers{
			{UserId: botUserID},
			{UserId: mattermostUserID},
		}, nil)

		api.On("KVSetWithOptions", testSubKey, mock.MatchedBy(func(data []byte) bool {
			var savedSubs Subscriptions
			if unmarshalErr := json.Unmarshal(data, &savedSubs); unmarshalErr != nil {
				return false
			}
			_, hasDMSub := savedSubs.Channel.ByID["sub1______________________"]
			_, hasOtherSub := savedSubs.Channel.ByID["sub2______________________"]
			return !hasDMSub && hasOtherSub && len(savedSubs.Channel.ByID) == 1
		}), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil)

		p.cleanupDMSubscriptionsOnDisconnect(testInstance1.GetID(), mattermostUserID)

		api.AssertExpectations(t)
	})

	t.Run("keeps GM subscription when another member is still connected", func(t *testing.T) {
		api, p := setup()

		p.userStore = mockUserStoreKVWithConnected(types.ID(otherMemberID))

		existing := withExistingChannelSubscriptions([]ChannelSubscription{
			newSub("sub1______________________", gmChannelID),
		})
		existingBytes, err := json.Marshal(existing)
		require.NoError(t, err)
		api.On("KVGet", testSubKey).Return(existingBytes, nil)

		api.On("GetChannel", gmChannelID).Return(&model.Channel{Id: gmChannelID, Type: model.ChannelTypeGroup}, nil)
		api.On("GetChannelMember", gmChannelID, mattermostUserID).Return(&model.ChannelMember{ChannelId: gmChannelID, UserId: mattermostUserID}, nil)
		api.On("GetChannelMembers", gmChannelID, 0, maxDMGMChannelMembers).Return(model.ChannelMembers{
			{UserId: botUserID},
			{UserId: mattermostUserID},
			{UserId: otherMemberID},
		}, nil)

		p.cleanupDMSubscriptionsOnDisconnect(testInstance1.GetID(), mattermostUserID)

		api.AssertNotCalled(t, "KVSetWithOptions", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("skips channels the disconnecting user is not a member of", func(t *testing.T) {
		api, p := setup()

		existing := withExistingChannelSubscriptions([]ChannelSubscription{
			newSub("sub1______________________", dmChannelID),
		})
		existingBytes, err := json.Marshal(existing)
		require.NoError(t, err)
		api.On("KVGet", testSubKey).Return(existingBytes, nil)

		api.On("GetChannel", dmChannelID).Return(&model.Channel{Id: dmChannelID, Type: model.ChannelTypeDirect}, nil)
		api.On("GetChannelMember", dmChannelID, mattermostUserID).Return(nil, &model.AppError{Message: "not a member"})

		p.cleanupDMSubscriptionsOnDisconnect(testInstance1.GetID(), mattermostUserID)

		api.AssertNotCalled(t, "GetChannelMembers", mock.Anything, mock.Anything, mock.Anything)
		api.AssertNotCalled(t, "KVSetWithOptions", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("no-op when there are no subscriptions for the instance", func(t *testing.T) {
		api, p := setup()
		api.On("KVGet", testSubKey).Return(nil, nil)

		p.cleanupDMSubscriptionsOnDisconnect(testInstance1.GetID(), mattermostUserID)

		api.AssertNotCalled(t, "GetChannel", mock.Anything)
	})
}
