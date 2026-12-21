// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/mattermost/mattermost/server/platform/services/pluginv2/sdk"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

const gatewayRPCTimeout = 10 * time.Second

// ErrMissingV2RPC is returned when a v1 plugin.API method has no CoreGatewayService v2 RPC.
var ErrMissingV2RPC = errors.New("pluginv2: missing CoreGatewayService v2 RPC")

// gatewayAPI adapts *sdk.GatewayClient to Mattermost's plugin.API interface so
// existing Jira plugin business logic runs unmodified on Plugin v2.
type gatewayAPI struct {
	plugin.API

	client   *sdk.GatewayClient
	pluginID string
	logger   *slog.Logger

	mu          sync.Mutex
	missingRPCs map[string]int64
}

func newGatewayAPI(client *sdk.GatewayClient, pluginID string, logger *slog.Logger) *gatewayAPI {
	if logger == nil {
		logger = slog.Default()
	}
	return &gatewayAPI{
		client:      client,
		pluginID:    pluginID,
		logger:      logger,
		missingRPCs: make(map[string]int64),
	}
}

func (g *gatewayAPI) recordMissing(method string) {
	g.mu.Lock()
	g.missingRPCs[method]++
	g.mu.Unlock()
}

// MissingRPCs returns a snapshot of v1 plugin.API calls that lack a Gateway v2 RPC.
func (g *gatewayAPI) MissingRPCs() map[string]int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]int64, len(g.missingRPCs))
	for k, v := range g.missingRPCs {
		out[k] = v
	}
	return out
}

func (g *gatewayAPI) rpcCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), gatewayRPCTimeout)
}

func appErr(where string, err error) *model.AppError {
	if err == nil {
		return nil
	}
	return model.NewAppError(where, "pluginv2.gateway.error", nil, err.Error(), http.StatusInternalServerError)
}

// --- Configuration & System ---

func (g *gatewayAPI) LoadPluginConfiguration(dest any) error {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	cfgMap, err := g.client.GetOwnPluginConfig(ctx, g.pluginID)
	if err != nil {
		return err
	}
	if len(cfgMap) == 0 {
		return nil
	}
	raw, err := json.Marshal(cfgMap)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dest)
}

func (g *gatewayAPI) SavePluginConfig(config map[string]any) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("gatewayAPI.SavePluginConfig", g.client.SavePluginConfig(ctx, config))
}

func (g *gatewayAPI) GetConfig() *model.Config {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	cfg := &model.Config{}
	cfg.SetDefaults()

	sc, err := g.client.GetConfig(ctx)
	if err != nil || sc == nil {
		return cfg
	}
	if sc.SiteURL != "" {
		cfg.ServiceSettings.SiteURL = model.NewPointer(sc.SiteURL)
	}
	if sc.MaxFileSize > 0 {
		cfg.FileSettings.MaxFileSize = model.NewPointer(sc.MaxFileSize)
	}
	cfg.FileSettings.EnableFileAttachments = model.NewPointer(sc.EnableFileAttachments)
	return cfg
}

func (g *gatewayAPI) GetUnsanitizedConfig() *model.Config {
	// GAP (by design): GetUnsanitizedConfig is intentionally absent in Plugin v2.
	g.recordMissing("GetUnsanitizedConfig")
	return g.GetConfig()
}

func (g *gatewayAPI) GetLicense() *model.License {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	lic, err := g.client.GetLicense(ctx)
	if err != nil || lic == nil || !lic.Licensed {
		return nil
	}
	out := &model.License{
		Id:           lic.ID,
		SkuShortName: lic.SkuShortName,
		Features:     &model.Features{},
	}
	if len(lic.FeaturesJSON) > 0 {
		_ = json.Unmarshal(lic.FeaturesJSON, out.Features)
	}
	return out
}

func (g *gatewayAPI) GetServerVersion() string {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ver, err := g.client.GetServerVersion(ctx)
	if err != nil {
		return ""
	}
	return ver
}

