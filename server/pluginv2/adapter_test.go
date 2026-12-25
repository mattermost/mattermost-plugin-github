// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginv2

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/mattermost/mattermost-plugin-github/server/plugin"

	"github.com/mattermost/mattermost/server/public/model"
	sdk "github.com/mattermost/mattermost/server/public/pluginv2"
	pb "github.com/mattermost/mattermost/server/public/pluginv2/proto/v2"
	sdktest "github.com/mattermost/mattermost/server/public/pluginv2/testing"
)

// logBuffer collects the plugin's log while the plugin still writes to it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestPluginV2_Startup_Hooks_Command_And_HTTP(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	t.Setenv("PLUGIN_BUNDLE_DIR", repoRoot)

	fg, err := sdktest.NewFakeGateway()
	require.NoError(t, err)
	t.Cleanup(func() { _ = fg.Close() })
	fg.SetPluginConfig(map[string]any{
		"GitHubOAuthClientID":         "test-client-id",
		"GitHubOAuthClientSecret":     "test-client-secret",
		"WebhookSecret":               "test-webhook-secret",
		"EncryptionKey":               "12345678901234567890123456789012",
		"EnableCodePreview":           "disable",
		"UsePreregisteredApplication": true,
	})
	fg.SiteConfig = &pb.SiteConfigResponse{SiteUrl: "https://mm.example.com", ChimeraOauthProxyUrl: "https://oauth.example.com"}
	fg.License = &pb.LicenseResponse{Licensed: false}
	fg.ServerVersion = "12.0.0"

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	gs := grpc.NewServer()
	pb.RegisterCoreGatewayServiceServer(gs, fg)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(func() {
		gs.Stop()
		_ = lis.Close()
	})

	udsPath := sdk.SocketPathForPlugin(t.TempDir(), "github")
	logs := &logBuffer{}
	adapter := NewAdapter()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan *sdk.Runtime, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- sdk.Run(ctx, adapter, sdk.WithRunConfig(sdk.RunConfig{
			PluginID:     plugin.Manifest.Id,
			Mode:         sdk.ModeLocal,
			SocketPath:   udsPath,
			ProbeAddr:    "disabled",
			GatewayURL:   "http://" + lis.Addr().String(),
			DrainTimeout: 2 * time.Second,
			Logger:       slog.New(slog.NewTextHandler(logs, nil)),
			OnReady:      func(rt *sdk.Runtime) { readyCh <- rt },
		}))
	}()

	select {
	case <-readyCh:
	case err := <-errCh:
		t.Fatalf("sdk.Run failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for plugin ready")
	}

	require.NotEmpty(t, fg.CallsFor("EnsureBotUser"))
	require.NotEmpty(t, fg.CallsFor("SetProfileImage"))
	require.Contains(t, fg.Commands, ":github")
	require.Equal(t, "github", fg.Commands[":github"].GetTrigger())

	cli := sdk.NewUDSClient(udsPath)
	defer func() { _ = cli.Close() }()

	ready, err := cli.CheckReady(context.Background())
	require.NoError(t, err)
	require.True(t, ready)

	cmdResp, err := cli.ExecuteCommand(context.Background(), &sdk.ExecuteCommandRequest{
		UserID: "user-1", ChannelID: "chan-1", TeamID: "team-1",
		Command: "/github help", SiteURL: "https://mm.example.com", TriggerID: "trig-1",
	})
	require.NoError(t, err)
	require.NotNil(t, cmdResp)

	msgResp, err := cli.MessageWillBePosted(context.Background(), &sdk.MessageHookRequest{
		PostID: "post-1", ChannelID: "chan-1", UserID: "user-1",
		Message: "plain message with no github link",
	})
	require.NoError(t, err)
	require.Empty(t, msgResp.RejectReason)
	require.Empty(t, msgResp.ModifiedMessage)

	for _, eventType := range []string{"ReactionHasBeenAdded", "ReactionHasBeenRemoved"} {
		payload, marshalErr := json.Marshal(&model.Reaction{UserId: "user-1", PostId: eventType, EmojiName: "+1"})
		require.NoError(t, marshalErr)
		evResp, evErr := cli.DeliverEvent(context.Background(), &sdk.DeliverEventRequest{EventType: eventType, PayloadJSON: payload})
		require.NoError(t, evErr)
		require.True(t, evResp.Ack, evResp.ErrorMessage)
	}
	require.Len(t, fg.CallsFor("GetPost"), 2)

	evResp, err := cli.DeliverEvent(context.Background(), &sdk.DeliverEventRequest{EventType: "ReactionHasBeenAdded", PayloadJSON: []byte("null")})
	require.NoError(t, err)
	require.False(t, evResp.Ack)

	// The plugin logs a topic it does not know, which shows that the event reached it.
	require.NoError(t, cli.ReceiveReplicaEvent(context.Background(), &sdk.ReplicaEvent{Topic: "probe"}))
	require.NoError(t, cli.ReceiveReplicaEvent(context.Background(), &sdk.ReplicaEvent{Topic: "oauth-complete", Payload: []byte(`{"UserID":"user-1"}`)}))
	require.Contains(t, logs.String(), "id=probe")
	require.NotContains(t, logs.String(), "id=oauth-complete")

	supResp, err := cli.GenerateSupportData(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, supResp.Filename)
	require.NotEmpty(t, supResp.Content)

	unauthResp, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{Method: http.MethodPost, Path: "/api/v1/user"})
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, unauthResp.StatusCode)

	connResp, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{Method: http.MethodGet, Path: "/api/v1/connected", UserID: "user-1"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, connResp.StatusCode)
	require.Contains(t, string(connResp.Body), `"connected":false`)

	// The pre-registered application uses the proxy URL that Core reports.
	oauthResp, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{Method: http.MethodGet, Path: "/oauth/connect", UserID: "user-1"})
	require.NoError(t, err)
	require.Equal(t, http.StatusFound, oauthResp.StatusCode)
	require.Contains(t, http.Header(oauthResp.Headers).Get("Location"), "https://oauth.example.com/v1/github/plugin-github/oauth/authorize")

	webhookResp, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{
		Method:  http.MethodPost,
		Path:    "/webhook",
		Headers: map[string][]string{"X-GitHub-Event": {"ping"}, "X-Hub-Signature-256": {"sha256=invalid"}},
		Body:    []byte(`{"zen":"test"}`),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, webhookResp.StatusCode)

	// OnInstall starts the setup wizard only while OAuth is not configured.
	require.NoError(t, cli.OnInstall(context.Background(), &sdk.LifecycleRequest{UserID: "admin-1"}))
	require.Empty(t, fg.CallsFor("CreatePost"))
	fg.SetPluginConfig(map[string]any{"WebhookSecret": "test-webhook-secret", "EncryptionKey": "12345678901234567890123456789012"})
	require.NoError(t, adapter.OnConfigurationChange(context.Background()))
	require.NoError(t, cli.OnInstall(context.Background(), &sdk.LifecycleRequest{UserID: "admin-1"}))
	require.NotEmpty(t, fg.CallsFor("CreatePost"))

	// Graceful shutdown (SIGTERM/cancel) must not invoke OnDeactivate.
	cancel()
	require.NoError(t, <-errCh)
	adapter.mu.Lock()
	deactivatedOnShutdown := adapter.deactivated
	adapter.mu.Unlock()
	require.False(t, deactivatedOnShutdown, "OnShutdown must not call OnDeactivate")

	// Explicit deactivation still works.
	require.NoError(t, adapter.OnDeactivate(context.Background()))
}

