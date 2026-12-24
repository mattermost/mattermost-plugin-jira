// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	sdk "github.com/mattermost/mattermost/server/public/pluginv2"
	pb "github.com/mattermost/mattermost/server/public/pluginv2/proto/v2"
)

// setOutgoingConfig sets the settings that the mock gateway returns.
func setOutgoingConfig(gw *mockJiraGateway, allowedInternal string, insecure bool) {
	gw.SiteConfig = &pb.SiteConfigResponse{
		SiteUrl:                             "https://mattermost.example.com",
		AllowedUntrustedInternalConnections: allowedInternal,
		EnableInsecureOutgoingConnections:   insecure,
	}
}

func TestPluginV2_InternalJiraServer(t *testing.T) {
	status := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"RUNNING"}`))
	})
	plainServer := httptest.NewServer(status)
	t.Cleanup(plainServer.Close)
	tlsServer := httptest.NewUnstartedServer(status)
	tlsServer.Config.ErrorLog = log.New(io.Discard, "", 0)
	tlsServer.StartTLS()
	t.Cleanup(tlsServer.Close)

	for name, tc := range map[string]struct {
		url             string
		allowedInternal string
		insecure        bool
		reachable       bool
	}{
		"internal address not allowed":             {url: plainServer.URL},
		"another internal address allowed":         {url: plainServer.URL, allowedInternal: "10.0.0.0/8"},
		"internal address allowed":                 {url: plainServer.URL, allowedInternal: "10.0.0.0/8 127.0.0.1", reachable: true},
		"self-signed certificate not allowed":      {url: tlsServer.URL, allowedInternal: "127.0.0.1"},
		"self-signed certificate allowed":          {url: tlsServer.URL, allowedInternal: "127.0.0.1", insecure: true, reachable: true},
		"insecure does not allow internal address": {url: tlsServer.URL, insecure: true},
	} {
		t.Run(name, func(t *testing.T) {
			adapter, gw := newConnectedPluginV2(t)
			setOutgoingConfig(gw, tc.allowedInternal, tc.insecure)
			p := adapter.plugin
			p.client = pluginapi.NewClient(adapter.ensureAPI(), nil)

			_, err := p.checkJiraURL(tc.url)
			if tc.reachable {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}

	t.Run("a changed setting applies without a restart", func(t *testing.T) {
		adapter, gw := newConnectedPluginV2(t)
		setOutgoingConfig(gw, "", false)
		p := adapter.plugin
		p.client = pluginapi.NewClient(adapter.ensureAPI(), nil)

		_, err := p.checkJiraURL(tlsServer.URL)
		require.Error(t, err)
		setOutgoingConfig(gw, "127.0.0.1", true)
		_, err = p.checkJiraURL(tlsServer.URL)
		require.NoError(t, err)
	})
}

func TestPluginV2_OutgoingConnectionsStrictWhenGetConfigFails(t *testing.T) {
	adapter := newPluginV2Adapter()
	adapter.SetRuntime(&sdk.Runtime{Gateway: sdk.NewInsecureGatewayClient("127.0.0.1:1"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	settings := adapter.ensureAPI().GetConfig().ServiceSettings
	require.Empty(t, model.SafeDereference(settings.AllowedUntrustedInternalConnections))
	require.False(t, model.SafeDereference(settings.EnableInsecureOutgoingConnections))
}