func (g *gatewayAPI) GetBundlePath() (string, error) {
	if dir := os.Getenv("PLUGIN_BUNDLE_DIR"); dir != "" {
		return dir, nil
	}
	return os.Getwd()
}

func (g *gatewayAPI) GetDiagnosticId() string {
	// GAP: CoreGatewayService v2 does not expose GetDiagnosticId.
	g.recordMissing("GetDiagnosticId")
	return ""
}

func (g *gatewayAPI) GetPluginStatus(_ string) (*model.PluginStatus, *model.AppError) {
	// GAP: CoreGatewayService v2 does not expose GetPluginStatus (used for autolink detection).
	g.recordMissing("GetPluginStatus")
	return nil, appErr("gatewayAPI.GetPluginStatus", ErrMissingV2RPC)
}

func (g *gatewayAPI) DisablePlugin(_ string) *model.AppError {
	// GAP: CoreGatewayService v2 does not expose DisablePlugin.
	g.recordMissing("DisablePlugin")
	return appErr("gatewayAPI.DisablePlugin", ErrMissingV2RPC)
}

// --- Bots & Commands ---

func (g *gatewayAPI) EnsureBotUser(bot *model.Bot) (string, error) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return g.client.EnsureBotUser(ctx, &sdk.EnsureBotUserRequest{
		Username:    bot.Username,
		DisplayName: bot.DisplayName,
		Description: bot.Description,
	})
}

func (g *gatewayAPI) SetProfileImage(userID string, data []byte) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("gatewayAPI.SetProfileImage", g.client.SetProfileImage(ctx, userID, data))
}

func (g *gatewayAPI) RegisterCommand(command *model.Command) error {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	var acJSON json.RawMessage
	if command.AutocompleteData != nil {
		if b, err := json.Marshal(command.AutocompleteData); err == nil {
			acJSON = b
		}
	}
	return g.client.RegisterCommand(ctx, &sdk.CommandRegistration{
		TeamID:               command.TeamId,
		Trigger:              command.Trigger,
		DisplayName:          command.DisplayName,
		Description:          command.Description,
		AutoComplete:         command.AutoComplete,
		AutoCompleteDesc:     command.AutoCompleteDesc,
		AutoCompleteHint:     command.AutoCompleteHint,
		AutocompleteDataJSON: acJSON,
		AutocompleteIconData: command.AutocompleteIconData,
		IconURL:              command.IconURL,
		Username:             command.Username,
	})
}

func (g *gatewayAPI) UnregisterCommand(teamID, trigger string) error {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return g.client.UnregisterCommand(ctx, teamID, trigger)
}

// --- Users, Channels, Teams, Permissions ---

func (g *gatewayAPI) GetUser(userID string) (*model.User, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	u, err := g.client.GetUser(ctx, "", userID)
	if err != nil {
		return nil, appErr("gatewayAPI.GetUser", err)
	}
	return sdkUserToModel(u), nil
}

func (g *gatewayAPI) GetUsers(_ *model.UserGetOptions) ([]*model.User, *model.AppError) {
	// GAP: CoreGatewayService v2 does not expose GetUsers.
	g.recordMissing("GetUsers")
	return nil, appErr("gatewayAPI.GetUsers", ErrMissingV2RPC)
}

func (g *gatewayAPI) GetUsersInChannel(_ string, _ string, _, _ int) ([]*model.User, *model.AppError) {
	// GAP: CoreGatewayService v2 does not expose GetUsersInChannel.
	g.recordMissing("GetUsersInChannel")
	return nil, appErr("gatewayAPI.GetUsersInChannel", ErrMissingV2RPC)
}

func (g *gatewayAPI) GetChannel(channelID string) (*model.Channel, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ch, err := g.client.GetChannel(ctx, "", channelID)
	if err != nil {
		return nil, appErr("gatewayAPI.GetChannel", err)
	}
	return sdkChannelToModel(ch), nil
}

