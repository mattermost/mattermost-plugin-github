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

	"github.com/mattermost/mattermost-plugin-github/server/plugin"

	"github.com/mattermost/mattermost/server/public/model"
	mmplugin "github.com/mattermost/mattermost/server/public/plugin"
	sdk "github.com/mattermost/mattermost/server/public/pluginv2"
	"github.com/mattermost/mattermost/server/public/pluginv2/compat"
)

// IsV2Mode returns true when Plugin v2 environment variables are present.
func IsV2Mode() bool {
	return os.Getenv("MM_PLUGIN_MODE") != "" ||
		os.Getenv("MM_PLUGIN_SOCKET_PATH") != "" ||
		os.Getenv("MM_PLUGIN_TLS_DIR") != ""
}

// Adapter wires the GitHub Plugin to the native Plugin v2 Go SDK.
type Adapter struct {
	sdk.BasePlugin

	plugin *plugin.Plugin

	mu          sync.Mutex
	api         *compatBridge
	deactivated bool
}

func NewAdapter() *Adapter {
	return &Adapter{plugin: plugin.NewPlugin()}
}

func (a *Adapter) ensureAPI() *compatBridge {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.api == nil {
		pluginID := a.PluginID()
		if pluginID == "" {
			pluginID = plugin.Manifest.Id
		}
		logger := a.Logger()
		if logger == nil {
			logger = slog.Default()
		}
		a.api = &compatBridge{c: compat.New(a.Gateway()), pluginID: pluginID, logger: logger}
		a.plugin.SetAPI(a.api)
		a.plugin.GetChimeraURL = a.api.chimeraURL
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
	a.mu.Lock()
	a.deactivated = true
	a.mu.Unlock()
	return a.plugin.OnDeactivate()
}

// OnShutdown handles graceful process termination (SIGTERM/SIGINT) without invoking OnDeactivate.
func (a *Adapter) OnShutdown(_ context.Context) error { return nil }

func (a *Adapter) ExecuteCommand(_ context.Context, req *sdk.ExecuteCommandRequest) (*sdk.ExecuteCommandResponse, error) {
	ctx := &mmplugin.Context{
		SessionId: req.SessionID, RequestId: req.RequestID,
		IPAddress: req.SourceIP, UserAgent: req.UserAgent,
	}
	args := &model.CommandArgs{
		UserId: req.UserID, ChannelId: req.ChannelID, TeamId: req.TeamID,
		RootId: req.RootID, Command: req.Command, SiteURL: req.SiteURL, TriggerId: req.TriggerID,
	}
	resp, appErr := a.plugin.ExecuteCommand(ctx, args)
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

func (a *Adapter) MessageWillBePosted(_ context.Context, req *sdk.MessageHookRequest) (*sdk.MessageHookResponse, error) {
	post := &model.Post{
		Id: req.PostID, ChannelId: req.ChannelID, UserId: req.UserID,
		Message: req.Message, Type: req.Type, RootId: req.RootID, FileIds: req.FileIDs,
		Props: decodeProps(req.PropsJSON, req.Props),
	}
	modified, reject := a.plugin.MessageWillBePosted(&mmplugin.Context{SessionId: req.SessionID}, post)
	resp := &sdk.MessageHookResponse{RejectReason: reject}
	if modified != nil {
		if modified.Message != req.Message {
			resp.ModifiedMessage = modified.Message
		}
		if len(modified.FileIds) > 0 {
			resp.ModifiedFileIDs = modified.FileIds
		}
		if len(modified.Props) > 0 {
			resp.ModifiedPropsJSON = encodeProps(modified.Props)
		}
	}
	return resp, nil
}

func (a *Adapter) OnInstall(_ context.Context, req *sdk.LifecycleRequest) error {
	return a.plugin.OnInstall(&mmplugin.Context{}, model.OnInstallEvent{UserId: req.UserID})
}

// ReceiveReplicaEvent also receives the events this replica sent. The brokers ignore the repeat.
func (a *Adapter) ReceiveReplicaEvent(_ context.Context, ev *sdk.ReplicaEvent) error {
	a.plugin.OnPluginClusterEvent(&mmplugin.Context{}, model.PluginClusterEvent{Id: ev.Topic, Data: ev.Payload})
	return nil
}

// DeliverEvent receives every asynchronous hook. Core names the event after the hook.
func (a *Adapter) DeliverEvent(_ context.Context, req *sdk.DeliverEventRequest) (*sdk.DeliverEventResponse, error) {
	var handle func(*mmplugin.Context, *model.Reaction)
	switch req.EventType {
	case "ReactionHasBeenAdded":
		handle = a.plugin.ReactionHasBeenAdded
	case "ReactionHasBeenRemoved":
		handle = a.plugin.ReactionHasBeenRemoved
	default:
		return &sdk.DeliverEventResponse{Ack: true}, nil
	}
	var reaction *model.Reaction
	if err := json.Unmarshal(req.PayloadJSON, &reaction); err != nil {
		return &sdk.DeliverEventResponse{Ack: false, ErrorMessage: err.Error()}, nil
	}
	if reaction == nil {
		return &sdk.DeliverEventResponse{Ack: false, ErrorMessage: req.EventType + " has no reaction"}, nil
	}
	handle(&mmplugin.Context{}, reaction)
	return &sdk.DeliverEventResponse{Ack: true}, nil
}

func (a *Adapter) GenerateSupportData(_ context.Context) (*sdk.SupportDataResponse, error) {
	files, err := a.plugin.GenerateSupportData(&mmplugin.Context{})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return &sdk.SupportDataResponse{}, nil
	}
	return &sdk.SupportDataResponse{Filename: files[0].Filename, Content: files[0].Body}, nil
}

func (a *Adapter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	end := a.ensureAPI().tokens.begin(r.Header.Get("Mattermost-User-Id"), r.Header.Get(sdk.ActorTokenHeader))
	defer end()
	a.plugin.ServeHTTP(&mmplugin.Context{}, w, r)
}

// compatBridge adapts *compat.API to Mattermost's plugin.API so existing plugin logic runs unmodified.
type compatBridge struct {
	mmplugin.API

	c        *compat.API
	pluginID string
	logger   *slog.Logger
	tokens   actorTokens
}

func (b *compatBridge) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), compat.DefaultTimeout)
}

