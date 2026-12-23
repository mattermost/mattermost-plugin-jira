// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	sdk "github.com/mattermost/mattermost/server/public/pluginv2"
	pb "github.com/mattermost/mattermost/server/public/pluginv2/proto/v2"
	sdktest "github.com/mattermost/mattermost/server/public/pluginv2/testing"
)

type mockJiraGateway struct {
	*sdktest.FakeGateway
	mu                               sync.Mutex
	diagCalled                       bool
	disabledPlugin, deletedEphemeral string
}

func (m *mockJiraGateway) GetDiagnosticId(context.Context, *pb.EmptyRequest) (*pb.DiagnosticIdResponse, error) {
	m.mu.Lock()
	m.diagCalled = true
	m.mu.Unlock()
	return &pb.DiagnosticIdResponse{DiagnosticId: "diag-jira-1"}, nil
}
func (m *mockJiraGateway) GetPluginStatus(_ context.Context, r *pb.GetPluginStatusRequest) (*pb.PluginStatusResponse, error) {
	return &pb.PluginStatusResponse{PluginId: r.GetPluginId(), Version: "1.0.0", State: 2, IsActive: true}, nil
}
func (m *mockJiraGateway) DisablePlugin(_ context.Context, r *pb.DisablePluginRequest) (*pb.EmptyResponse, error) {
	m.mu.Lock()
	m.disabledPlugin = r.GetPluginId()
	m.mu.Unlock()
	return &pb.EmptyResponse{}, nil
}
func (m *mockJiraGateway) HasPermissionTo(_ context.Context, r *pb.HasPermissionToRequest) (*pb.PermissionResponse, error) {
	return &pb.PermissionResponse{Allowed: r.GetUserId() == "admin-1" && r.GetPermissionId() == model.PermissionManageSystem.Id}, nil
}
func (m *mockJiraGateway) GetChannelStats(_ context.Context, r *pb.GetChannelStatsRequest) (*pb.ChannelStatsResponse, error) {
	return &pb.ChannelStatsResponse{ChannelId: r.GetChannelId(), MemberCount: 7}, nil
}
func (m *mockJiraGateway) GetChannelByNameForTeamName(_ context.Context, r *pb.GetChannelByNameForTeamNameRequest) (*pb.ChannelResponse, error) {
	return &pb.ChannelResponse{Id: "ch-1", Name: r.GetChannelName()}, nil
}
func (m *mockJiraGateway) GetChannelMembers(_ context.Context, r *pb.GetChannelMembersRequest) (*pb.ChannelMembersListResponse, error) {
	return &pb.ChannelMembersListResponse{Members: []*pb.ChannelMemberResponse{{ChannelId: r.GetChannelId(), UserId: "u-1"}}}, nil
}
func (m *mockJiraGateway) GetUsers(context.Context, *pb.GetUsersRequest) (*pb.UsersListResponse, error) {
	return &pb.UsersListResponse{Users: []*pb.UserResponse{{Id: "u-1", Username: "alice"}}}, nil
}
func (m *mockJiraGateway) GetUsersInChannel(context.Context, *pb.GetUsersInChannelRequest) (*pb.UsersListResponse, error) {
	return &pb.UsersListResponse{Users: []*pb.UserResponse{{Id: "u-2", Username: "bob"}}}, nil
}
func (m *mockJiraGateway) DeleteEphemeralPost(_ context.Context, r *pb.DeleteEphemeralPostRequest) (*pb.EmptyResponse, error) {
	m.mu.Lock()
	m.deletedEphemeral = r.GetUserId() + ":" + r.GetPostId()
	m.mu.Unlock()
	return &pb.EmptyResponse{}, nil
}