func (g *gatewayAPI) GetChannelByNameForTeamName(_, _ string, _ bool) (*model.Channel, *model.AppError) {
	// GAP: CoreGatewayService v2 does not expose GetChannelByNameForTeamName.
	g.recordMissing("GetChannelByNameForTeamName")
	return nil, appErr("gatewayAPI.GetChannelByNameForTeamName", ErrMissingV2RPC)
}

func (g *gatewayAPI) GetChannelMember(channelID, userID string) (*model.ChannelMember, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	cm, err := g.client.GetChannelMember(ctx, "", channelID, userID)
	if err != nil {
		return nil, appErr("gatewayAPI.GetChannelMember", err)
	}
	return &model.ChannelMember{
		ChannelId:   cm.ChannelID,
		UserId:      cm.UserID,
		Roles:       cm.Roles,
		SchemeUser:  cm.SchemeUser,
		SchemeAdmin: cm.SchemeAdmin,
		SchemeGuest: cm.SchemeGuest,
	}, nil
}

func (g *gatewayAPI) GetChannelMembers(_ string, _, _ int) (model.ChannelMembers, *model.AppError) {
	// GAP: CoreGatewayService v2 does not expose GetChannelMembers.
	g.recordMissing("GetChannelMembers")
	return nil, appErr("gatewayAPI.GetChannelMembers", ErrMissingV2RPC)
}

func (g *gatewayAPI) GetChannelStats(_ string) (*model.ChannelStats, *model.AppError) {
	// GAP: CoreGatewayService v2 does not expose GetChannelStats.
	g.recordMissing("GetChannelStats")
	return nil, appErr("gatewayAPI.GetChannelStats", ErrMissingV2RPC)
}

func (g *gatewayAPI) GetDirectChannel(userID1, userID2 string) (*model.Channel, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ch, err := g.client.GetDirectChannel(ctx, "", userID1, userID2)
	if err != nil {
		return nil, appErr("gatewayAPI.GetDirectChannel", err)
	}
	return sdkChannelToModel(ch), nil
}

func (g *gatewayAPI) GetChannelsForTeamForUser(teamID, userID string, includeDeleted bool) ([]*model.Channel, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	chs, err := g.client.GetChannelsForTeamForUser(ctx, "", teamID, userID, includeDeleted)
	if err != nil {
		return nil, appErr("gatewayAPI.GetChannelsForTeamForUser", err)
	}
	out := make([]*model.Channel, 0, len(chs))
	for _, ch := range chs {
		out = append(out, sdkChannelToModel(ch))
	}
	return out, nil
}

func (g *gatewayAPI) GetTeam(teamID string) (*model.Team, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	tm, err := g.client.GetTeam(ctx, "", teamID)
	if err != nil {
		return nil, appErr("gatewayAPI.GetTeam", err)
	}
	return &model.Team{
		Id:          tm.ID,
		Name:        tm.Name,
		DisplayName: tm.DisplayName,
		Type:        tm.Type,
		DeleteAt:    tm.DeleteAt,
	}, nil
}

func (g *gatewayAPI) HasPermissionTo(_ string, _ *model.Permission) bool {
	// GAP: CoreGatewayService v2 exposes HasPermissionToChannel and HasPermissionToTeam,
	// but not system-level HasPermissionTo. Fail closed and record the gap.
	g.recordMissing("HasPermissionTo")
	return false
}

func (g *gatewayAPI) HasPermissionToChannel(userID, channelID string, permission *model.Permission) bool {
	if permission == nil {
		return false
	}
	ctx, cancel := g.rpcCtx()
	defer cancel()

	allowed, err := g.client.HasPermissionToChannel(ctx, "", userID, channelID, permission.Id)
	if err != nil {
		return false
	}
	return allowed
}

