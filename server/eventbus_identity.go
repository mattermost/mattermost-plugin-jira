// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"errors"
	"net/http"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi/actions"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/kvstore"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

// actionIdentity is who an action runs as, and on which Jira instance.
type actionIdentity struct {
	// userID is the Mattermost user whose Jira connection runs the action, and who must be
	// allowed to post wherever the action posts.
	userID types.ID
	// actingUserID and actingAs are what the server says the caller acts as.
	actingUserID      string
	actingAs          model.ActingUserKind
	viaServiceAccount bool

	instance   Instance
	connection *Connection
	client     Client
}

// actsForUser reports whether the caller acts for a human, whose own permissions then apply.
func (identity *actionIdentity) actsForUser() bool {
	return identity.actingAs == model.ActingAsOriginUser || identity.actingAs == model.ActingAsGrantedUser
}

// resolveActionIdentity decides whose Jira connection runs an action. A caller acting for the
// chain's origin user, or a user it was granted, uses that user's connection to the instance. A
// plugin bot, or a user who hasn't connected that instance, falls back to the admin-configured
// service user for trusted callers when the action allows it. Attributes are caller-supplied and
// never decide identity.
func (p *Plugin) resolveActionIdentity(ctx *actions.Context, allowServiceAccount bool, instanceURL string) (*actionIdentity, *model.AppError) {
	const where = "resolveActionIdentity"
	identity := &actionIdentity{actingUserID: ctx.ActingUserID, actingAs: ctx.ActingAs}

	if identity.actsForUser() && model.IsValidId(ctx.ActingUserID) {
		connected, appErr := p.connectActionUser(where, identity, types.ID(ctx.ActingUserID), instanceURL)
		if appErr != nil {
			return nil, appErr
		}
		if connected {
			return identity, nil
		}
	}

	if !allowServiceAccount {
		return nil, busError(where, "not_connected", http.StatusForbidden, "the acting user must have connected this Jira instance")
	}

	conf := p.getConfig()
	if !conf.isEventBusTrustedPlugin(ctx.CallerPluginID) {
		return nil, busError(where, "caller_not_trusted", http.StatusForbidden, ctx.CallerPluginID)
	}
	if conf.EventBusServiceUsername == "" {
		return nil, busError(where, "not_connected", http.StatusForbidden, "the acting user has not connected this Jira instance and no service user is configured")
	}

	user, err := p.client.User.GetByUsername(conf.EventBusServiceUsername)
	if err != nil || user == nil {
		p.client.Log.Warn("Event bus service user not found", "username", conf.EventBusServiceUsername)
		return nil, busError(where, "service_user_unavailable", http.StatusForbidden, "the configured service user was not found")
	}
	connected, appErr := p.connectActionUser(where, identity, types.ID(user.Id), instanceURL)
	if appErr != nil {
		return nil, appErr
	}
	if !connected {
		p.client.Log.Warn("Event bus service user is not connected to the Jira instance", "username", conf.EventBusServiceUsername, "instance_url", instanceURL)
		return nil, busError(where, "service_user_unavailable", http.StatusForbidden, "the configured service user has not connected this Jira instance")
	}
	identity.viaServiceAccount = true
	return identity, nil
}

// connectActionUser loads userID's connection to the instance named by instanceURL, or to the
// user's default instance. It reports false when the user hasn't connected that instance.
func (p *Plugin) connectActionUser(where string, identity *actionIdentity, userID types.ID, instanceURL string) (bool, *model.AppError) {
	user, err := p.userStore.LoadUser(userID)
	if errors.Is(err, kvstore.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, busError(where, "user_lookup_failed", http.StatusInternalServerError, err.Error())
	}

	instanceID, err := p.resolveUserInstanceURL(user, instanceURL)
	if errors.Is(err, kvstore.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, invalidInput(where, err.Error())
	}
	if user.ConnectedInstances == nil || !user.ConnectedInstances.Contains(instanceID) {
		return false, nil
	}

	instance, err := p.instanceStore.LoadInstance(instanceID)
	if errors.Is(err, kvstore.ErrNotFound) {
		return false, busError(where, "instance_not_found", http.StatusNotFound, "the Jira instance is not installed: "+instanceID.String())
	}
	if err != nil {
		return false, busError(where, "instance_lookup_failed", http.StatusInternalServerError, err.Error())
	}
	connection, err := p.userStore.LoadConnection(instanceID, userID)
	if errors.Is(err, kvstore.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, busError(where, "user_lookup_failed", http.StatusInternalServerError, err.Error())
	}
	if connection == nil || connection.JiraAccountID() == "" {
		return false, nil
	}
	client, err := instance.GetClient(connection)
	if err != nil {
		return false, jiraAppError(where, err)
	}

	identity.userID = userID
	identity.instance = instance
	identity.connection = connection
	identity.client = client
	return true, nil
}

// checkActingUserCanPost stops a caller acting for a user from posting, through another user's
// connection, where that user can't post.
func (p *Plugin) checkActingUserCanPost(where string, identity *actionIdentity, postID, channelID string) *model.AppError {
	if !identity.actsForUser() || identity.actingUserID == identity.userID.String() {
		return nil
	}
	if postID != "" {
		post, err := p.client.Post.GetPost(postID)
		if err != nil || post == nil {
			return busError(where, "not_found", http.StatusNotFound, "post not found")
		}
		channelID = post.ChannelId
	}
	if channelID == "" {
		return nil
	}
	if !p.client.User.HasPermissionToChannel(identity.actingUserID, channelID, model.PermissionReadChannel) ||
		!p.client.User.HasPermissionToChannel(identity.actingUserID, channelID, model.PermissionCreatePost) {
		return busError(where, "forbidden", http.StatusForbidden, "not authorized to post in this channel")
	}
	return nil
}
