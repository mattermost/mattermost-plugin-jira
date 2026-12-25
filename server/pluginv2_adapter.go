// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	sdk "github.com/mattermost/mattermost/server/public/pluginv2"
	"github.com/mattermost/mattermost/server/public/pluginv2/compat"
)

func isPluginV2Mode() bool {
	return os.Getenv("MM_PLUGIN_MODE") != "" || os.Getenv("MM_PLUGIN_SOCKET_PATH") != "" || os.Getenv("MM_PLUGIN_TLS_DIR") != ""
}

// pluginV2Adapter wires the existing Jira Plugin to the native Plugin v2 Go SDK.
type pluginV2Adapter struct {
	sdk.BasePlugin
	plugin *Plugin
	mu     sync.Mutex
	api    *compatBridge
}

func newPluginV2Adapter() *pluginV2Adapter { return &pluginV2Adapter{plugin: &Plugin{}} }

func (a *pluginV2Adapter) ensureAPI() *compatBridge {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.api == nil {
		id := a.PluginID()
		if id == "" {
			id = manifest.Id
		}
		a.api = &compatBridge{c: compat.New(a.Gateway()), pluginID: id, logger: a.Logger(), tokens: &actorTokens{}}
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
func (a *pluginV2Adapter) OnDeactivate(_ context.Context) error { return a.plugin.OnDeactivate() }
func (a *pluginV2Adapter) OnShutdown(_ context.Context) error   { return nil }
func (a *pluginV2Adapter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	end := a.ensureAPI().tokens.begin(r.Header.Get("Mattermost-User-Id"), r.Header.Get(sdk.ActorTokenHeader))
	defer end()
	a.plugin.ServeHTTP(&plugin.Context{}, w, r)
}

func (a *pluginV2Adapter) ExecuteCommand(_ context.Context, req *sdk.ExecuteCommandRequest) (*sdk.ExecuteCommandResponse, error) {
	resp, appErr := a.plugin.ExecuteCommand(&plugin.Context{}, &model.CommandArgs{
		UserId: req.UserID, ChannelId: req.ChannelID, TeamId: req.TeamID,
		RootId: req.RootID, Command: req.Command, SiteURL: req.SiteURL, TriggerId: req.TriggerID,
	})
	if appErr != nil {
		return nil, appErr
	}
	if resp == nil {
		return &sdk.ExecuteCommandResponse{}, nil
	}
	return &sdk.ExecuteCommandResponse{
		ResponseType: resp.ResponseType, Text: resp.Text, Username: resp.Username,
		IconURL: resp.IconURL, Type: resp.Type, Props: resp.Props, GotoLocation: resp.GotoLocation,
	}, nil
}

func (a *pluginV2Adapter) OnInstall(_ context.Context, req *sdk.LifecycleRequest) error {
	return a.plugin.OnInstall(&plugin.Context{}, model.OnInstallEvent{UserId: req.UserID})
}

// DeliverEvent receives every asynchronous hook. Core names the event after the hook.
func (a *pluginV2Adapter) DeliverEvent(_ context.Context, req *sdk.DeliverEventRequest) (*sdk.DeliverEventResponse, error) {
	if req.EventType != "UserHasLeftChannel" {
		return &sdk.DeliverEventResponse{Ack: true}, nil
	}
	var payload struct {
		ChannelMember *model.ChannelMember `json:"channel_member"`
		ActorID       string               `json:"actor_id"`
	}
	if err := json.Unmarshal(req.PayloadJSON, &payload); err != nil {
		return &sdk.DeliverEventResponse{Ack: false, ErrorMessage: err.Error()}, nil
	}
	if payload.ChannelMember == nil {
		return &sdk.DeliverEventResponse{Ack: false, ErrorMessage: "UserHasLeftChannel has no channel_member"}, nil
	}
	var actor *model.User
	if payload.ActorID != "" {
		actor = &model.User{Id: payload.ActorID}
	}
	a.plugin.UserHasLeftChannel(&plugin.Context{}, payload.ChannelMember, actor)
	return &sdk.DeliverEventResponse{Ack: true}, nil
}

func (a *pluginV2Adapter) GenerateSupportData(_ context.Context) (*sdk.SupportDataResponse, error) {
	files, err := a.plugin.GenerateSupportData(&plugin.Context{})
	if err != nil || len(files) == 0 {
		return &sdk.SupportDataResponse{}, err
	}
	return &sdk.SupportDataResponse{Filename: files[0].Filename, Content: files[0].Body}, nil
}

// compatBridge adapts the SDK's *compat.API to Mattermost's v1 plugin.API interface.
type compatBridge struct {
	plugin.API
	c        *compat.API
	pluginID string
	logger   *slog.Logger
	tokens   *actorTokens

	// fileToken is set only on the copies that asUser returns.
	fileToken string
}

// asUser returns a bridge that can read files as the user, also after the request ends.
// Core accepts the token for 30 seconds.
func (b *compatBridge) asUser(userID string) *compatBridge {
	user := *b
	user.fileToken = b.tokens.get(userID)
	return &user
}

func (b *compatBridge) rpcCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), compat.DefaultTimeout)
}
func (b *compatBridge) callErr(where string, fn func(context.Context) error) *model.AppError {
	ctx, cancel := b.rpcCtx()
	defer cancel()
	return toAppErr(where, fn(ctx))
}
func callGW[T any](b *compatBridge, where string, fn func(context.Context) (T, error)) (T, *model.AppError) {
	ctx, cancel := b.rpcCtx()
	defer cancel()
	v, err := fn(ctx)
	return v, toAppErr(where, err)
}
func toAppErr(where string, err error) *model.AppError {
	if err == nil {
		return nil
	}
	return model.NewAppError(where, "pluginv2.gateway.error", nil, err.Error(), http.StatusInternalServerError)
}
func marshalJSON(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	raw, _ := json.Marshal(v)
	return raw
}