func TestPluginV2_Startup_Hooks_Command_And_HTTP(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	require.NoError(t, err)
	t.Setenv("PLUGIN_BUNDLE_DIR", repoRoot)

	fg, err := sdktest.NewFakeGateway()
	require.NoError(t, err)
	t.Cleanup(func() { _ = fg.Close() })
	fg.SiteConfig.SiteUrl, fg.ServerVersion = "https://mm.example.com", "12.0.0"
	fg.PluginConfig = map[string]any{
		"enablejiraui": true, "secret": "test-jira-secret", "enableautocomplete": true,
		"encryptionkey": "12345678901234567890123456789012", "threadedjiracommentsubscriptionduration": "30",
	}
	fg.Users["user-1"] = &pb.UserResponse{Id: "user-1", Username: "alice", Roles: "system_user"}

	gw := &mockJiraGateway{FakeGateway: fg}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	gs := grpc.NewServer()
	pb.RegisterCoreGatewayServiceServer(gs, gw)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(func() { gs.Stop(); _ = lis.Close() })

	udsPath := sdk.SocketPathForPlugin(t.TempDir(), "jira")
	adapter := newPluginV2Adapter()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh, errCh := make(chan *sdk.Runtime, 1), make(chan error, 1)
	go func() {
		errCh <- sdk.Run(ctx, adapter, sdk.WithRunConfig(sdk.RunConfig{
			PluginID: manifest.Id, Mode: sdk.ModeLocal, SocketPath: udsPath, ProbeAddr: "disabled",
			GatewayURL: "http://" + lis.Addr().String(), DrainTimeout: 2 * time.Second,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), OnReady: func(rt *sdk.Runtime) { readyCh <- rt },
		}))
	}()
	select {
	case <-readyCh:
	case err := <-errCh:
		t.Fatalf("sdk.Run failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for plugin ready")
	}

	gw.mu.Lock()
	require.True(t, gw.diagCalled)
	gw.mu.Unlock()
	require.Contains(t, fg.Commands, ":jira")

	cli := sdk.NewUDSClient(udsPath)
	defer func() { _ = cli.Close() }()
	ready, err := cli.CheckReady(context.Background())
	require.NoError(t, err)
	require.True(t, ready)

	cmdResp, err := cli.ExecuteCommand(context.Background(), &sdk.ExecuteCommandRequest{
		UserID: "user-1", ChannelID: "chan-1", TeamID: "team-1", Command: "/jira help", SiteURL: "https://mm.example.com",
	})
	require.NoError(t, err)
	require.NotNil(t, cmdResp)

	evResp, err := cli.DeliverEvent(context.Background(), &sdk.DeliverEventRequest{
		EventID: "ev-1", EventType: "UserHasLeftChannel", OrderingKey: "chan-1",
		PayloadJSON: []byte(`{"channel_member":{"channel_id":"chan-1","user_id":"user-1"},"actor_id":""}`),
	})
	require.NoError(t, err)
	require.True(t, evResp.Ack)

	require.Empty(t, fg.CallsFor("CreatePost"))
	require.NoError(t, cli.OnInstall(context.Background(), &sdk.LifecycleRequest{UserID: "user-1"}))
	require.NotEmpty(t, fg.CallsFor("CreatePost"))

	supResp, err := cli.GenerateSupportData(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, supResp.Filename)

	unauth, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{Method: http.MethodGet, Path: "/api/v2/userinfo"})
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, unauth.StatusCode)
	settings, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{Method: http.MethodGet, Path: "/api/v2/settingsinfo", UserID: "user-1"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, settings.StatusCode)

	api := adapter.ensureAPI()
	require.Equal(t, "diag-jira-1", api.GetDiagnosticId())
	require.True(t, api.HasPermissionTo("admin-1", model.PermissionManageSystem))
	st, err1 := api.GetPluginStatus("mattermost-autolink")
	cs, err2 := api.GetChannelStats("chan-1")
	ch, err3 := api.GetChannelByNameForTeamName("team", "town-square", false)
	cms, err4 := api.GetChannelMembers("chan-1", 0, 10)
	users, err5 := api.GetUsers(&model.UserGetOptions{Active: true})
	inCh, err6 := api.GetUsersInChannel("chan-1", "username", 0, 10)
	require.True(t, err1 == nil && err2 == nil && err3 == nil && err4 == nil && err5 == nil && err6 == nil)
	require.Equal(t, "1.0.0", st.Version)
	require.Equal(t, int64(7), cs.MemberCount)
	require.Equal(t, "ch-1", ch.Id)
	require.True(t, len(cms) == 1 && len(users) == 1 && len(inCh) == 1)
	api.DeleteEphemeralPost("user-1", "eph-1")
	require.Nil(t, api.DisablePlugin("jira"))
	gw.mu.Lock()
	require.Equal(t, "user-1:eph-1", gw.deletedEphemeral)
	require.Equal(t, "jira", gw.disabledPlugin)
	gw.mu.Unlock()

	require.NoError(t, adapter.OnShutdown(context.Background()))
	cancel()
	require.NoError(t, <-errCh)
}

func TestPluginV2_DeliverEvent(t *testing.T) {
	const channelID = "directchannelaaaaaaaaaaaaa"

	setup := func(t *testing.T) (*pluginV2Adapter, *plugintest.API) {
		api := &plugintest.API{}
		a := newPluginV2Adapter()
		a.plugin.SetAPI(api)
		a.plugin.client = pluginapi.NewClient(api, a.plugin.Driver)
		a.plugin.instanceStore = a.plugin.getMockInstanceStoreKV(1)
		t.Cleanup(func() { api.AssertExpectations(t) })
		return a, api
	}

	t.Run("a member leaving starts the subscription cleanup of that channel", func(t *testing.T) {
		a, api := setup(t)
		subs, err := json.Marshal(withExistingChannelSubscriptions([]ChannelSubscription{{
			ID: "sub1", ChannelID: channelID, Filters: SubscriptionFilters{Events: NewStringSet("jira:issue_created")},
		}}))
		require.NoError(t, err)
		api.On("KVGet", testSubKey).Return(subs, nil)
		// The cleanup stops at a direct channel, so GetChannel shows that it got the right ID.
		api.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeDirect}, nil).Once()

		payload, err := json.Marshal(map[string]any{
			"channel_member": &model.ChannelMember{ChannelId: channelID, UserId: "user-1"},
			"actor_id":       "admin-1",
		})
		require.NoError(t, err)
		resp, err := a.DeliverEvent(context.Background(), &sdk.DeliverEventRequest{EventType: "UserHasLeftChannel", PayloadJSON: payload})
		require.NoError(t, err)
		require.True(t, resp.Ack, resp.ErrorMessage)
	})

	for name, tc := range map[string]struct {
		eventType, payload string
		ack                bool
	}{
		"missing member":   {"UserHasLeftChannel", `{"channel_member":null,"actor_id":""}`, false},
		"malformed":        {"UserHasLeftChannel", `{`, false},
		"other event type": {"UserHasJoinedChannel", `{}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := setup(t)
			resp, err := a.DeliverEvent(context.Background(), &sdk.DeliverEventRequest{EventType: tc.eventType, PayloadJSON: []byte(tc.payload)})
			require.NoError(t, err)
			require.Equal(t, tc.ack, resp.Ack)
		})
	}
}
