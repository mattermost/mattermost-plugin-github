// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginv2

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sync"

	"github.com/mattermost/mattermost-plugin-github/server/plugin"

	"github.com/mattermost/mattermost/server/platform/services/pluginv2/sdk"
	"github.com/mattermost/mattermost/server/public/model"
	mmplugin "github.com/mattermost/mattermost/server/public/plugin"
)

// IsV2Mode returns true when Plugin v2 environment variables are present.
func IsV2Mode() bool {
	return os.Getenv("MM_PLUGIN_MODE") != "" ||
		os.Getenv("MM_PLUGIN_SOCKET_PATH") != "" ||
		os.Getenv("MM_PLUGIN_TLS_DIR") != ""
}

// Adapter wires the existing GitHub Plugin to the native Plugin v2 Go SDK.
type Adapter struct {
	sdk.BasePlugin

	plugin *plugin.Plugin

	mu  sync.Mutex
	api *GatewayAPI
}

func NewAdapter() *Adapter {
	return &Adapter{
		plugin: plugin.NewPlugin(),
	}
}

func (a *Adapter) ensureAPI() *GatewayAPI {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.api == nil {
		pluginID := a.PluginID()
		if pluginID == "" {
			pluginID = plugin.Manifest.Id
		}
		a.api = NewGatewayAPI(a.Gateway(), pluginID, a.Logger())
		a.plugin.SetAPI(a.api)
	}
	return a.api
}

func (a *Adapter) OnConfigurationChange(_ context.Context) error {
	a.ensureAPI()
	return a.plugin.OnConfigurationChange()
}

func (a *Adapter) OnActivate(_ context.Context) error {
	a.ensureAPI()
	return a.plugin.OnActivate()
}

func (a *Adapter) OnDeactivate(_ context.Context) error {
	return a.plugin.OnDeactivate()
}

func (a *Adapter) OnShutdown(_ context.Context) error {
	return a.plugin.OnDeactivate()
}

func (a *Adapter) ExecuteCommand(_ context.Context, req *sdk.ExecuteCommandRequest) (*sdk.ExecuteCommandResponse, error) {
	args := &model.CommandArgs{
		UserId:    req.UserID,
		ChannelId: req.ChannelID,
		TeamId:    req.TeamID,
		RootId:    req.RootID,
		Command:   req.Command,
		SiteURL:   req.SiteURL,
	}
	resp, appErr := a.plugin.ExecuteCommand(&mmplugin.Context{}, args)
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

func (a *Adapter) MessageWillBePosted(_ context.Context, req *sdk.MessageHookRequest) (*sdk.MessageHookResponse, error) {
	post := &model.Post{
		Id:        req.PostID,
		ChannelId: req.ChannelID,
		UserId:    req.UserID,
		Message:   req.Message,
		Type:      req.Type,
		RootId:    req.RootID,
		FileIds:   req.FileIDs,
	}
	if len(req.PropsJSON) > 0 {
		var props model.StringInterface
		if err := json.Unmarshal(req.PropsJSON, &props); err == nil {
			post.Props = props
		}
	} else if len(req.Props) > 0 {
		post.Props = make(model.StringInterface, len(req.Props))
		for k, v := range req.Props {
			post.Props[k] = v
		}
	}

	modified, reject := a.plugin.MessageWillBePosted(&mmplugin.Context{SessionId: req.SessionID}, post)
	resp := &sdk.MessageHookResponse{
		RejectReason: reject,
	}
	if modified != nil {
		if modified.Message != req.Message {
			resp.ModifiedMessage = modified.Message
		}
		if len(modified.FileIds) > 0 {
			resp.ModifiedFileIDs = modified.FileIds
		}
		if len(modified.Props) > 0 {
			if b, err := json.Marshal(modified.Props); err == nil {
				resp.ModifiedPropsJSON = b
			}
		}
	}
	return resp, nil
}

func (a *Adapter) ReceiveReplicaEvent(_ context.Context, ev *sdk.ReplicaEvent) error {
	a.plugin.OnPluginClusterEvent(&mmplugin.Context{}, model.PluginClusterEvent{
		Id:   ev.Topic,
		Data: ev.Payload,
	})
	return nil
}

func (a *Adapter) GenerateSupportData(_ context.Context) (*sdk.SupportDataResponse, error) {
	files, err := a.plugin.GenerateSupportData(&mmplugin.Context{})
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

func (a *Adapter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.plugin.ServeHTTP(&mmplugin.Context{}, w, r)
}
