// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"github.com/mattermost/mattermost/server/platform/services/pluginv2/sdk"
	"github.com/mattermost/mattermost/server/public/plugin"
)

func main() {
	if isPluginV2Mode() {
		sdk.Main(newPluginV2Adapter())
		return
	}
	plugin.ClientMain(&Plugin{})
}