func (g *gatewayAPI) HasPermissionToTeam(userID, teamID string, permission *model.Permission) bool {
	if permission == nil {
		return false
	}
	ctx, cancel := g.rpcCtx()
	defer cancel()

	allowed, err := g.client.HasPermissionToTeam(ctx, "", userID, teamID, permission.Id)
	if err != nil {
		return false
	}
	return allowed
}

// --- Posts, Files, Dialogs, WebSocket ---

func (g *gatewayAPI) GetPost(postID string) (*model.Post, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	p, err := g.client.GetPost(ctx, "", postID)
	if err != nil {
		return nil, appErr("gatewayAPI.GetPost", err)
	}
	return sdkPostToModel(p), nil
}

func (g *gatewayAPI) CreatePost(post *model.Post) (*model.Post, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	var propsJSON json.RawMessage
	if len(post.Props) > 0 {
		if b, err := json.Marshal(post.Props); err == nil {
			propsJSON = b
		}
	}
	created, err := g.client.CreatePost(ctx, "", &sdk.CreatePostRequest{
		ChannelID: post.ChannelId,
		UserID:    post.UserId,
		Message:   post.Message,
		Type:      post.Type,
		RootID:    post.RootId,
		FileIDs:   post.FileIds,
		PropsJSON: propsJSON,
		CreateAt:  post.CreateAt,
	})
	if err != nil {
		return nil, appErr("gatewayAPI.CreatePost", err)
	}
	return sdkPostToModel(created), nil
}

func (g *gatewayAPI) UpdatePost(post *model.Post) (*model.Post, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	var propsJSON json.RawMessage
	if len(post.Props) > 0 {
		if b, err := json.Marshal(post.Props); err == nil {
			propsJSON = b
		}
	}
	updated, err := g.client.UpdatePost(ctx, "", &sdk.UpdatePostRequest{
		ID:        post.Id,
		ChannelID: post.ChannelId,
		UserID:    post.UserId,
		Message:   post.Message,
		Type:      post.Type,
		RootID:    post.RootId,
		FileIDs:   post.FileIds,
		PropsJSON: propsJSON,
	})
	if err != nil {
		return nil, appErr("gatewayAPI.UpdatePost", err)
	}
	return sdkPostToModel(updated), nil
}

func (g *gatewayAPI) DeletePost(postID string) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("gatewayAPI.DeletePost", g.client.DeletePost(ctx, "", postID))
}

func (g *gatewayAPI) SendEphemeralPost(userID string, post *model.Post) *model.Post {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	var propsJSON json.RawMessage
	if len(post.Props) > 0 {
		if b, err := json.Marshal(post.Props); err == nil {
			propsJSON = b
		}
	}
	sent, err := g.client.SendEphemeralPost(ctx, "", &sdk.SendEphemeralPostRequest{
		UserID:    userID,
		ChannelID: post.ChannelId,
		Message:   post.Message,
		Type:      post.Type,
		RootID:    post.RootId,
		PropsJSON: propsJSON,
	})
	if err != nil {
		g.logger.Warn("SendEphemeralPost failed", "error", err)
		return nil
	}
	return sdkPostToModel(sent)
}

func (g *gatewayAPI) DeleteEphemeralPost(_, _ string) {
	// GAP: CoreGatewayService v2 does not expose DeleteEphemeralPost.
	g.recordMissing("DeleteEphemeralPost")
}

func (g *gatewayAPI) GetFileInfo(fileID string) (*model.FileInfo, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	fi, err := g.client.GetFileInfo(ctx, "", fileID)
	if err != nil {
		return nil, appErr("gatewayAPI.GetFileInfo", err)
	}
	return &model.FileInfo{
		Id:        fi.ID,
		CreatorId: fi.UserID,
		PostId:    fi.PostID,
		ChannelId: fi.ChannelID,
		Name:      fi.Name,
		Extension: fi.Extension,
		Size:      fi.Size,
		MimeType:  fi.MimeType,
		CreateAt:  fi.CreateAt,
	}, nil
}