func (b *compatBridge) LoadPluginConfiguration(dest any) error {
	ctx, cancel := b.rpcCtx()
	defer cancel()
	cfgMap, err := b.c.Gateway().GetOwnPluginConfig(ctx, b.pluginID)
	if err != nil || len(cfgMap) == 0 {
		return err
	}
	// A v1 plugin also starts with the other settings when one has the wrong type.
	err = json.Unmarshal(marshalJSON(cfgMap), dest)
	if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		b.logger.Error("A setting has the wrong type and is ignored", "setting", typeErr.Field, "error", typeErr.Error())
		return nil
	}
	return err
}
func (b *compatBridge) SavePluginConfig(cfg map[string]any) *model.AppError {
	return b.callErr("SavePluginConfig", func(ctx context.Context) error { return b.c.Gateway().SavePluginConfig(ctx, cfg) })
}
func (b *compatBridge) GetConfig() *model.Config {
	cfg := &model.Config{}
	cfg.SetDefaults()
	sc, err := b.c.GetConfig()
	if err != nil || sc == nil {
		return cfg
	}
	setStr := func(dst **string, v string) {
		if v != "" {
			*dst = model.NewPointer(v)
		}
	}
	setStr(&cfg.ServiceSettings.SiteURL, sc.SiteURL)
	setStr(&cfg.TeamSettings.SiteName, sc.SiteName)
	setStr(&cfg.LocalizationSettings.DefaultClientLocale, sc.DefaultClientLocale)
	if sc.MaxFileSize > 0 {
		cfg.FileSettings.MaxFileSize = model.NewPointer(sc.MaxFileSize)
	}
	cfg.FileSettings.EnableFileAttachments = model.NewPointer(sc.EnableFileAttachments)
	cfg.ServiceSettings.EnableCustomEmoji = model.NewPointer(sc.EnableCustomEmoji)
	cfg.ServiceSettings.EnableLinkPreviews = model.NewPointer(sc.EnableLinkPreviews)
	cfg.ServiceSettings.EnablePostUsernameOverride = model.NewPointer(sc.EnablePostUsernameOverride)
	cfg.ServiceSettings.EnablePostIconOverride = model.NewPointer(sc.EnablePostIconOverride)
	cfg.ServiceSettings.EnableUserAccessTokens = model.NewPointer(sc.EnableUserAccessTokens)
	cfg.ServiceSettings.AllowedUntrustedInternalConnections = model.NewPointer(sc.AllowedUntrustedInternalConnections)
	cfg.ServiceSettings.EnableInsecureOutgoingConnections = model.NewPointer(sc.EnableInsecureOutgoingConnections)
	return cfg
}
func (b *compatBridge) GetUnsanitizedConfig() *model.Config { return b.GetConfig() }
func (b *compatBridge) GetServerVersion() string            { v, _ := b.c.GetServerVersion(); return v }
func (b *compatBridge) GetDiagnosticId() string             { id, _ := b.c.GetDiagnosticId(); return id }
func (b *compatBridge) GetBundlePath() (string, error) {
	// The Operator sets MM_PLUGIN_BUNDLE_DIR for a native plugin with a mounted bundle.
	for _, name := range []string{"MM_PLUGIN_BUNDLE_DIR", "PLUGIN_BUNDLE_DIR"} {
		if dir := os.Getenv(name); dir != "" {
			return dir, nil
		}
	}
	return os.Getwd()
}
func (b *compatBridge) GetLicense() *model.License {
	lic, appErr := callGW(b, "GetLicense", b.c.Gateway().GetLicense)
	if appErr != nil || lic == nil || !lic.Licensed {
		return nil
	}
	out := &model.License{Id: lic.ID, SkuShortName: lic.SkuShortName, Features: &model.Features{}}
	if len(lic.FeaturesJSON) > 0 {
		_ = json.Unmarshal(lic.FeaturesJSON, out.Features)
	}
	return out
}
func (b *compatBridge) GetPluginStatus(pluginID string) (*model.PluginStatus, *model.AppError) {
	st, err := b.c.GetPluginStatus(pluginID)
	if err != nil {
		return nil, toAppErr("GetPluginStatus", err)
	}
	return &model.PluginStatus{PluginId: st.PluginID, Name: st.Name, Version: st.Version, State: int(st.State), ClusterId: st.ClusterID}, nil
}
func (b *compatBridge) DisablePlugin(pluginID string) *model.AppError {
	return toAppErr("DisablePlugin", b.c.DisableSelf(pluginID))
}

