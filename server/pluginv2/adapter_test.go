// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginv2

import (
	"bytes"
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

	"github.com/mattermost/mattermost-plugin-github/server/plugin"

	"github.com/mattermost/mattermost/server/platform/services/pluginv2/sdk"
	pb "github.com/mattermost/mattermost/server/platform/services/pluginv2/sdk/proto/v2"
)

type mockGitHubGateway struct {
	pb.UnimplementedCoreGatewayServiceServer

	mu         sync.Mutex
	kv         map[string][]byte
	commands   []string
	botEnsured bool
	profileSet bool
	configMap  map[string]any
}

func newMockGitHubGateway() *mockGitHubGateway {
	return &mockGitHubGateway{
		kv: make(map[string][]byte),
		configMap: map[string]any{
			"GitHubOAuthClientID":     "test-client-id",
			"GitHubOAuthClientSecret": "test-client-secret",
			"WebhookSecret":           "test-webhook-secret",
			"EncryptionKey":           "12345678901234567890123456789012",
			"EnableCodePreview":       "disable",
		},
	}
}

func (m *mockGitHubGateway) GetOwnPluginConfig(_ context.Context, _ *pb.GetOwnPluginConfigRequest) (*pb.GetOwnPluginConfigResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := json.Marshal(m.configMap)
	return &pb.GetOwnPluginConfigResponse{ConfigJson: raw}, nil
}

func (m *mockGitHubGateway) SavePluginConfig(_ context.Context, req *pb.SavePluginConfigRequest) (*pb.EmptyResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var cfg map[string]any
	if err := json.Unmarshal(req.GetConfigJson(), &cfg); err == nil {
		m.configMap = cfg
	}
	return &pb.EmptyResponse{}, nil
}

func (m *mockGitHubGateway) GetConfig(_ context.Context, _ *pb.EmptyRequest) (*pb.SiteConfigResponse, error) {
	return &pb.SiteConfigResponse{
		SiteUrl: "https://mm.example.com",
	}, nil
}

func (m *mockGitHubGateway) GetServerVersion(_ context.Context, _ *pb.EmptyRequest) (*pb.ServerVersionResponse, error) {
	return &pb.ServerVersionResponse{Version: "12.0.0"}, nil
}

func (m *mockGitHubGateway) GetLicense(_ context.Context, _ *pb.EmptyRequest) (*pb.LicenseResponse, error) {
	return &pb.LicenseResponse{Licensed: false}, nil
}

func (m *mockGitHubGateway) EnsureBotUser(_ context.Context, _ *pb.EnsureBotUserRequest) (*pb.EnsureBotUserResponse, error) {
	m.mu.Lock()
	m.botEnsured = true
	m.mu.Unlock()
	return &pb.EnsureBotUserResponse{BotUserId: "bot-github"}, nil
}

func (m *mockGitHubGateway) SetProfileImage(_ context.Context, _ *pb.SetProfileImageRequest) (*pb.EmptyResponse, error) {
	m.mu.Lock()
	m.profileSet = true
	m.mu.Unlock()
	return &pb.EmptyResponse{}, nil
}

func (m *mockGitHubGateway) RegisterCommand(_ context.Context, req *pb.CommandRegistration) (*pb.EmptyResponse, error) {
	m.mu.Lock()
	m.commands = append(m.commands, req.GetTrigger())
	m.mu.Unlock()
	return &pb.EmptyResponse{}, nil
}

func (m *mockGitHubGateway) SendEphemeralPost(_ context.Context, req *pb.SendEphemeralPostRequest) (*pb.PostResponse, error) {
	return &pb.PostResponse{
		Id:        "eph-1",
		ChannelId: req.GetChannelId(),
		UserId:    req.GetUserId(),
		Message:   req.GetMessage(),
	}, nil
}

func (m *mockGitHubGateway) KVGet(_ context.Context, req *pb.KVGetRequest) (*pb.KVGetResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.kv[req.GetKey()]
	return &pb.KVGetResponse{Value: v, Found: ok}, nil
}

func (m *mockGitHubGateway) KVSet(_ context.Context, req *pb.KVSetRequest) (*pb.EmptyResponse, error) {
	m.mu.Lock()
	cp := make([]byte, len(req.GetValue()))
	copy(cp, req.GetValue())
	m.kv[req.GetKey()] = cp
	m.mu.Unlock()
	return &pb.EmptyResponse{}, nil
}

func (m *mockGitHubGateway) KVCompareAndSet(_ context.Context, req *pb.KVCompareAndSetRequest) (*pb.KVCompareAndSetResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, exists := m.kv[req.GetKey()]
	if !req.GetHasOldValue() {
		if exists {
			return &pb.KVCompareAndSetResponse{Swapped: false}, nil
		}
	} else if !exists || !bytes.Equal(cur, req.GetOldValue()) {
		return &pb.KVCompareAndSetResponse{Swapped: false}, nil
	}
	if req.GetDeleteOnMatch() {
		delete(m.kv, req.GetKey())
	} else {
		cp := make([]byte, len(req.GetNewValue()))
		copy(cp, req.GetNewValue())
		m.kv[req.GetKey()] = cp
	}
	return &pb.KVCompareAndSetResponse{Swapped: true}, nil
}

