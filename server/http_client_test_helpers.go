// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/mock"
)

const (
	connectTestBotUserID = "test-bot-user-id"
	connectTestChannelID = "test-channel-id"
	connectTestAdminID   = "test-admin-id"
)

// allowLoopbackConnections lets restricted Jira clients reach httptest servers.
func allowLoopbackConnections(api *plugintest.API) {
	mmConfig := &model.Config{}
	mmConfig.ServiceSettings.AllowedUntrustedInternalConnections = model.NewPointer("127.0.0.1/32")
	api.On("GetConfig").Return(mmConfig).Maybe()
}

func expectAdminDM(api *plugintest.API, message string) {
	api.On("GetUsers", mock.MatchedBy(func(o *model.UserGetOptions) bool {
		return o.Role == model.SystemAdminRoleId && o.Active
	})).Return([]*model.User{{Id: connectTestAdminID}, {Id: "admin-bot", IsBot: true}}, nil).Once()
	api.On("GetDirectChannel", connectTestAdminID, connectTestBotUserID).Return(&model.Channel{Id: connectTestChannelID}, nil).Once()
	api.On("CreatePost", mock.MatchedBy(func(post *model.Post) bool {
		return post.ChannelId == connectTestChannelID && post.Message == message
	})).Return(&model.Post{}, nil).Once()
}