func (b *compatBridge) EnsureBotUser(bot *model.Bot) (string, error) {
	ctx, cancel := b.rpcCtx()
	defer cancel()
	return b.c.Gateway().EnsureBotUser(ctx, &sdk.EnsureBotUserRequest{Username: bot.Username, DisplayName: bot.DisplayName, Description: bot.Description})
}
func (b *compatBridge) SetProfileImage(userID string, data []byte) *model.AppError {
	return b.callErr("SetProfileImage", func(ctx context.Context) error { return b.c.Gateway().SetProfileImage(ctx, userID, data) })
}
func (b *compatBridge) RegisterCommand(cmd *model.Command) error {
	ctx, cancel := b.rpcCtx()
	defer cancel()
	return b.c.Gateway().RegisterCommand(ctx, &sdk.CommandRegistration{
		TeamID: cmd.TeamId, Trigger: cmd.Trigger, DisplayName: cmd.DisplayName, Description: cmd.Description,
		AutoComplete: cmd.AutoComplete, AutoCompleteDesc: cmd.AutoCompleteDesc, AutoCompleteHint: cmd.AutoCompleteHint,
		AutocompleteDataJSON: marshalJSON(cmd.AutocompleteData), AutocompleteIconData: cmd.AutocompleteIconData, IconURL: cmd.IconURL, Username: cmd.Username,
	})
}
func (b *compatBridge) UnregisterCommand(teamID, trigger string) error {
	ctx, cancel := b.rpcCtx()
	defer cancel()
	return b.c.Gateway().UnregisterCommand(ctx, teamID, trigger)
}

