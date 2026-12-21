// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"github.com/mattermost/mattermost/server/platform/services/pluginv2/sdk"
	mmplugin "github.com/mattermost/mattermost/server/public/plugin"

	"github.com/mattermost/mattermost-plugin-github/server/plugin"
	"github.com/mattermost/mattermost-plugin-github/server/pluginv2"
)

func main() {
	if pluginv2.IsV2Mode() {
		sdk.Main(pluginv2.NewAdapter())
		return
	}
	mmplugin.ClientMain(plugin.NewPlugin())
}
