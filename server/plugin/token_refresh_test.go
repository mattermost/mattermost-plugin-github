// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// Exercise the real plugin KV service and cluster mutex against atomic storage.
type tokenTestAPI struct {
	plugintest.API
	mu           sync.Mutex
	values       map[string][]byte
	posts        int
	failWrite    bool
	failedWrites int
	reads        int
	lockAttempts chan struct{}
	beforeRead   func(string)
	beforeWrite  func(string, []byte, model.PluginKVSetOptions)
	afterWrite   func(string, []byte) *model.AppError
}

func newTokenTestAPI(t *testing.T) *tokenTestAPI {
	t.Helper()
	api := &tokenTestAPI{values: map[string][]byte{}}
	api.Test(t)
	return api
}

func (a *tokenTestAPI) KVList(page, perPage int) ([]string, *model.AppError) {
	a.mu.Lock()
	defer a.mu.Unlock()
	keys := make([]string, 0, len(a.values))
	for key := range a.values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	start := min(page*perPage, len(keys))
	return keys[start:min(start+perPage, len(keys))], nil
}

func (a *tokenTestAPI) KVGet(key string) ([]byte, *model.AppError) {
	if a.beforeRead != nil {
		a.beforeRead(key)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reads++
	return bytes.Clone(a.values[key]), nil
}

func (a *tokenTestAPI) KVSetWithOptions(key string, value []byte, options model.PluginKVSetOptions) (bool, *model.AppError) {
	if a.beforeWrite != nil {
		a.beforeWrite(key, value, options)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lockAttempts != nil && strings.HasPrefix(key, "mutex_github_token_") && value != nil {
		select {
		case a.lockAttempts <- struct{}{}:
		default:
		}
	}
	if (a.failWrite || a.failedWrites > 0) && strings.HasSuffix(key, githubTokenKey) {
		a.failedWrites--
		return false, &model.AppError{Message: "storage unavailable"}
	}
	if options.Atomic && !bytes.Equal(a.values[key], options.OldValue) {
		return false, nil
	}
	if value == nil {
		delete(a.values, key)
	} else {
		a.values[key] = bytes.Clone(value)
	}
	if a.afterWrite != nil {
		if err := a.afterWrite(key, value); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (a *tokenTestAPI) LogInfo(string, ...any)  {}
func (a *tokenTestAPI) LogWarn(string, ...any)  {}
func (a *tokenTestAPI) LogError(string, ...any) {}
func (a *tokenTestAPI) LogDebug(string, ...any) {}
func (a *tokenTestAPI) GetUser(id string) (*model.User, *model.AppError) {
	return &model.User{Id: id, Props: model.StringMap{}}, nil
}
func (a *tokenTestAPI) PublishWebSocketEvent(string, map[string]any, *model.WebsocketBroadcast) {}
func (a *tokenTestAPI) GetDirectChannel(string, string) (*model.Channel, *model.AppError) {
	return &model.Channel{Id: "channel"}, nil
}

func (a *tokenTestAPI) CreatePost(post *model.Post) (*model.Post, *model.AppError) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.posts++
	return post.Clone(), nil
}

func newTokenTestPlugin(api *tokenTestAPI, baseURL string) *Plugin {
	p := NewPlugin()
	p.SetAPI(api)
	p.client = pluginapi.NewClient(api, nil)
	p.store = &p.client.KV
	p.setConfiguration(&Configuration{
		EncryptionKey: testNewKey, EnterpriseBaseURL: baseURL, EnterpriseUploadURL: baseURL,
		GitHubOAuthClientID: "client", GitHubOAuthClientSecret: "secret", EnablePrivateRepo: true,
	})
	return p
}

func tokenTestUser() *GitHubUserInfo {
	return &GitHubUserInfo{
		UserID: "user", GitHubUsername: "owner", AllowedPrivateRepos: true,
		Token:    &oauth2.Token{AccessToken: "oldAccess", RefreshToken: "oldRefresh", TokenType: "bearer", Expiry: time.Now().Add(-time.Minute)},
		Settings: &UserSettings{Notifications: true}, MM34646ResetTokenDone: true,
	}
}

func tokenTestServer(t *testing.T, refresh func(http.ResponseWriter, *http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login/oauth/access_token" {
			assert.Equal(t, http.MethodPost, r.Method)
			assert.NoError(t, r.ParseForm())
			assert.Equal(t, "refresh_token", r.Form.Get("grant_type"))
			assert.Equal(t, "client", r.Form.Get("client_id"))
			assert.Equal(t, "secret", r.Form.Get("client_secret"))
			refresh(w, r)
			return
		}
		assert.Equal(t, "Bearer newAccess", r.Header.Get("Authorization"))
		if r.URL.Path == "/api/graphql" {
			_, _ = io.WriteString(w, `{"data":{}}`)
		} else {
			_, _ = io.WriteString(w, `{"login":"owner"}`)
		}
	}))
}

