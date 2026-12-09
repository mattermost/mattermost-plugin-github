// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/google/go-github/v54/github"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost/server/public/model"
)

type tokenTestRoundTripper func(*http.Request) (*http.Response, error)

func (f tokenTestRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTokenRefreshEnterpriseOrigins(t *testing.T) {
	for _, uploadURL := range []string{"", "https://uploads.enterprise.invalid"} {
		t.Run(uploadURL, func(t *testing.T) {
			api := newTokenTestAPI(t)
			p := newTokenTestPlugin(api, "https://enterprise.invalid")
			config := p.getConfiguration().Clone()
			config.EnterpriseUploadURL = uploadURL
			p.setConfiguration(config)
			info := tokenTestUser()
			info.Token.Expiry = time.Now().Add(time.Hour)
			client := p.githubUserHTTPClient(info)
			transport := client.Transport.(*githubUserTransport)
			transport.base = tokenTestRoundTripper(func(r *http.Request) (*http.Response, error) {
				origin := r.URL.Scheme + "://" + r.URL.Host
				if origin == "https://enterprise.invalid" || origin == uploadURL {
					assert.Equal(t, "Bearer oldAccess", r.Header.Get("Authorization"))
				} else {
					assert.Empty(t, r.Header.Get("Authorization"))
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
			})
			for _, origin := range []string{"https://enterprise.invalid", "https://uploads.enterprise.invalid", "https://api.github.com", "https://uploads.github.com", "https://unrelated.invalid"} {
				req, err := http.NewRequest(http.MethodGet, origin, nil)
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer oldAccess")
				response, err := client.Do(req)
				require.NoError(t, err)
				require.NoError(t, response.Body.Close())
			}
		})
	}
}

func TestTokenRefreshCachesUntilUnauthorized(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if call <= 3 {
			assert.Equal(t, "Bearer oldAccess", r.Header.Get("Authorization"))
		} else {
			assert.Equal(t, "Bearer newAccess", r.Header.Get("Authorization"))
		}
		if call == 3 {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, srv.URL)
	info := tokenTestUser()
	info.Token.Expiry = time.Now().Add(time.Hour)
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	client := p.githubUserHTTPClient(info)
	for range 2 {
		response, err := client.Post(srv.URL, "application/json", strings.NewReader(`{}`))
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
	}
	require.Zero(t, api.reads, "valid cached credentials should not read the KV store")
	current := *info
	token := *info.Token
	token.AccessToken = "newAccess"
	token.RefreshToken = "newRefresh"
	current.Token = &token
	require.NoError(t, p.storeGitHubUserInfo(&current, testNewKey))
	response, err := client.Post(srv.URL, "application/json", strings.NewReader(`{}`))
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusUnauthorized, response.StatusCode)
	require.EqualValues(t, 3, calls.Load(), "a rejected mutation must not be replayed")
	response, err = client.Get(srv.URL)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.EqualValues(t, 4, calls.Load())
	require.Equal(t, 1, api.reads, "the next request should reload the renewed credentials")
}

func TestTokenRefreshRejectsOAuthRedirects(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var leakedRequests atomic.Int32
			destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				leakedRequests.Add(1)
				writeRenewedToken(w)
			}))
			defer destination.Close()
			srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, destination.URL, status)
			})
			defer srv.Close()
			api := newTokenTestAPI(t)
			p := newTokenTestPlugin(api, srv.URL)
			info := tokenTestUser()
			require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
			_, err := p.validGitHubToken(context.Background(), info.UserID, info.GitHubUsername)
			require.Error(t, err)
			require.False(t, isGitHubAuthFailure(err))
			require.Zero(t, leakedRequests.Load())
			stored, apiErr := p.getGitHubUserInfo(info.UserID)
			require.Nil(t, apiErr)
			require.Equal(t, "oldRefresh", stored.Token.RefreshToken)
		})
	}
}

func TestTokenRefreshPersistsAfterTransientStorageFailure(t *testing.T) {
	for _, lostAcknowledgement := range []bool{false, true} {
		t.Run(map[bool]string{false: "write failure", true: "lost acknowledgement"}[lostAcknowledgement], func(t *testing.T) {
			var renewals atomic.Int32
			srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				renewals.Add(1)
				writeRenewedToken(w)
			})
			defer srv.Close()
			api := newTokenTestAPI(t)
			p := newTokenTestPlugin(api, srv.URL)
			info := tokenTestUser()
			require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
			if lostAcknowledgement {
				var failed atomic.Bool
				api.afterWrite = func(key string, _ []byte) *model.AppError {
					if strings.HasSuffix(key, githubTokenKey) && failed.CompareAndSwap(false, true) {
						return &model.AppError{Message: "lost write acknowledgement"}
					}
					return nil
				}
			} else {
				api.failedWrites = 2
			}
			_, _, err := p.githubConnectUser(context.Background(), info).Users.Get(context.Background(), "")
			require.NoError(t, err)
			// A different process must use the durable replacement without another grant.
			restarted := newTokenTestPlugin(api, srv.URL)
			_, _, err = restarted.githubConnectUser(context.Background(), info).Users.Get(context.Background(), "")
			require.NoError(t, err)
			require.EqualValues(t, 1, renewals.Load())
		})
	}
}