func (m *mockGitHubGateway) KVDelete(_ context.Context, req *pb.KVDeleteRequest) (*pb.EmptyResponse, error) {
	m.mu.Lock()
	delete(m.kv, req.GetKey())
	m.mu.Unlock()
	return &pb.EmptyResponse{}, nil
}

func (m *mockGitHubGateway) KVList(_ context.Context, _ *pb.KVListRequest) (*pb.KVListResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.kv))
	for k := range m.kv {
		keys = append(keys, k)
	}
	return &pb.KVListResponse{Keys: keys}, nil
}

func startMockGitHubGateway(t *testing.T, gw *mockGitHubGateway) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	gs := grpc.NewServer()
	pb.RegisterCoreGatewayServiceServer(gs, gw)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(func() {
		gs.Stop()
		_ = lis.Close()
	})
	return lis.Addr().String()
}

func TestPluginV2_Startup_Hooks_Command_And_HTTP(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	t.Setenv("PLUGIN_BUNDLE_DIR", repoRoot)

	gw := newMockGitHubGateway()
	gwAddr := startMockGitHubGateway(t, gw)
	udsPath := sdk.SocketPathForPlugin(t.TempDir(), "github")

	adapter := NewAdapter()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan *sdk.Runtime, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- sdk.Run(ctx, adapter,
			sdk.WithRunConfig(sdk.RunConfig{
				PluginID:     plugin.Manifest.Id,
				Mode:         sdk.ModeLocal,
				SocketPath:   udsPath,
				ProbeAddr:    "disabled",
				GatewayURL:   "http://" + gwAddr,
				DrainTimeout: 2 * time.Second,
				Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
				OnReady:      func(rt *sdk.Runtime) { readyCh <- rt },
			}),
		)
	}()

	select {
	case <-readyCh:
	case err := <-errCh:
		t.Fatalf("sdk.Run failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for plugin ready")
	}

	gw.mu.Lock()
	require.True(t, gw.botEnsured)
	require.True(t, gw.profileSet)
	require.Contains(t, gw.commands, "github")
	gw.mu.Unlock()

	cli := sdk.NewUDSClient(udsPath)
	defer func() { _ = cli.Close() }()

	ready, err := cli.CheckReady(context.Background())
	require.NoError(t, err)
	require.True(t, ready)

	// 1. ExecuteCommand (/github help)
	cmdResp, err := cli.ExecuteCommand(context.Background(), &sdk.ExecuteCommandRequest{
		UserID:    "user-1",
		ChannelID: "chan-1",
		TeamID:    "team-1",
		Command:   "/github help",
		SiteURL:   "https://mm.example.com",
	})
	require.NoError(t, err)
	require.NotNil(t, cmdResp)

	// 2. MessageWillBePosted hook dispatch
	msgResp, err := cli.MessageWillBePosted(context.Background(), &sdk.MessageHookRequest{
		PostID:    "post-1",
		ChannelID: "chan-1",
		UserID:    "user-1",
		Message:   "plain message with no github link",
	})
	require.NoError(t, err)
	require.Empty(t, msgResp.RejectReason)
	require.Empty(t, msgResp.ModifiedMessage)

	// 3. ReceiveReplicaEvent hook dispatch
	err = cli.ReceiveReplicaEvent(context.Background(), &sdk.ReplicaEvent{
		Topic:   "oauth-complete",
		Payload: []byte(`{"user_id":"user-1"}`),
	})
	require.NoError(t, err)

	// 4. GenerateSupportData hook dispatch
	supResp, err := cli.GenerateSupportData(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, supResp.Filename)
	require.NotEmpty(t, supResp.Content)

	// 5. ServeHTTP: unauthenticated POST /api/v1/user -> 401; GET /api/v1/connected -> 200; invalid webhook signature -> 401
	unauthResp, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{
		Method: http.MethodPost,
		Path:   "/api/v1/user",
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, unauthResp.StatusCode)

	connResp, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{
		Method: http.MethodGet,
		Path:   "/api/v1/connected",
		UserID: "user-1",
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, connResp.StatusCode)
	require.Contains(t, string(connResp.Body), `"connected":false`)

	webhookResp, err := cli.ProxyHTTP(context.Background(), &sdk.HTTPProxyRequest{
		Method: http.MethodPost,
		Path:   "/webhook",
		Headers: map[string][]string{
			"X-GitHub-Event":      {"ping"},
			"X-Hub-Signature-256": {"sha256=invalid"},
		},
		Body: []byte(`{"zen":"test"}`),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, webhookResp.StatusCode)

	require.Empty(t, adapter.ensureAPI().MissingRPCs())

	cancel()
	require.NoError(t, <-errCh)
}
