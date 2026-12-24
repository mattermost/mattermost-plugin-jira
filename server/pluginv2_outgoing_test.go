// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// outgoingConfigBridge is the native bridge with the two outgoing connection settings set.
type outgoingConfigBridge struct {
	*compatBridge
	allowedInternal string
	insecure        bool
}

func (b *outgoingConfigBridge) GetConfig() *model.Config {
	cfg := b.compatBridge.GetConfig()
	setOutgoingConnections(cfg, b.allowedInternal, b.insecure)
	return cfg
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
			adapter, _ := newConnectedPluginV2(t)
			bridge := &outgoingConfigBridge{compatBridge: adapter.ensureAPI(), allowedInternal: tc.allowedInternal, insecure: tc.insecure}
			p := adapter.plugin
			p.SetAPI(bridge)
			p.client = pluginapi.NewClient(bridge, nil)

			_, err := p.checkJiraURL(tc.url)
			if tc.reachable {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}

	t.Run("a changed setting applies without a restart", func(t *testing.T) {
		adapter, _ := newConnectedPluginV2(t)
		bridge := &outgoingConfigBridge{compatBridge: adapter.ensureAPI()}
		p := adapter.plugin
		p.SetAPI(bridge)
		p.client = pluginapi.NewClient(bridge, nil)

		_, err := p.checkJiraURL(tlsServer.URL)
		require.Error(t, err)
		bridge.allowedInternal, bridge.insecure = "127.0.0.1", true
		_, err = p.checkJiraURL(tlsServer.URL)
		require.NoError(t, err)
	})
}

func TestPluginV2_OutgoingConnectionsDefaultToStrict(t *testing.T) {
	adapter, _ := newConnectedPluginV2(t)
	settings := adapter.ensureAPI().GetConfig().ServiceSettings
	require.Empty(t, model.SafeDereference(settings.AllowedUntrustedInternalConnections))
	require.False(t, model.SafeDereference(settings.EnableInsecureOutgoingConnections))
}
