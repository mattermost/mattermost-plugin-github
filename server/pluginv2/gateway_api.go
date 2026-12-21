// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginv2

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

// GatewayAPI adapts *sdk.GatewayClient to Mattermost's plugin.API interface so
// existing GitHub plugin business logic runs unmodified on Plugin v2.
type GatewayAPI struct {
	plugin.API

	client   *sdk.GatewayClient
	pluginID string
	logger   *slog.Logger

	mu          sync.Mutex
	missingRPCs map[string]int64
}

func NewGatewayAPI(client *sdk.GatewayClient, pluginID string, logger *slog.Logger) *GatewayAPI {
	if logger == nil {
		logger = slog.Default()
	}
	return &GatewayAPI{
		client:      client,
		pluginID:    pluginID,
		logger:      logger,
		missingRPCs: make(map[string]int64),
	}
}

func (g *GatewayAPI) recordMissing(method string) {
	g.mu.Lock()
	g.missingRPCs[method]++
	g.mu.Unlock()
}

// MissingRPCs returns a snapshot of any v1 plugin.API calls that lack a Gateway v2 RPC.
func (g *GatewayAPI) MissingRPCs() map[string]int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]int64, len(g.missingRPCs))
	for k, v := range g.missingRPCs {
		out[k] = v
	}
	return out
}

func (g *GatewayAPI) rpcCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), gatewayRPCTimeout)
}

func appErr(where string, err error) *model.AppError {
	if err == nil {
		return nil
	}
	return model.NewAppError(where, "pluginv2.gateway.error", nil, err.Error(), http.StatusInternalServerError)
}

// --- Configuration & System ---

func (g *GatewayAPI) LoadPluginConfiguration(dest any) error {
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

func (g *GatewayAPI) SavePluginConfig(config map[string]any) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("GatewayAPI.SavePluginConfig", g.client.SavePluginConfig(ctx, config))
}

func (g *GatewayAPI) GetConfig() *model.Config {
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
	if sc.ChimeraOAuthProxyURL != "" {
		cfg.PluginSettings.ChimeraOAuthProxyURL = model.NewPointer(sc.ChimeraOAuthProxyURL)
	}
	return cfg
}

func (g *GatewayAPI) GetLicense() *model.License {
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

func (g *GatewayAPI) GetServerVersion() string {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ver, err := g.client.GetServerVersion(ctx)
	if err != nil {
		return ""
	}
	return ver
}

func (g *GatewayAPI) GetBundlePath() (string, error) {
	if dir := os.Getenv("PLUGIN_BUNDLE_DIR"); dir != "" {
		return dir, nil
	}
	return os.Getwd()
}

// --- Bots & Commands ---

func (g *GatewayAPI) EnsureBotUser(bot *model.Bot) (string, error) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return g.client.EnsureBotUser(ctx, &sdk.EnsureBotUserRequest{
		Username:    bot.Username,
		DisplayName: bot.DisplayName,
		Description: bot.Description,
	})
}

func (g *GatewayAPI) SetProfileImage(userID string, data []byte) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("GatewayAPI.SetProfileImage", g.client.SetProfileImage(ctx, userID, data))
}