func (b *compatBridge) GetUser(userID string) (*model.User, *model.AppError) {
	u, err := b.c.GetUser(userID)
	return toModelUser(u), toAppErr("GetUser", err)
}
func (b *compatBridge) GetUsers(opts *model.UserGetOptions) ([]*model.User, *model.AppError) {
	req := &sdk.GetUsersOptions{}
	if opts != nil {
		req.Page, req.PerPage, req.Active, req.Inactive, req.Role = int32(opts.Page), int32(opts.PerPage), opts.Active, opts.Inactive, opts.Role
	}
	users, err := b.c.GetUsers(req)
	return toModelUsers(users), toAppErr("GetUsers", err)
}
func (b *compatBridge) GetUsersInChannel(channelID, sortBy string, page, perPage int) ([]*model.User, *model.AppError) {
	users, err := b.c.GetUsersInChannel(channelID, sortBy, page, perPage)
	return toModelUsers(users), toAppErr("GetUsersInChannel", err)
}
func (b *compatBridge) GetChannel(channelID string) (*model.Channel, *model.AppError) {
	ch, err := b.c.GetChannel(channelID)
	return toModelChannel(ch), toAppErr("GetChannel", err)
}
func (b *compatBridge) GetChannelByNameForTeamName(teamName, channelName string, includeDeleted bool) (*model.Channel, *model.AppError) {
	ch, err := b.c.GetChannelByNameForTeamName(teamName, channelName, includeDeleted)
	return toModelChannel(ch), toAppErr("GetChannelByNameForTeamName", err)
}
func (b *compatBridge) GetChannelMember(channelID, userID string) (*model.ChannelMember, *model.AppError) {
	cm, err := callGW(b, "GetChannelMember", func(ctx context.Context) (*sdk.ChannelMember, error) {
		return b.c.Gateway().GetChannelMember(ctx, "", channelID, userID)
	})
	return toModelChannelMember(cm), err
}
func (b *compatBridge) GetChannelMembers(channelID string, page, perPage int) (model.ChannelMembers, *model.AppError) {
	cms, err := b.c.GetChannelMembers(channelID, page, perPage)
	if err != nil {
		return nil, toAppErr("GetChannelMembers", err)
	}
	out := make(model.ChannelMembers, 0, len(cms))
	for _, cm := range cms {
		out = append(out, *toModelChannelMember(cm))
	}
	return out, nil
}
func (b *compatBridge) GetChannelStats(channelID string) (*model.ChannelStats, *model.AppError) {
	st, err := b.c.GetChannelStats(channelID)
	if err != nil {
		return nil, toAppErr("GetChannelStats", err)
	}
	return &model.ChannelStats{ChannelId: st.ChannelID, MemberCount: st.MemberCount, GuestCount: st.GuestCount, PinnedPostCount: st.PinnedPostCount}, nil
}
func (b *compatBridge) GetDirectChannel(u1, u2 string) (*model.Channel, *model.AppError) {
	ch, err := callGW(b, "GetDirectChannel", func(ctx context.Context) (*sdk.Channel, error) {
		return b.c.Gateway().GetDirectChannel(ctx, "", u1, u2)
	})
	return toModelChannel(ch), err
}
func (b *compatBridge) GetTeam(teamID string) (*model.Team, *model.AppError) {
	tm, err := callGW(b, "GetTeam", func(ctx context.Context) (*sdk.Team, error) { return b.c.Gateway().GetTeam(ctx, "", teamID) })
	if err != nil {
		return nil, err
	}
	return &model.Team{Id: tm.ID, Name: tm.Name, DisplayName: tm.DisplayName, Type: tm.Type, DeleteAt: tm.DeleteAt}, nil
}
func (b *compatBridge) HasPermissionTo(userID string, permission *model.Permission) bool {
	if permission == nil {
		return false
	}
	ok, err := b.c.HasPermissionTo(userID, permission.Id)
	return err == nil && ok
}
func (b *compatBridge) HasPermissionToChannel(userID, channelID string, permission *model.Permission) bool {
	if permission == nil {
		return false
	}
	ok, err := callGW(b, "HasPermissionToChannel", func(ctx context.Context) (bool, error) {
		return b.c.Gateway().HasPermissionToChannel(ctx, "", userID, channelID, permission.Id)
	})
	return err == nil && ok
}

