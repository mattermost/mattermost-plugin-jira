// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	jira "github.com/andygrunwald/go-jira"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	sdk "github.com/mattermost/mattermost/server/public/pluginv2"
	pb "github.com/mattermost/mattermost/server/public/pluginv2/proto/v2"
	sdktest "github.com/mattermost/mattermost/server/public/pluginv2/testing"
)

// newConnectedPluginV2 returns an adapter that talks to a mock gateway but is not activated.
func newConnectedPluginV2(t *testing.T) (*pluginV2Adapter, *mockJiraGateway) {
	t.Helper()
	fg, err := sdktest.NewFakeGateway()
	require.NoError(t, err)
	t.Cleanup(func() { _ = fg.Close() })
	fg.FileInfos["file-1"] = &pb.FileInfoResponse{Id: "file-1", Name: "notes.txt", MimeType: "text/plain", Size: 5}
	fg.Files["file-1"] = []byte("hello")
	fg.Posts["post-1"] = &pb.PostResponse{Id: "post-1", ChannelId: "chan-1", Message: "old"}
	gw := &mockJiraGateway{FakeGateway: fg}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	gs := grpc.NewServer()
	pb.RegisterCoreGatewayServiceServer(gs, gw)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	adapter := newPluginV2Adapter()
	adapter.SetRuntime(&sdk.Runtime{Gateway: sdk.NewInsecureGatewayClient(lis.Addr().String()), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	adapter.ensureAPI()
	return adapter, gw
}

func TestPluginV2_AddAttachment(t *testing.T) {
	adapter, _ := newConnectedPluginV2(t)

	var uploaded string
	jiraServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(file)
		uploaded = string(data)
		_, _ = w.Write([]byte(`[{"filename":"notes.txt"}]`))
	}))
	t.Cleanup(jiraServer.Close)
	jiraClient, err := jira.NewClient(nil, jiraServer.URL)
	require.NoError(t, err)

	mmClient := pluginapi.NewClient(adapter.ensureAPI(), nil)
	name, jiraName, mime, err := JiraClient{Jira: jiraClient}.AddAttachment(*mmClient, "KEY-1", "file-1", 100)
	require.NoError(t, err)
	require.Equal(t, []string{"notes.txt", "notes.txt", "text/plain"}, []string{name, jiraName, mime})
	require.Equal(t, "hello", uploaded)
}

func TestPluginV2_AddAutolinksReportsAnError(t *testing.T) {
	adapter, _ := newConnectedPluginV2(t)
	err := adapter.plugin.AddAutolinks("KEY", "https://jira.example.com")
	require.ErrorContains(t, err, "Plugin v2 cannot call other plugins")
}

func TestPluginV2_SetupWizardCalls(t *testing.T) {
	adapter, gw := newConnectedPluginV2(t)
	api := adapter.ensureAPI()

	updated, appErr := api.UpdatePost(&model.Post{Id: "post-1", ChannelId: "chan-1", Message: "new"})
	require.Nil(t, appErr)
	require.Equal(t, "new", updated.Message)

	require.Nil(t, api.OpenInteractiveDialog(model.OpenDialogRequest{TriggerId: "trigger-1", URL: "/dialog"}))
	require.Len(t, gw.CallsFor("OpenInteractiveDialog"), 1)
}

func TestPluginV2_GetBundlePath(t *testing.T) {
	api := newPluginV2Adapter().ensureAPI()
	t.Setenv("MM_PLUGIN_BUNDLE_DIR", "")
	t.Setenv("PLUGIN_BUNDLE_DIR", "/loader")
	dir, err := api.GetBundlePath()
	require.NoError(t, err)
	require.Equal(t, "/loader", dir)

	t.Setenv("MM_PLUGIN_BUNDLE_DIR", "/bundle")
	dir, err = api.GetBundlePath()
	require.NoError(t, err)
	require.Equal(t, "/bundle", dir)
}

func TestPluginV2_LoadsSettingsWhenOneHasTheWrongType(t *testing.T) {
	adapter, gw := newConnectedPluginV2(t)
	// The System Console saves a number setting as a number, but the plugin expects a string.
	gw.SetPluginConfig(map[string]any{
		"threadedjiracommentsubscriptionduration": 45,
		"secret":     "test-secret",
		"adminemail": "admin@example.com",
	})

	var got externalConfig
	require.NoError(t, adapter.ensureAPI().LoadPluginConfiguration(&got))
	require.Empty(t, got.ThreadedJiraCommentSubscriptionDuration)
	require.Equal(t, "test-secret", got.Secret)
	require.Equal(t, "admin@example.com", got.AdminEmail)
}