func TestTokenRefreshPersistenceDoesNotOverwriteAnotherConnection(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	other := tokenTestUser()
	other.Token.AccessToken = "otherAccess"
	other.Token.RefreshToken = "otherRefresh"
	require.NoError(t, p.storeGitHubUserInfo(other, testNewKey))
	renewed := &oauth2.Token{AccessToken: "newAccess", RefreshToken: "newRefresh"}
	err := p.saveRenewedGitHubToken(context.Background(), info, info.Token, renewed)
	require.ErrorIs(t, err, errGitHubConnectionChanged)
	stored, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.Equal(t, "otherRefresh", stored.Token.RefreshToken)
}

func TestTokenRefreshPersistsAfterRequestCancellation(t *testing.T) {
	srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) { writeRenewedToken(w) })
	defer srv.Close()
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, srv.URL)
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api.failedWrites = 1
	api.beforeWrite = func(key string, _ []byte, _ model.PluginKVSetOptions) {
		if key == info.UserID+githubTokenKey {
			cancel()
		}
	}
	_, err := p.validGitHubToken(ctx, info.UserID, info.GitHubUsername)
	require.NoError(t, err)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	current, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.Equal(t, "newRefresh", current.Token.RefreshToken)
}

func TestTokenMigrationLocksBeforeReading(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testOldKey))
	unlock, err := p.lockGitHubToken(context.Background(), info.UserID)
	require.NoError(t, err)
	api.mu.Lock()
	api.lockAttempts = make(chan struct{}, 1)
	api.mu.Unlock()
	var read atomic.Bool
	api.beforeRead = func(key string) {
		if key == info.UserID+githubTokenKey {
			read.Store(true)
		}
	}
	result := make(chan error, 1)
	go func() {
		_, migrateErr := p.reEncryptUserToken(info.UserID+githubTokenKey, testNewKey, testOldKey)
		result <- migrateErr
	}()
	<-api.lockAttempts
	assert.False(t, read.Load(), "migration must wait for the token lock before reading credentials")
	// Complete a renewal that already owns the lock before allowing migration.
	info.Token.AccessToken = "newAccess"
	info.Token.RefreshToken = "newRefresh"
	stored, err := encryptGitHubUserInfo(info, testOldKey)
	require.NoError(t, err)
	_, err = p.store.Set(info.UserID+githubTokenKey, stored)
	require.NoError(t, err)
	unlock()
	require.NoError(t, <-result)
	current, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.Equal(t, "newAccess", current.Token.AccessToken)
	require.Equal(t, "newRefresh", current.Token.RefreshToken)
}

func TestTokenMigrationPreservesConcurrentPreferences(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testOldKey))
	var updated atomic.Bool
	api.beforeWrite = func(key string, _ []byte, options model.PluginKVSetOptions) {
		if key == info.UserID+githubTokenKey && options.Atomic && updated.CompareAndSwap(false, true) {
			require.NoError(t, p.updateGitHubUserPreferences(info, func(current *GitHubUserInfo) { current.LastToDoPostAt = 456 }))
		}
	}
	_, err := p.reEncryptUserToken(info.UserID+githubTokenKey, testNewKey, testOldKey)
	require.NoError(t, err)
	current, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.EqualValues(t, 456, current.LastToDoPostAt)
	require.Equal(t, "oldRefresh", current.Token.RefreshToken)
}

func TestTokenMigrationEncryptsIdleAccounts(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	info.Token.Expiry = time.Time{}
	stored, err := encryptGitHubUserInfo(info, testNewKey)
	require.NoError(t, err)
	stored.Token.RefreshToken = info.Token.RefreshToken
	stored.RefreshTokenEncrypted = false
	_, err = p.store.Set(info.UserID+githubTokenKey, stored)
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, p.encryptStoredGitHubRefreshTokens())
		current, apiErr := p.getGitHubUserInfo(info.UserID)
		require.Nil(t, apiErr)
		require.Equal(t, info.Token.RefreshToken, current.Token.RefreshToken)
		raw, appErr := api.KVGet(info.UserID + githubTokenKey)
		require.Nil(t, appErr)
		require.NotContains(t, string(raw), "oldRefresh")
		var encrypted GitHubUserInfo
		require.NoError(t, json.Unmarshal(raw, &encrypted))
		require.True(t, encrypted.RefreshTokenEncrypted)
	}
}