func (b *compatBridge) GetPost(postID string) (*model.Post, *model.AppError) {
	p, err := callGW(b, "GetPost", func(ctx context.Context) (*sdk.Post, error) { return b.c.Gateway().GetPost(ctx, "", postID) })
	return toModelPost(p), err
}
func (b *compatBridge) CreatePost(post *model.Post) (*model.Post, *model.AppError) {
	created, err := callGW(b, "CreatePost", func(ctx context.Context) (*sdk.Post, error) {
		return b.c.Gateway().CreatePost(ctx, b.tokens.get(post.UserId), &sdk.CreatePostRequest{
			ChannelID: post.ChannelId, UserID: post.UserId, Message: post.Message, Type: post.Type,
			RootID: post.RootId, FileIDs: post.FileIds, PropsJSON: marshalJSON(post.Props), CreateAt: post.CreateAt,
		})
	})
	return toModelPost(created), err
}
func (b *compatBridge) UpdatePost(post *model.Post) (*model.Post, *model.AppError) {
	updated, err := callGW(b, "UpdatePost", func(ctx context.Context) (*sdk.Post, error) {
		return b.c.Gateway().UpdatePost(ctx, "", &sdk.UpdatePostRequest{
			ID: post.Id, ChannelID: post.ChannelId, UserID: post.UserId, Message: post.Message,
			Type: post.Type, RootID: post.RootId, FileIDs: post.FileIds, PropsJSON: marshalJSON(post.Props),
		})
	})
	return toModelPost(updated), err
}
func (b *compatBridge) OpenInteractiveDialog(dialog model.OpenDialogRequest) *model.AppError {
	return b.callErr("OpenInteractiveDialog", func(ctx context.Context) error {
		return b.c.Gateway().OpenInteractiveDialog(ctx, "", marshalJSON(dialog))
	})
}

// PluginHTTP answers 501 because the Plugin v2 gateway cannot call other plugins.
func (b *compatBridge) PluginHTTP(*http.Request) *http.Response {
	return &http.Response{
		StatusCode: http.StatusNotImplemented,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("Plugin v2 cannot call other plugins")),
	}
}
func (b *compatBridge) SendEphemeralPost(userID string, post *model.Post) *model.Post {
	sent, err := callGW(b, "SendEphemeralPost", func(ctx context.Context) (*sdk.Post, error) {
		return b.c.Gateway().SendEphemeralPost(ctx, "", &sdk.SendEphemeralPostRequest{
			UserID: userID, ChannelID: post.ChannelId, Message: post.Message, Type: post.Type,
			RootID: post.RootId, PropsJSON: marshalJSON(post.Props),
		})
	})
	if err != nil {
		b.logger.Warn("SendEphemeralPost failed", "error", err)
		return nil
	}
	return toModelPost(sent)
}
func (b *compatBridge) DeleteEphemeralPost(userID, postID string) {
	if err := b.c.DeleteEphemeralPost(userID, postID); err != nil {
		b.logger.Warn("DeleteEphemeralPost failed", "error", err)
	}
}
func (b *compatBridge) GetFileInfo(fileID string) (*model.FileInfo, *model.AppError) {
	fi, err := callGW(b, "GetFileInfo", func(ctx context.Context) (*sdk.FileInfo, error) { return b.c.Gateway().GetFileInfo(ctx, "", fileID) })
	if err != nil {
		return nil, err
	}
	return &model.FileInfo{Id: fi.ID, CreatorId: fi.UserID, PostId: fi.PostID, ChannelId: fi.ChannelID, Name: fi.Name, Extension: fi.Extension, Size: fi.Size, MimeType: fi.MimeType, CreateAt: fi.CreateAt}, nil
}
func (b *compatBridge) GetFile(fileID string) ([]byte, *model.AppError) {
	return callGW(b, "GetFile", func(ctx context.Context) ([]byte, error) { return b.c.Gateway().GetFile(ctx, b.fileToken, fileID, "") })
}
func (b *compatBridge) PublishWebSocketEvent(event string, payload map[string]any, broadcast *model.WebsocketBroadcast) {
	req := &sdk.PublishWebSocketEventRequest{Event: event, PayloadJSON: marshalJSON(payload)}
	if broadcast != nil {
		req.UserID, req.ChannelID, req.TeamID, req.OmitUsers = broadcast.UserId, broadcast.ChannelId, broadcast.TeamId, broadcast.OmitUsers
	}
	if err := b.callErr("PublishWebSocketEvent", func(ctx context.Context) error { return b.c.Gateway().PublishWebSocketEvent(ctx, req) }); err != nil {
		b.logger.Warn("PublishWebSocketEvent failed", "event", event, "error", err)
	}
}