func writeRenewedToken(w http.ResponseWriter) {
	_, _ = io.WriteString(w, `{"access_token":"newAccess","refresh_token":"newRefresh","token_type":"bearer","expires_in":28800}`)
}

func TestTokenRefreshConcurrentClientsAndRestart(t *testing.T) {
	var renewals atomic.Int32
	srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "oldRefresh", r.Form.Get("refresh_token"))
		renewals.Add(1)
		writeRenewedToken(w)
	})
	defer srv.Close()
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, srv.URL)
	other := newTokenTestPlugin(api, srv.URL)
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			instance := p
			if i%2 == 0 {
				instance = other
			}
			user, _, err := instance.githubConnectUser(context.Background(), info).Users.Get(context.Background(), "")
			assert.NoError(t, err)
			if user != nil {
				assert.Equal(t, "owner", user.GetLogin())
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, renewals.Load())
	stored, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.Equal(t, "newRefresh", stored.Token.RefreshToken)
	require.True(t, stored.Token.Expiry.After(time.Now().Add(7*time.Hour)))
	require.True(t, stored.AllowedPrivateRepos)
	// An old client and a new plugin process both read the persisted replacement.
	restarted := newTokenTestPlugin(api, srv.URL)
	_, _, err := restarted.githubConnectUser(context.Background(), info).Users.Get(context.Background(), "")
	require.NoError(t, err)
	_, _, _, err = restarted.graphQLConnect(info).GetLHSData(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, renewals.Load())
	raw, _ := api.KVGet(info.UserID + githubTokenKey)
	require.NotContains(t, string(raw), "newAccess")
	require.NotContains(t, string(raw), "newRefresh")
	require.Equal(t, "oldAccess", info.Token.AccessToken)
	require.Equal(t, "oldRefresh", info.Token.RefreshToken)
}

func TestTokenRefreshEarlyAndLegacyCredentials(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expiry  time.Time
		refresh bool
		want    int32
	}{
		{"expired", time.Now().Add(-time.Minute), true, 1},
		{"within safety window", time.Now().Add(4 * time.Minute), true, 1},
		{"still valid", time.Now().Add(time.Hour), true, 0},
		{"no expiry", time.Time{}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var renewals atomic.Int32
			srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				renewals.Add(1)
				writeRenewedToken(w)
			})
			defer srv.Close()
			api := newTokenTestAPI(t)
			p := newTokenTestPlugin(api, srv.URL)
			info := tokenTestUser()
			info.Token.Expiry = tc.expiry
			if !tc.refresh {
				info.Token.RefreshToken = ""
			}
			// Existing installations stored the refresh token as plaintext.
			legacy, err := encryptGitHubUserInfo(info, testNewKey)
			require.NoError(t, err)
			legacy.Token.RefreshToken = info.Token.RefreshToken
			legacy.RefreshTokenEncrypted = false
			_, err = p.store.Set(info.UserID+githubTokenKey, legacy)
			require.NoError(t, err)
			_, err = p.validGitHubToken(context.Background(), info.UserID, info.GitHubUsername)
			require.NoError(t, err)
			require.Equal(t, tc.want, renewals.Load())
		})
	}
}