func toAppErr(where string, err error) *model.AppError {
	if err == nil {
		return nil
	}
	return model.NewAppError(where, "pluginv2.gateway.error", nil, err.Error(), http.StatusInternalServerError)
}

func (b *compatBridge) LoadPluginConfiguration(dest any) error {
	ctx, cancel := b.ctx()
	defer cancel()
	cfgMap, err := b.c.Gateway().GetOwnPluginConfig(ctx, b.pluginID)
	if err != nil || len(cfgMap) == 0 {
		return err
	}
	raw, err := json.Marshal(cfgMap)
	if err != nil {
		return err
	}
	// A v1 plugin also starts with the other settings when one has the wrong type.
	err = json.Unmarshal(raw, dest)
	if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		b.logger.Error("A setting has the wrong type and is ignored", "setting", typeErr.Field, "error", typeErr.Error())
		return nil
	}
	return err
}

func (b *compatBridge) SavePluginConfig(config map[string]any) *model.AppError {
	ctx, cancel := b.ctx()
	defer cancel()
	return toAppErr("SavePluginConfig", b.c.Gateway().SavePluginConfig(ctx, config))
}

func (b *compatBridge) GetConfig() *model.Config {
	cfg := &model.Config{}
	cfg.SetDefaults()
	sc, err := b.c.GetConfig()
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

func (b *compatBridge) chimeraURL() string {
	sc, err := b.c.GetConfig()
	if err != nil || sc == nil {
		b.logger.Warn("GetConfig failed", "error", err)
		return ""
	}
	return sc.ChimeraOAuthProxyURL
}

func (b *compatBridge) GetLicense() *model.License {
	ctx, cancel := b.ctx()
	defer cancel()
	lic, err := b.c.Gateway().GetLicense(ctx)
	if err != nil || lic == nil || !lic.Licensed {
		return nil
	}
	out := &model.License{Id: lic.ID, SkuShortName: lic.SkuShortName, Features: &model.Features{}}
	if len(lic.FeaturesJSON) > 0 {
		_ = json.Unmarshal(lic.FeaturesJSON, out.Features)
	}
	return out
}

func (b *compatBridge) GetServerVersion() string {
	ver, _ := b.c.GetServerVersion()
	return ver
}

func (b *compatBridge) GetBundlePath() (string, error) {
	// The Operator sets MM_PLUGIN_BUNDLE_DIR for a native plugin with a mounted bundle.
	for _, name := range []string{"MM_PLUGIN_BUNDLE_DIR", "PLUGIN_BUNDLE_DIR"} {
		if dir := os.Getenv(name); dir != "" {
			return dir, nil
		}
	}
	return os.Getwd()
}

func (b *compatBridge) EnsureBotUser(bot *model.Bot) (string, error) {
	ctx, cancel := b.ctx()
	defer cancel()
	return b.c.Gateway().EnsureBotUser(ctx, &sdk.EnsureBotUserRequest{
		Username: bot.Username, DisplayName: bot.DisplayName, Description: bot.Description,
	})
}

func (b *compatBridge) SetProfileImage(userID string, data []byte) *model.AppError {
	ctx, cancel := b.ctx()
	defer cancel()
	return toAppErr("SetProfileImage", b.c.Gateway().SetProfileImage(ctx, userID, data))
}

func (b *compatBridge) RegisterCommand(command *model.Command) error {
	ctx, cancel := b.ctx()
	defer cancel()
	var acJSON json.RawMessage
	if command.AutocompleteData != nil {
		acJSON, _ = json.Marshal(command.AutocompleteData)
	}
	return b.c.Gateway().RegisterCommand(ctx, &sdk.CommandRegistration{
		TeamID: command.TeamId, Trigger: command.Trigger, DisplayName: command.DisplayName,
		Description: command.Description, AutoComplete: command.AutoComplete,
		AutoCompleteDesc: command.AutoCompleteDesc, AutoCompleteHint: command.AutoCompleteHint,
		AutocompleteDataJSON: acJSON, AutocompleteIconData: command.AutocompleteIconData,
		IconURL: command.IconURL, Username: command.Username,
	})
}

func (b *compatBridge) GetUser(userID string) (*model.User, *model.AppError) {
	u, err := b.c.GetUser(userID)
	return toModelUser(u), toAppErr("GetUser", err)
}

func (b *compatBridge) GetUserByUsername(username string) (*model.User, *model.AppError) {
	ctx, cancel := b.ctx()
	defer cancel()
	u, err := b.c.Gateway().GetUserByUsername(ctx, "", username)
	return toModelUser(u), toAppErr("GetUserByUsername", err)
}

func (b *compatBridge) UpdateUser(user *model.User) (*model.User, *model.AppError) {
	ctx, cancel := b.ctx()
	defer cancel()
	u, err := b.c.Gateway().UpdateUser(ctx, "", &sdk.User{
		ID: user.Id, Username: user.Username, Email: user.Email,
		FirstName: user.FirstName, LastName: user.LastName, Nickname: user.Nickname,
		Roles: user.Roles, IsBot: user.IsBot, DeleteAt: user.DeleteAt,
		Props: user.Props, Locale: user.Locale,
	})
	return toModelUser(u), toAppErr("UpdateUser", err)
}

func (b *compatBridge) GetChannel(channelID string) (*model.Channel, *model.AppError) {
	ch, err := b.c.GetChannel(channelID)
	return toModelChannel(ch), toAppErr("GetChannel", err)
}

func (b *compatBridge) GetDirectChannel(userID1, userID2 string) (*model.Channel, *model.AppError) {
	ctx, cancel := b.ctx()
	defer cancel()
	ch, err := b.c.Gateway().GetDirectChannel(ctx, "", userID1, userID2)
	return toModelChannel(ch), toAppErr("GetDirectChannel", err)
}

func (b *compatBridge) HasPermissionToChannel(userID, channelID string, permission *model.Permission) bool {
	if permission == nil {
		return false
	}
	ctx, cancel := b.ctx()
	defer cancel()
	allowed, err := b.c.Gateway().HasPermissionToChannel(ctx, "", userID, channelID, permission.Id)
	return err == nil && allowed
}

func (b *compatBridge) GetPost(postID string) (*model.Post, *model.AppError) {
	ctx, cancel := b.ctx()
	defer cancel()
	p, err := b.c.Gateway().GetPost(ctx, "", postID)
	return toModelPost(p), toAppErr("GetPost", err)
}

func (b *compatBridge) CreatePost(post *model.Post) (*model.Post, *model.AppError) {
	ctx, cancel := b.ctx()
	defer cancel()
	p, err := b.c.Gateway().CreatePost(ctx, b.tokens.get(post.UserId), &sdk.CreatePostRequest{
		ChannelID: post.ChannelId, UserID: post.UserId, Message: post.Message,
		Type: post.Type, RootID: post.RootId, FileIDs: post.FileIds,
		PropsJSON: encodeProps(post.Props), CreateAt: post.CreateAt,
	})
	return toModelPost(p), toAppErr("CreatePost", err)
}

func (b *compatBridge) UpdatePost(post *model.Post) (*model.Post, *model.AppError) {
	ctx, cancel := b.ctx()
	defer cancel()
	p, err := b.c.Gateway().UpdatePost(ctx, "", &sdk.UpdatePostRequest{
		ID: post.Id, ChannelID: post.ChannelId, UserID: post.UserId, Message: post.Message,
		Type: post.Type, RootID: post.RootId, FileIDs: post.FileIds, PropsJSON: encodeProps(post.Props),
	})
	return toModelPost(p), toAppErr("UpdatePost", err)
}

func (b *compatBridge) SendEphemeralPost(userID string, post *model.Post) *model.Post {
	ctx, cancel := b.ctx()
	defer cancel()
	sent, err := b.c.Gateway().SendEphemeralPost(ctx, "", &sdk.SendEphemeralPostRequest{
		UserID: userID, ChannelID: post.ChannelId, Message: post.Message,
		Type: post.Type, RootID: post.RootId, PropsJSON: encodeProps(post.Props),
	})
	if err != nil {
		b.logger.Warn("SendEphemeralPost failed", "error", err)
		return nil
	}
	return toModelPost(sent)
}

func (b *compatBridge) OpenInteractiveDialog(dialog model.OpenDialogRequest) *model.AppError {
	ctx, cancel := b.ctx()
	defer cancel()
	raw, err := json.Marshal(dialog)
	if err != nil {
		return toAppErr("OpenInteractiveDialog", err)
	}
	return toAppErr("OpenInteractiveDialog", b.c.Gateway().OpenInteractiveDialog(ctx, "", raw))
}

func (b *compatBridge) PublishWebSocketEvent(event string, payload map[string]any, broadcast *model.WebsocketBroadcast) {
	ctx, cancel := b.ctx()
	defer cancel()
	req := &sdk.PublishWebSocketEventRequest{Event: event, PayloadJSON: encodeProps(payload)}
	if broadcast != nil {
		req.UserID, req.ChannelID, req.TeamID, req.OmitUsers = broadcast.UserId, broadcast.ChannelId, broadcast.TeamId, broadcast.OmitUsers
	}
	if err := b.c.Gateway().PublishWebSocketEvent(ctx, req); err != nil {
		b.logger.Warn("PublishWebSocketEvent failed", "event", event, "error", err)
	}
}

func (b *compatBridge) PublishPluginClusterEvent(ev model.PluginClusterEvent, _ model.PluginClusterEventSendOptions) error {
	ctx, cancel := b.ctx()
	defer cancel()
	return b.c.Gateway().BroadcastReplicaEvent(ctx, ev.Id, ev.Data)
}

func (b *compatBridge) LogAuditRec(rec *model.AuditRecord) {
	if rec == nil {
		return
	}
	ctx, cancel := b.ctx()
	defer cancel()
	if raw, err := json.Marshal(rec); err == nil {
		if err := b.c.Gateway().LogAuditRec(ctx, raw); err != nil {
			b.logger.Warn("LogAuditRec RPC failed", "error", err)
		}
	}
}

func (b *compatBridge) KVGet(key string) ([]byte, *model.AppError) {
	val, err := b.c.KVGet(key)
	return val, toAppErr("KVGet", err)
}

func (b *compatBridge) KVSet(key string, value []byte) *model.AppError {
	return toAppErr("KVSet", b.c.KVSet(key, value))
}

func (b *compatBridge) KVSetWithOptions(key string, value []byte, options model.PluginKVSetOptions) (bool, *model.AppError) {
	ctx, cancel := b.ctx()
	defer cancel()
	if options.Atomic {
		ok, err := b.c.Gateway().KVCompareAndSet(ctx, &sdk.KVCompareAndSetRequest{
			Key: key, HasOldValue: options.OldValue != nil, OldValue: options.OldValue,
			DeleteOnMatch: value == nil, NewValue: value, TTLSeconds: options.ExpireInSeconds,
		})
		return ok, toAppErr("KVSetWithOptions", err)
	}
	if value == nil {
		return true, toAppErr("KVSetWithOptions", b.c.Gateway().KVDelete(ctx, key))
	}
	return true, toAppErr("KVSetWithOptions", b.c.Gateway().KVSet(ctx, key, value, options.ExpireInSeconds))
}

func (b *compatBridge) KVDelete(key string) *model.AppError {
	ctx, cancel := b.ctx()
	defer cancel()
	return toAppErr("KVDelete", b.c.Gateway().KVDelete(ctx, key))
}

func (b *compatBridge) KVList(page, count int) ([]string, *model.AppError) {
	ctx, cancel := b.ctx()
	defer cancel()
	keys, err := b.c.Gateway().KVList(ctx, "", page, count)
	return keys, toAppErr("KVList", err)
}

func (b *compatBridge) LogDebug(msg string, kv ...any) { b.logger.Debug(msg, kv...) }
func (b *compatBridge) LogInfo(msg string, kv ...any)  { b.logger.Info(msg, kv...) }
func (b *compatBridge) LogWarn(msg string, kv ...any)  { b.logger.Warn(msg, kv...) }
func (b *compatBridge) LogError(msg string, kv ...any) { b.logger.Error(msg, kv...) }

func toModelUser(u *sdk.User) *model.User {
	if u == nil {
		return nil
	}
	return &model.User{
		Id: u.ID, Username: u.Username, Email: u.Email, FirstName: u.FirstName,
		LastName: u.LastName, Nickname: u.Nickname, Roles: u.Roles, IsBot: u.IsBot,
		DeleteAt: u.DeleteAt, Props: u.Props, Locale: u.Locale,
	}
}

func toModelChannel(ch *sdk.Channel) *model.Channel {
	if ch == nil {
		return nil
	}
	return &model.Channel{
		Id: ch.ID, TeamId: ch.TeamID, Type: model.ChannelType(ch.Type),
		Name: ch.Name, DisplayName: ch.DisplayName, Header: ch.Header,
		Purpose: ch.Purpose, DeleteAt: ch.DeleteAt,
	}
}

func toModelPost(p *sdk.Post) *model.Post {
	if p == nil {
		return nil
	}
	return &model.Post{
		Id: p.ID, ChannelId: p.ChannelID, UserId: p.UserID, Message: p.Message,
		Type: p.Type, RootId: p.RootID, FileIds: p.FileIDs, CreateAt: p.CreateAt,
		UpdateAt: p.UpdateAt, DeleteAt: p.DeleteAt, Props: decodeProps(p.PropsJSON, p.Props),
	}
}

func encodeProps(props map[string]any) json.RawMessage {
	if len(props) == 0 {
		return nil
	}
	b, _ := json.Marshal(props)
	return b
}

func decodeProps(raw json.RawMessage, flat map[string]string) model.StringInterface {
	if len(raw) > 0 {
		var props model.StringInterface
		if err := json.Unmarshal(raw, &props); err == nil {
			return props
		}
	}
	if len(flat) == 0 {
		return nil
	}
	props := make(model.StringInterface, len(flat))
	for k, v := range flat {
		props[k] = v
	}
	return props
}