func (b *compatBridge) KVGet(key string) ([]byte, *model.AppError) {
	val, err := b.c.KVGet(key)
	return val, toAppErr("KVGet", err)
}
func (b *compatBridge) KVSet(key string, value []byte) *model.AppError {
	return toAppErr("KVSet", b.c.KVSet(key, value))
}
func (b *compatBridge) KVSetWithExpiry(key string, value []byte, ttl int64) *model.AppError {
	return b.callErr("KVSetWithExpiry", func(ctx context.Context) error { return b.c.Gateway().KVSet(ctx, key, value, ttl) })
}
func (b *compatBridge) KVSetWithOptions(key string, value []byte, opts model.PluginKVSetOptions) (bool, *model.AppError) {
	if opts.Atomic {
		return callGW(b, "KVSetWithOptions", func(ctx context.Context) (bool, error) {
			return b.c.Gateway().KVCompareAndSet(ctx, &sdk.KVCompareAndSetRequest{
				Key: key, HasOldValue: opts.OldValue != nil, OldValue: opts.OldValue,
				DeleteOnMatch: value == nil, NewValue: value, TTLSeconds: opts.ExpireInSeconds,
			})
		})
	}
	if value == nil {
		err := b.KVDelete(key)
		return err == nil, err
	}
	err := b.KVSetWithExpiry(key, value, opts.ExpireInSeconds)
	return err == nil, err
}
func (b *compatBridge) KVDelete(key string) *model.AppError {
	return b.callErr("KVDelete", func(ctx context.Context) error { return b.c.Gateway().KVDelete(ctx, key) })
}
func (b *compatBridge) KVList(page, count int) ([]string, *model.AppError) {
	return callGW(b, "KVList", func(ctx context.Context) ([]string, error) { return b.c.Gateway().KVList(ctx, "", page, count) })
}

func (b *compatBridge) LogDebug(msg string, kv ...any) { b.logger.Debug(msg, kv...) }
func (b *compatBridge) LogInfo(msg string, kv ...any)  { b.logger.Info(msg, kv...) }
func (b *compatBridge) LogWarn(msg string, kv ...any)  { b.logger.Warn(msg, kv...) }
func (b *compatBridge) LogError(msg string, kv ...any) { b.logger.Error(msg, kv...) }

func toModelUser(u *sdk.User) *model.User {
	if u == nil {
		return nil
	}
	return &model.User{Id: u.ID, Username: u.Username, Email: u.Email, FirstName: u.FirstName, LastName: u.LastName, Nickname: u.Nickname, Roles: u.Roles, IsBot: u.IsBot, DeleteAt: u.DeleteAt, Props: u.Props, Locale: u.Locale}
}
func toModelUsers(users []*sdk.User) []*model.User {
	if users == nil {
		return nil
	}
	out := make([]*model.User, len(users))
	for i, u := range users {
		out[i] = toModelUser(u)
	}
	return out
}
func toModelChannel(ch *sdk.Channel) *model.Channel {
	if ch == nil {
		return nil
	}
	return &model.Channel{Id: ch.ID, TeamId: ch.TeamID, Type: model.ChannelType(ch.Type), Name: ch.Name, DisplayName: ch.DisplayName, Header: ch.Header, Purpose: ch.Purpose, DeleteAt: ch.DeleteAt}
}
func toModelChannelMember(cm *sdk.ChannelMember) *model.ChannelMember {
	if cm == nil {
		return nil
	}
	return &model.ChannelMember{ChannelId: cm.ChannelID, UserId: cm.UserID, Roles: cm.Roles, SchemeUser: cm.SchemeUser, SchemeAdmin: cm.SchemeAdmin, SchemeGuest: cm.SchemeGuest}
}
func toModelPost(p *sdk.Post) *model.Post {
	if p == nil {
		return nil
	}
	mp := &model.Post{Id: p.ID, ChannelId: p.ChannelID, UserId: p.UserID, Message: p.Message, Type: p.Type, RootId: p.RootID, FileIds: p.FileIDs, CreateAt: p.CreateAt, UpdateAt: p.UpdateAt, DeleteAt: p.DeleteAt}
	if len(p.PropsJSON) > 0 {
		_ = json.Unmarshal(p.PropsJSON, &mp.Props)
	}
	return mp
}
