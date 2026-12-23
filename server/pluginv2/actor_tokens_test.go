// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginv2

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost-plugin-github/server/plugin"

	sdk "github.com/mattermost/mattermost/server/public/pluginv2"
	pb "github.com/mattermost/mattermost/server/public/pluginv2/proto/v2"
	sdktest "github.com/mattermost/mattermost/server/public/pluginv2/testing"
)

const testEncryptionKey = "12345678901234567890123456789012"

func encryptForTest(t *testing.T, text string) string {
	t.Helper()
	block, err := aes.NewCipher([]byte(testEncryptionKey))
	require.NoError(t, err)
	padding := aes.BlockSize - len(text)%aes.BlockSize
	msg := append([]byte(text), bytes.Repeat([]byte{byte(padding)}, padding)...)
	out := make([]byte, aes.BlockSize+len(msg))
	cipher.NewCFBEncrypter(block, out[:aes.BlockSize]).XORKeyStream(out[aes.BlockSize:], msg) //nolint:staticcheck // the plugin stores tokens in this format
	return base64.URLEncoding.EncodeToString(out)
}

func TestPluginV2_PostsAsTheUserWithTheActorToken(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	t.Setenv("PLUGIN_BUNDLE_DIR", repoRoot)

	githubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"html_url":"https://github.example.com/o/r/issues/1#issuecomment-1"}`))
	}))
	t.Cleanup(githubServer.Close)

	fg, err := sdktest.NewFakeGateway()
	require.NoError(t, err)
	t.Cleanup(func() { _ = fg.Close() })
	fg.SetPluginConfig(map[string]any{
		"GitHubOAuthClientID": "id", "GitHubOAuthClientSecret": "secret", "WebhookSecret": "secret",
		"EncryptionKey": testEncryptionKey, "EnableCodePreview": "disable",
		"EnterpriseBaseURL": githubServer.URL, "EnterpriseUploadURL": githubServer.URL,
	})
	fg.SiteConfig = &pb.SiteConfigResponse{SiteUrl: "https://mm.example.com"}
	fg.ServerVersion = "12.0.0"
	fg.Users["user-1"] = &pb.UserResponse{Id: "user-1", Username: "alice"}
	fg.Posts["post-1"] = &pb.PostResponse{Id: "post-1", ChannelId: "chan-1", UserId: "user-1", Message: "hello"}

	adapter := NewAdapter()
	adapter.SetRuntime(&sdk.Runtime{Gateway: fg.Client(), Logger: slog.New(slog.DiscardHandler)})
	ctx := context.Background()
	require.NoError(t, adapter.OnConfigurationChange(ctx))
	require.NoError(t, adapter.OnActivate(ctx))
	t.Cleanup(func() { _ = adapter.OnDeactivate(ctx) })

	info, err := json.Marshal(&plugin.GitHubUserInfo{
		UserID: "user-1", GitHubUsername: "alice", Settings: &plugin.UserSettings{},
		Token: &oauth2.Token{AccessToken: encryptForTest(t, "token")},
	})
	require.NoError(t, err)
	require.NoError(t, fg.Client().KVSet(ctx, "user-1_githubtoken", info, 0))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/createissuecomment",
		strings.NewReader(`{"post_id":"post-1","owner":"o","repo":"r","number":1,"comment":"hi"}`))
	req.Header.Set("Mattermost-User-Id", "user-1")
	req.Header.Set(sdk.ActorTokenHeader, "token-of-user-1")
	w := httptest.NewRecorder()
	adapter.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	posts := fg.CallsFor("CreatePost")
	require.NotEmpty(t, posts)
	post := posts[len(posts)-1]
	require.Equal(t, "user-1", post.Request.(*pb.CreatePostRequest).GetUserId())
	require.Equal(t, "token-of-user-1", post.ActorToken)
	require.Empty(t, adapter.ensureAPI().tokens.get("user-1"), "the token must not outlive the request")
}

func TestActorTokens_ParallelRequests(t *testing.T) {
	var tokens actorTokens
	endFirst := tokens.begin("user-1", "first")
	endSecond := tokens.begin("user-1", "second")
	endFirst()
	require.Equal(t, "second", tokens.get("user-1"))
	require.Empty(t, tokens.get("bot-1"))
	endSecond()
	require.Empty(t, tokens.get("user-1"))
}