func (g *gatewayAPI) GetFile(fileID string) ([]byte, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	data, err := g.client.GetFile(ctx, "", fileID, "")
	if err != nil {
		return nil, appErr("gatewayAPI.GetFile", err)
	}
	return data, nil
}

func (g *gatewayAPI) UploadFile(data []byte, channelID, filename string) (*model.FileInfo, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	fi, err := g.client.UploadFile(ctx, "", channelID, filename, data)
	if err != nil {
		return nil, appErr("gatewayAPI.UploadFile", err)
	}
	return &model.FileInfo{
		Id:        fi.ID,
		CreatorId: fi.UserID,
		PostId:    fi.PostID,
		ChannelId: fi.ChannelID,
		Name:      fi.Name,
		Extension: fi.Extension,
		Size:      fi.Size,
		MimeType:  fi.MimeType,
		CreateAt:  fi.CreateAt,
	}, nil
}

func (g *gatewayAPI) OpenInteractiveDialog(dialog model.OpenDialogRequest) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	raw, err := json.Marshal(dialog)
	if err != nil {
		return appErr("gatewayAPI.OpenInteractiveDialog", err)
	}
	return appErr("gatewayAPI.OpenInteractiveDialog", g.client.OpenInteractiveDialog(ctx, "", raw))
}

func (g *gatewayAPI) PublishWebSocketEvent(event string, payload map[string]any, broadcast *model.WebsocketBroadcast) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	var payloadJSON json.RawMessage
	if len(payload) > 0 {
		if b, err := json.Marshal(payload); err == nil {
			payloadJSON = b
		}
	}
	req := &sdk.PublishWebSocketEventRequest{
		Event:       event,
		PayloadJSON: payloadJSON,
	}
	if broadcast != nil {
		req.UserID = broadcast.UserId
		req.ChannelID = broadcast.ChannelId
		req.TeamID = broadcast.TeamId
		req.OmitUsers = broadcast.OmitUsers
	}
	if err := g.client.PublishWebSocketEvent(ctx, req); err != nil {
		g.logger.Warn("PublishWebSocketEvent failed", "event", event, "error", err)
	}
}

// --- KV Store ---

func (g *gatewayAPI) KVGet(key string) ([]byte, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	val, found, err := g.client.KVGet(ctx, key)
	if err != nil {
		return nil, appErr("gatewayAPI.KVGet", err)
	}
	if !found {
		return nil, nil
	}
	return val, nil
}

func (g *gatewayAPI) KVSet(key string, value []byte) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("gatewayAPI.KVSet", g.client.KVSet(ctx, key, value, 0))
}

func (g *gatewayAPI) KVSetWithExpiry(key string, value []byte, expireInSeconds int64) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("gatewayAPI.KVSetWithExpiry", g.client.KVSet(ctx, key, value, expireInSeconds))
}

func (g *gatewayAPI) KVCompareAndSet(key string, oldValue, newValue []byte) (bool, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ok, err := g.client.KVCompareAndSet(ctx, &sdk.KVCompareAndSetRequest{
		Key:         key,
		HasOldValue: oldValue != nil,
		OldValue:    oldValue,
		NewValue:    newValue,
	})
	if err != nil {
		return false, appErr("gatewayAPI.KVCompareAndSet", err)
	}
	return ok, nil
}

func (g *gatewayAPI) KVCompareAndDelete(key string, oldValue []byte) (bool, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ok, err := g.client.KVCompareAndSet(ctx, &sdk.KVCompareAndSetRequest{
		Key:           key,
		HasOldValue:   oldValue != nil,
		OldValue:      oldValue,
		DeleteOnMatch: true,
	})
	if err != nil {
		return false, appErr("gatewayAPI.KVCompareAndDelete", err)
	}
	return ok, nil
}