func (g *GatewayAPI) RegisterCommand(command *model.Command) error {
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

func (g *GatewayAPI) UnregisterCommand(teamID, trigger string) error {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return g.client.UnregisterCommand(ctx, teamID, trigger)
}

// --- Users, Channels, Teams, Permissions ---

func (g *GatewayAPI) GetUser(userID string) (*model.User, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	u, err := g.client.GetUser(ctx, "", userID)
	if err != nil {
		return nil, appErr("GatewayAPI.GetUser", err)
	}
	return sdkUserToModel(u), nil
}

func (g *GatewayAPI) GetUserByUsername(username string) (*model.User, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	u, err := g.client.GetUserByUsername(ctx, "", username)
	if err != nil {
		return nil, appErr("GatewayAPI.GetUserByUsername", err)
	}
	return sdkUserToModel(u), nil
}

func (g *GatewayAPI) UpdateUser(user *model.User) (*model.User, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	updated, err := g.client.UpdateUser(ctx, "", &sdk.User{
		ID:        user.Id,
		Username:  user.Username,
		Email:     user.Email,
		FirstName: user.FirstName,
		LastName:  user.LastName,
		Nickname:  user.Nickname,
		Roles:     user.Roles,
		IsBot:     user.IsBot,
		DeleteAt:  user.DeleteAt,
		Props:     user.Props,
		Locale:    user.Locale,
	})
	if err != nil {
		return nil, appErr("GatewayAPI.UpdateUser", err)
	}
	return sdkUserToModel(updated), nil
}

func (g *GatewayAPI) GetChannel(channelID string) (*model.Channel, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ch, err := g.client.GetChannel(ctx, "", channelID)
	if err != nil {
		return nil, appErr("GatewayAPI.GetChannel", err)
	}
	return sdkChannelToModel(ch), nil
}

func (g *GatewayAPI) GetChannelMember(channelID, userID string) (*model.ChannelMember, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	cm, err := g.client.GetChannelMember(ctx, "", channelID, userID)
	if err != nil {
		return nil, appErr("GatewayAPI.GetChannelMember", err)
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

func (g *GatewayAPI) GetDirectChannel(userID1, userID2 string) (*model.Channel, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ch, err := g.client.GetDirectChannel(ctx, "", userID1, userID2)
	if err != nil {
		return nil, appErr("GatewayAPI.GetDirectChannel", err)
	}
	return sdkChannelToModel(ch), nil
}

func (g *GatewayAPI) GetChannelsForTeamForUser(teamID, userID string, includeDeleted bool) ([]*model.Channel, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	chs, err := g.client.GetChannelsForTeamForUser(ctx, "", teamID, userID, includeDeleted)
	if err != nil {
		return nil, appErr("GatewayAPI.GetChannelsForTeamForUser", err)
	}
	out := make([]*model.Channel, 0, len(chs))
	for _, ch := range chs {
		out = append(out, sdkChannelToModel(ch))
	}
	return out, nil
}

func (g *GatewayAPI) GetTeam(teamID string) (*model.Team, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	tm, err := g.client.GetTeam(ctx, "", teamID)
	if err != nil {
		return nil, appErr("GatewayAPI.GetTeam", err)
	}
	return &model.Team{
		Id:          tm.ID,
		Name:        tm.Name,
		DisplayName: tm.DisplayName,
		Type:        tm.Type,
		DeleteAt:    tm.DeleteAt,
	}, nil
}

func (g *GatewayAPI) GetTeamsForUser(userID string) ([]*model.Team, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	tms, err := g.client.GetTeamsForUser(ctx, "", userID)
	if err != nil {
		return nil, appErr("GatewayAPI.GetTeamsForUser", err)
	}
	out := make([]*model.Team, 0, len(tms))
	for _, tm := range tms {
		out = append(out, &model.Team{
			Id:          tm.ID,
			Name:        tm.Name,
			DisplayName: tm.DisplayName,
			Type:        tm.Type,
			DeleteAt:    tm.DeleteAt,
		})
	}
	return out, nil
}

func (g *GatewayAPI) HasPermissionToChannel(userID, channelID string, permission *model.Permission) bool {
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

func (g *GatewayAPI) HasPermissionToTeam(userID, teamID string, permission *model.Permission) bool {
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

// --- Posts, Dialogs, WebSocket, Cluster, Audit ---

func (g *GatewayAPI) GetPost(postID string) (*model.Post, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	p, err := g.client.GetPost(ctx, "", postID)
	if err != nil {
		return nil, appErr("GatewayAPI.GetPost", err)
	}
	return sdkPostToModel(p), nil
}

func (g *GatewayAPI) CreatePost(post *model.Post) (*model.Post, *model.AppError) {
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
		return nil, appErr("GatewayAPI.CreatePost", err)
	}
	return sdkPostToModel(created), nil
}

func (g *GatewayAPI) UpdatePost(post *model.Post) (*model.Post, *model.AppError) {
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
		return nil, appErr("GatewayAPI.UpdatePost", err)
	}
	return sdkPostToModel(updated), nil
}

func (g *GatewayAPI) DeletePost(postID string) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("GatewayAPI.DeletePost", g.client.DeletePost(ctx, "", postID))
}

func (g *GatewayAPI) SendEphemeralPost(userID string, post *model.Post) *model.Post {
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

func (g *GatewayAPI) OpenInteractiveDialog(dialog model.OpenDialogRequest) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	raw, err := json.Marshal(dialog)
	if err != nil {
		return appErr("GatewayAPI.OpenInteractiveDialog", err)
	}
	return appErr("GatewayAPI.OpenInteractiveDialog", g.client.OpenInteractiveDialog(ctx, "", raw))
}

func (g *GatewayAPI) PublishWebSocketEvent(event string, payload map[string]any, broadcast *model.WebsocketBroadcast) {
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

func (g *GatewayAPI) PublishPluginClusterEvent(ev model.PluginClusterEvent, _ model.PluginClusterEventSendOptions) error {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return g.client.BroadcastReplicaEvent(ctx, ev.Id, ev.Data)
}

func (g *GatewayAPI) LogAuditRec(rec *model.AuditRecord) {
	if rec == nil {
		return
	}
	ctx, cancel := g.rpcCtx()
	defer cancel()

	raw, err := json.Marshal(rec)
	if err != nil {
		g.logger.Warn("LogAuditRec marshal failed", "error", err)
		return
	}
	if err := g.client.LogAuditRec(ctx, raw); err != nil {
		g.logger.Warn("LogAuditRec RPC failed", "error", err)
	}
}

// --- KV Store ---

func (g *GatewayAPI) KVGet(key string) ([]byte, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	val, found, err := g.client.KVGet(ctx, key)
	if err != nil {
		return nil, appErr("GatewayAPI.KVGet", err)
	}
	if !found {
		return nil, nil
	}
	return val, nil
}

func (g *GatewayAPI) KVSet(key string, value []byte) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("GatewayAPI.KVSet", g.client.KVSet(ctx, key, value, 0))
}

func (g *GatewayAPI) KVSetWithExpiry(key string, value []byte, expireInSeconds int64) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("GatewayAPI.KVSetWithExpiry", g.client.KVSet(ctx, key, value, expireInSeconds))
}

func (g *GatewayAPI) KVCompareAndSet(key string, oldValue, newValue []byte) (bool, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ok, err := g.client.KVCompareAndSet(ctx, &sdk.KVCompareAndSetRequest{
		Key:         key,
		HasOldValue: oldValue != nil,
		OldValue:    oldValue,
		NewValue:    newValue,
	})
	if err != nil {
		return false, appErr("GatewayAPI.KVCompareAndSet", err)
	}
	return ok, nil
}

func (g *GatewayAPI) KVCompareAndDelete(key string, oldValue []byte) (bool, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	ok, err := g.client.KVCompareAndSet(ctx, &sdk.KVCompareAndSetRequest{
		Key:           key,
		HasOldValue:   oldValue != nil,
		OldValue:      oldValue,
		DeleteOnMatch: true,
	})
	if err != nil {
		return false, appErr("GatewayAPI.KVCompareAndDelete", err)
	}
	return ok, nil
}

func (g *GatewayAPI) KVSetWithOptions(key string, value []byte, options model.PluginKVSetOptions) (bool, *model.AppError) {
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
			return false, appErr("GatewayAPI.KVSetWithOptions", err)
		}
		return ok, nil
	}

	if value == nil {
		if err := g.client.KVDelete(ctx, key); err != nil {
			return false, appErr("GatewayAPI.KVSetWithOptions", err)
		}
		return true, nil
	}
	if err := g.client.KVSet(ctx, key, value, options.ExpireInSeconds); err != nil {
		return false, appErr("GatewayAPI.KVSetWithOptions", err)
	}
	return true, nil
}

func (g *GatewayAPI) KVDelete(key string) *model.AppError {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	return appErr("GatewayAPI.KVDelete", g.client.KVDelete(ctx, key))
}

func (g *GatewayAPI) KVList(page, count int) ([]string, *model.AppError) {
	ctx, cancel := g.rpcCtx()
	defer cancel()

	keys, err := g.client.KVList(ctx, "", page, count)
	if err != nil {
		return nil, appErr("GatewayAPI.KVList", err)
	}
	return keys, nil
}

// --- Local Logging ---

func (g *GatewayAPI) LogDebug(msg string, keyValuePairs ...any) { g.logger.Debug(msg, keyValuePairs...) }
func (g *GatewayAPI) LogInfo(msg string, keyValuePairs ...any)  { g.logger.Info(msg, keyValuePairs...) }
func (g *GatewayAPI) LogWarn(msg string, keyValuePairs ...any)  { g.logger.Warn(msg, keyValuePairs...) }
func (g *GatewayAPI) LogError(msg string, keyValuePairs ...any) { g.logger.Error(msg, keyValuePairs...) }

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