func TestTokenMigrationDoesNotMixEncryptionKeys(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	stored, err := encryptGitHubUserInfo(info, testOldKey)
	require.NoError(t, err)
	stored.Token.RefreshToken = "oldRefresh"
	stored.RefreshTokenEncrypted = false
	_, err = p.store.Set(info.UserID+githubTokenKey, stored)
	require.NoError(t, err)
	before, appErr := api.KVGet(info.UserID + githubTokenKey)
	require.Nil(t, appErr)
	// The active configuration changed while the key rotation worker was waiting.
	require.Error(t, p.encryptStoredGitHubRefreshTokens())
	after, appErr := api.KVGet(info.UserID + githubTokenKey)
	require.Nil(t, appErr)
	require.Equal(t, before, after)
	_, err = p.reEncryptUserToken(info.UserID+githubTokenKey, testNewKey, testOldKey)
	require.NoError(t, err)
	current, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.Equal(t, "oldRefresh", current.Token.RefreshToken)
}

func TestTokenRotationEncryptsPlaintextRefreshWithCurrentAccessKey(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	stored, err := encryptGitHubUserInfo(info, testNewKey)
	require.NoError(t, err)
	stored.Token.RefreshToken = "oldRefresh"
	stored.RefreshTokenEncrypted = false
	_, err = p.store.Set(info.UserID+githubTokenKey, stored)
	require.NoError(t, err)
	_, err = p.reEncryptUserToken(info.UserID+githubTokenKey, testNewKey, testOldKey)
	require.NoError(t, err)
	current, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	require.Equal(t, "oldRefresh", current.Token.RefreshToken)
	raw, appErr := api.KVGet(info.UserID + githubTokenKey)
	require.Nil(t, appErr)
	require.NotContains(t, string(raw), "oldRefresh")
}

func TestTokenRefreshErrorsKeepDiagnosticCauses(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	unlock, err := p.lockGitHubToken(ctx, "user")
	t.Logf("cancelled lock: context error=%v, lock error=%v", ctx.Err(), err)
	if unlock != nil {
		unlock()
	}
	require.ErrorIs(t, err, context.Canceled)
	_, err = encryptGitHubUserInfo(tokenTestUser(), "invalid")
	require.ErrorContains(t, err, "invalid key size")
	require.NotContains(t, err.Error(), "oldAccess")
	require.NotContains(t, err.Error(), "oldRefresh")
}

func TestTokenDisconnectReportsStorageFailure(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	api.failWrite = true
	message := p.handleDisconnect(nil, &model.CommandArgs{UserId: info.UserID}, nil, info)
	require.Equal(t, "Unable to disconnect your GitHub account. Please try again.", message)
	_, apiErr := p.getGitHubUserInfo(info.UserID)
	require.Nil(t, apiErr)
	api.failWrite = false
	message = p.handleDisconnect(nil, &model.CommandArgs{UserId: info.UserID}, nil, info)
	require.Equal(t, "Disconnected your GitHub account.", message)
	_, apiErr = p.getGitHubUserInfo(info.UserID)
	require.Equal(t, apiErrorIDNotConnected, apiErr.ID)
}

func TestRepositoryListHandlesMissingResponse(t *testing.T) {
	api := newTokenTestAPI(t)
	p := newTokenTestPlugin(api, "https://example.invalid")
	client := github.NewClient(&http.Client{Transport: tokenTestRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("request failed before receiving a response")
	})})
	repos, status, err := p.getRepositoryListByOrg(context.Background(), tokenTestUser(), "owner", client, github.ListOptions{})
	require.Error(t, err)
	require.Nil(t, repos)
	require.Equal(t, http.StatusInternalServerError, status)
}

func TestCreateIssueHandlesRenewalFailure(t *testing.T) {
	_, _, log, logWith, _ := GetTestSetup(t)
	log.EXPECT().WithError(gomock.Any()).Return(logWith)
	logWith.EXPECT().Warnf("Failed to create issue")
	api := newTokenTestAPI(t)
	api.On("HasPermissionToChannel", "user", "channel", model.PermissionCreatePost).Return(true)
	srv := tokenTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"temporarily_unavailable"}`)
	})
	defer srv.Close()
	p := newTokenTestPlugin(api, srv.URL)
	info := tokenTestUser()
	require.NoError(t, p.storeGitHubUserInfo(info, testNewKey))
	c := &UserContext{Context: Context{Ctx: context.Background(), UserID: "user", Log: log}, GHInfo: info}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/issues", strings.NewReader(`{"title":"Issue","repo":"owner/repo","channel_id":"channel"}`))
	w := httptest.NewRecorder()
	p.createIssue(c, w, req)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Contains(t, w.Body.String(), "failed to create issue")
}