func (g *gatewayAPI) KVSetWithOptions(key string, value []byte, options model.PluginKVSetOptions) (bool, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	if options.Atomic {
		ok, err := g.client.KVCompareAndSet(ctx, &sdk.KVCompareAndSetRequest{
			Key:           key,
			HasOldValue:   options.OldValue != nil,
			OldValue:      options.OldValue,
			DeleteOnMatch: value == nil,
			NewValue:      value,
			TTLSeconds:    options.ExpireInSeconds,
		})
		if err != nil {
			return false, appErr("gatewayAPI.KVSetWithOptions", err)
		}
		return ok, nil
	}

	if value == nil {
		if err := g.client.KVDelete(ctx, key); err != nil {
			return false, appErr("gatewayAPI.KVSetWithOptions", err)
		}
		return true, nil
	}
	if err := g.client.KVSet(ctx, key, value, options.ExpireInSeconds); err != nil {
		return false, appErr("gatewayAPI.KVSetWithOptions", err)
	}
	return true, nil
}

func (g *gatewayAPI) KVDelete(key string) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("gatewayAPI.KVDelete", g.client.KVDelete(ctx, key))
}

func (g *gatewayAPI) KVList(page, count int) ([]string, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	keys, err := g.client.KVList(ctx, "", page, count)
	if err != nil {
		return nil, appErr("gatewayAPI.KVList", err)
	}
	return keys, nil
}

// --- Local Logging ---

func (g *gatewayAPI) LogDebug(msg string, keyValuePairs ...any) { g.logger.Debug(msg, keyValuePairs...) }
func (g *gatewayAPI) LogInfo(msg string, keyValuePairs ...any)  { g.logger.Info(msg, keyValuePairs...) }
func (g *gatewayAPI) LogWarn(msg string, keyValuePairs ...any)  { g.logger.Warn(msg, keyValuePairs...) }
func (g *gatewayAPI) LogError(msg string, keyValuePairs ...any) { g.logger.Error(msg, keyValuePairs...) }

// --- Conversion Helpers ---

func sdkUserToModel(u *sdk.User) *model.User {
	if u == nil {
		return nil
	}
	return &model.User{
		Id:        u.ID,
		Username:  u.Username,
		Email:     u.Email,
		FirstName: u.FirstName,
		LastName:  u.LastName,
		Nickname:  u.Nickname,
		Roles:     u.Roles,
		IsBot:     u.IsBot,
		DeleteAt:  u.DeleteAt,
		Props:     u.Props,
		Locale:    u.Locale,
	}
}

func sdkChannelToModel(ch *sdk.Channel) *model.Channel {
	if ch == nil {
		return nil
	}
	return &model.Channel{
		Id:          ch.ID,
		TeamId:      ch.TeamID,
		Type:        model.ChannelType(ch.Type),
		Name:        ch.Name,
		DisplayName: ch.DisplayName,
		Header:      ch.Header,
		Purpose:     ch.Purpose,
		DeleteAt:    ch.DeleteAt,
	}
}

func sdkPostToModel(p *sdk.Post) *model.Post {
	if p == nil {
		return nil
	}
	mp := &model.Post{
		Id:        p.ID,
		ChannelId: p.ChannelID,
		UserId:    p.UserID,
		Message:   p.Message,
		Type:      p.Type,
		RootId:    p.RootID,
		FileIds:   p.FileIDs,
		CreateAt:  p.CreateAt,
		UpdateAt:  p.UpdateAt,
		DeleteAt:  p.DeleteAt,
	}
	if len(p.PropsJSON) > 0 {
		var props model.StringInterface
		if err := json.Unmarshal(p.PropsJSON, &props); err == nil {
			mp.Props = props
		}
	} else if len(p.Props) > 0 {
		mp.Props = make(model.StringInterface, len(p.Props))
		for k, v := range p.Props {
			mp.Props[k] = v
		}
	}
	return mp
}