func TestPluginV2_GetBundlePath(t *testing.T) {
	api := NewAdapter().ensureAPI()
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

func TestPluginV2_StartsWithASettingOfTheWrongType(t *testing.T) {
	bundleDir, err := filepath.Abs("../..")
	require.NoError(t, err)
	t.Setenv("MM_PLUGIN_BUNDLE_DIR", bundleDir)

	// Core sends the defaults of the manifest, and the default of ReviewTargetDays is a string.
	config := map[string]any{}
	for _, setting := range plugin.Manifest.SettingsSchema.Settings {
		if setting.Default != nil {
			config[strings.ToLower(setting.Key)] = setting.Default
		}
	}
	require.Equal(t, "0", config["reviewtargetdays"])
	config["webhooksecret"] = "test-webhook-secret"
	config["encryptionkey"] = "12345678901234567890123456789012"

	fg, err := sdktest.NewFakeGateway()
	require.NoError(t, err)
	t.Cleanup(func() { _ = fg.Close() })
	fg.SetPluginConfig(config)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	gs := grpc.NewServer()
	pb.RegisterCoreGatewayServiceServer(gs, fg)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	logs := &logBuffer{}
	adapter := NewAdapter()
	adapter.SetRuntime(&sdk.Runtime{Gateway: sdk.NewInsecureGatewayClient(lis.Addr().String()), Logger: slog.New(slog.NewTextHandler(logs, nil))})
	require.NoError(t, adapter.OnConfigurationChange(context.Background()))
	require.NoError(t, adapter.OnActivate(context.Background()))
	t.Cleanup(func() { _ = adapter.OnDeactivate(context.Background()) })
	require.Contains(t, logs.String(), "setting=reviewtargetdays")

	var got plugin.Configuration
	require.NoError(t, adapter.ensureAPI().LoadPluginConfiguration(&got))
	require.Zero(t, got.ReviewTargetDays)
	require.Equal(t, "test-webhook-secret", got.WebhookSecret)
	require.Equal(t, "12345678901234567890123456789012", got.EncryptionKey)
	require.Equal(t, "calendar", got.ReviewTargetDayType)
	require.True(t, got.EnableLeftSidebar)
}