func TestTokenRefreshFailureKeepsConnectionAndHidesCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		reauth bool
	}{
		{"outage", 503, `{"error":"temporarily_unavailable","error_description":"oldRefresh secret 401 Bad credentials"}`, false},
		{"rate limit", 429, `{"error":"slow_down"}`, false},
		{"client configuration", 401, `{"error":"incorrect_client_credentials","error_description":"secret"}`, false},
		{"rejected refresh", 200, `{"error":"bad_refresh_token","error_description":"oldRefresh"}`, true},
		{"invalid grant", 400, `{"error":"invalid_grant"}`, true},
		{"malformed reply", 200, `{"token_type":"bearer"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			defer srv.Close()
			api := newTokenTestAPI(t)
			p := newTokenTestPlugin(api, srv.URL)
			info := tokenTestUser()
			require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
			_, _, err := p.githubConnectUser(context.Background(), info).Users.Get(context.Background(), "")
			require.Error(t, err)
			require.Equal(t, tc.reauth, isGitHubAuthFailure(err))
			require.NotContains(t, err.Error(), "oldRefresh")
			require.NotContains(t, err.Error(), "secret")
			stored, apiErr := p.getGitHubUserInfo(info.UserID)
			require.Nil(t, apiErr)
			require.Equal(t, "oldRefresh", stored.Token.RefreshToken)
		})
	}
}

func TestTokenRefreshPreservesConcurrentPreferences(t *testing.T) {
	started := make(chan struct{})
	proceed := make(chan struct{})
	srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-proceed
		writeRenewedToken(w)
	})
	defer srv.Close()
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, srv.URL)
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	result := make(chan error, 1)
	go func() {
		_, err := p.validGitHubToken(context.Background(), info.UserID, info.GitHubUsername)
		result <- err
	}()
	<-started
	require.NoError(t, p.updateGitHubUserPreferences(info, func(current *GitHubUserInfo) { current.LastToDoPostAt = 123 }))
	close(proceed)
	require.NoError(t, <-result)
	// A second update carries stale credentials after renewal has completed.
	require.NoError(t, p.updateGitHubUserPreferences(info, func(current *GitHubUserInfo) { current.Settings.Notifications = false }))
	stored, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.EqualValues(t, 123, stored.LastToDoPostAt)
	require.False(t, stored.Settings.Notifications)
	require.Equal(t, "newAccess", stored.Token.AccessToken)
	require.Equal(t, "newRefresh", stored.Token.RefreshToken)
}

func TestTokenRefreshStorageFailureStopsAtDeadline(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	api.failWrite = true
	renewed := &oauth2.Token{AccessToken: "newAccess", RefreshToken: "newRefresh", Expiry: time.Now().Add(time.Hour)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := p.saveRenewedGitHubToken(ctx, info, info.Token, renewed)
	require.ErrorContains(t, err, "unable to save renewed GitHub credentials")
	require.ErrorContains(t, err, "storage unavailable")
	require.False(t, isGitHubAuthFailure(err))
}

func TestTokenRefreshAuthFailureDoesNotDeleteNewCredentials(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	old := tokenTestUser()
	current := tokenTestUser()
	current.Token.AccessToken = "newAccess"
	require.NoError(t, p.storeGitHubUserInfo(current, testNewKey))
	p.handleRevokedToken(old)
	stored, apiErr := p.getGitHubUserInfo(old.UserID)
	require.Nil(t, apiErr)
	require.Equal(t, "newAccess", stored.Token.AccessToken)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { p.handleRevokedToken(current) })
	}
	wg.Wait()
	_, apiErr = p.getGitHubUserInfo(old.UserID)
	require.Equal(t, apiErrorIDNotConnected, apiErr.ID)
	require.Equal(t, 1, api.posts)
}

func TestTokenRefreshEncryptionKeyRotation(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testOldKey))
	_, err := p.reEncryptUserToken(info.UserID+githubTokenKey, testNewKey, testOldKey)
	require.NoError(t, err)
	stored, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.Equal(t, info.Token.RefreshToken, stored.Token.RefreshToken)
	raw, _ := api.KVGet(info.UserID + githubTokenKey)
	var encrypted GitHubUserInfo
	require.NoError(t, json.Unmarshal(raw, &encrypted))
	require.True(t, encrypted.RefreshTokenEncrypted)
	require.NotContains(t, string(raw), "oldRefresh")
}

func TestTokenRefreshCancelledAndChangedConnection(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.validGitHubToken(ctx, info.UserID, info.GitHubUsername)
	require.Error(t, err)
	_, err = p.validGitHubToken(context.Background(), info.UserID, "differentOwner")
	require.ErrorIs(t, err, errGitHubConnectionChanged)
	require.NoError(t, p.disconnectGitHubAccount(info.UserID))
	_, err = p.validGitHubToken(context.Background(), info.UserID, info.GitHubUsername)
	require.Error(t, err)
	require.NotContains(t, fmt.Sprint(err), "oldRefresh")
}

func TestTokenRefreshDoesNotAuthorizeRedirectDestination(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "archive")
	}))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer oldAccess", r.Header.Get("Authorization"))
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer origin.Close()
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, origin.URL)
	info := tokenTestUser()
	info.Token.Expiry = time.Now().Add(time.Hour)
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	response, err := p.githubUserHTTPClient(info).Get(origin.URL)
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "archive", string(data))
}

func TestTokenRefreshRecoversAfterOutage(t *testing.T) {
	var calls atomic.Int32
	srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"temporarily_unavailable"}`)
			return
		}
		writeRenewedToken(w)
	})
	defer srv.Close()
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, srv.URL)
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	client := p.githubConnectUser(context.Background(), info)
	_, _, err := client.Users.Get(context.Background(), "")
	require.Error(t, err)
	require.False(t, isGitHubAuthFailure(err))
	_, _, err = client.Users.Get(context.Background(), "")
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load())
}

func TestTokenRefreshWithFakeGitHubEndpoint(t *testing.T) {
	var renewals atomic.Int32
	srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		renewals.Add(1)
		writeRenewedToken(w)
	})
	defer srv.Close()
	previousURL := testOAuthServerURL
	testOAuthServerURL = srv.URL
	t.Cleanup(func() { testOAuthServerURL = previousURL })
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "")
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	_, _, err := p.githubConnectUser(context.Background(), info).Users.Get(context.Background(), "")
	require.NoError(t, err)
	_, _, _, err = p.graphQLConnect(info).GetLHSData(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, renewals.Load())
}
