// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sync"

	"github.com/mattermost/mattermost/server/platform/services/pluginv2/sdk"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

func isPluginV2Mode() bool {
	return os.Getenv("MM_PLUGIN_MODE") != "" ||
		os.Getenv("MM_PLUGIN_SOCKET_PATH") != "" ||
		os.Getenv("MM_PLUGIN_TLS_DIR") != ""
}

// pluginV2Adapter wires the existing Jira Plugin to the native Plugin v2 Go SDK.
type pluginV2Adapter struct {
	sdk.BasePlugin

	plugin *Plugin

	mu  sync.Mutex
	api *gatewayAPI
}

func newPluginV2Adapter() *pluginV2Adapter {
	return &pluginV2Adapter{
		plugin: &Plugin{},
	}
}

func (a *pluginV2Adapter) ensureAPI() *gatewayAPI {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.api == nil {
		pluginID := a.PluginID()
		if pluginID == "" {
			pluginID = manifest.Id
		}
		a.api = newGatewayAPI(a.Gateway(), pluginID, a.Logger())
		a.plugin.SetAPI(a.api)
	}
	return a.api
}

func (a *pluginV2Adapter) OnConfigurationChange(_ context.Context) error {
	a.ensureAPI()
	return a.plugin.OnConfigurationChange()
}

func (a *pluginV2Adapter) OnActivate(_ context.Context) error {
	a.ensureAPI()
	return a.plugin.OnActivate()
}

func (a *pluginV2Adapter) OnDeactivate(_ context.Context) error {
	return a.plugin.OnDeactivate()
}

func (a *pluginV2Adapter) OnShutdown(_ context.Context) error {
	return a.plugin.OnDeactivate()
}

func (a *pluginV2Adapter) ExecuteCommand(_ context.Context, req *sdk.ExecuteCommandRequest) (*sdk.ExecuteCommandResponse, error) {
	args := &model.CommandArgs{
		UserId:    req.UserID,
		ChannelId: req.ChannelID,
		TeamId:    req.TeamID,
		RootId:    req.RootID,
		Command:   req.Command,
		SiteURL:   req.SiteURL,
	}
	resp, appErr := a.plugin.ExecuteCommand(&plugin.Context{}, args)
	if appErr != nil {
		return nil, appErr
	}
	if resp == nil {
		return &sdk.ExecuteCommandResponse{}, nil
	}
	return &sdk.ExecuteCommandResponse{
		ResponseType: resp.ResponseType,
		Text:         resp.Text,
		Username:     resp.Username,
		IconURL:      resp.IconURL,
		Type:         resp.Type,
		Props:        resp.Props,
		GotoLocation: resp.GotoLocation,
	}, nil
}

func (a *pluginV2Adapter) DeliverEvent(_ context.Context, req *sdk.DeliverEventRequest) (*sdk.DeliverEventResponse, error) {
	switch req.EventType {
	case "user_has_left_channel", "channel_member_removed":
		var payload struct {
			ChannelID string `json:"channel_id"`
			UserID    string `json:"user_id"`
		}
		if len(req.PayloadJSON) > 0 {
			if err := json.Unmarshal(req.PayloadJSON, &payload); err != nil {
				return &sdk.DeliverEventResponse{Ack: false, ErrorMessage: err.Error()}, nil
			}
		}
		a.plugin.UserHasLeftChannel(&plugin.Context{}, &model.ChannelMember{
			ChannelId: payload.ChannelID,
			UserId:    payload.UserID,
		}, nil)
	}
	return &sdk.DeliverEventResponse{Ack: true}, nil
}

func (a *pluginV2Adapter) GenerateSupportData(_ context.Context) (*sdk.SupportDataResponse, error) {
	files, err := a.plugin.GenerateSupportData(&plugin.Context{})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return &sdk.SupportDataResponse{}, nil
	}
	return &sdk.SupportDataResponse{
		Filename: files[0].Filename,
		Content:  files[0].Body,
	}, nil
}

func (a *pluginV2Adapter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.plugin.ServeHTTP(&plugin.Context{}, w, r)
}
