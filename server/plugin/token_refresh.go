// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
)

const githubTokenRefreshWindow = 5 * time.Minute

var (
	errGitHubReauthorizationRequired = errors.New("GitHub authorization expired; reconnect using /github connect")
	errGitHubConnectionChanged       = errors.New("GitHub connection changed; retry the request")
)

// githubUserTransport caches credentials until renewal is due or GitHub rejects
// them. Renewal happens only when a request needs a token, never on a timer.
// It never retries a GitHub mutation.
type githubUserTransport struct {
	plugin   *Plugin
	userID   string
	username string
	base     http.RoundTripper
	origins  map[string]bool
	mu       sync.Mutex
	token    *oauth2.Token
}

func (t *githubUserTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.origins[req.URL.Scheme+"://"+req.URL.Host] {
		// Archive downloads can redirect away from the configured API origin.
		unsigned := req.Clone(req.Context())
		unsigned.Header.Del("Authorization")
		return t.base.RoundTrip(unsigned)
	}
	token, err := t.currentToken(req.Context())
	if err != nil {
		return nil, err
	}
	authorized := req.Clone(req.Context())
	token.SetAuthHeader(authorized)
	response, err := t.base.RoundTrip(authorized)
	if response != nil && response.StatusCode == http.StatusUnauthorized {
		t.mu.Lock()
		if t.token != nil && t.token.AccessToken == token.AccessToken {
			t.token = nil
		}
		t.mu.Unlock()
	}
	return response, err
}

func (t *githubUserTransport) currentToken(ctx context.Context) (*oauth2.Token, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token != nil && !githubTokenNeedsRefresh(t.token) {
		return t.token, nil
	}
	token, err := t.plugin.validGitHubToken(ctx, t.userID, t.username)
	if err != nil {
		return nil, err
	}
	t.token = token
	return token, nil
}

func (p *Plugin) githubUserHTTPClient(info *GitHubUserInfo) *http.Client {
	if info.Token.RefreshToken == "" && info.Token.Expiry.IsZero() {
		return oauth2.NewClient(context.Background(), oauth2.StaticTokenSource(info.Token))
	}
	config := p.getConfiguration()
	addresses := []string{"https://api.github.com", "https://uploads.github.com"}
	if config.EnterpriseBaseURL != "" {
		addresses = []string{config.EnterpriseBaseURL}
		if config.EnterpriseUploadURL != "" {
			addresses = append(addresses, config.EnterpriseUploadURL)
		}
	} else if testOAuthServerURL != "" {
		addresses = []string{testOAuthServerURL}
	}
	origins := map[string]bool{}
	for _, address := range addresses {
		if parsed, err := url.Parse(address); err == nil && parsed.Host != "" {
			origins[parsed.Scheme+"://"+parsed.Host] = true
		}
	}
	token := *info.Token
	return &http.Client{Transport: &githubUserTransport{
		plugin:   p,
		userID:   info.UserID,
		username: info.GitHubUsername,
		base:     http.DefaultTransport,
		origins:  origins,
		token:    &token,
	}}
}

func (p *Plugin) lockGitHubToken(ctx context.Context, userID string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, errors.Wrap(err, "unable to acquire GitHub token lock")
	}
	mutex, err := cluster.NewMutex(p.API, "github_token_"+userID)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create GitHub token lock")
	}
	if err := mutex.LockWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "unable to acquire GitHub token lock")
	}
	if err := ctx.Err(); err != nil {
		mutex.Unlock()
		return nil, errors.Wrap(err, "unable to acquire GitHub token lock")
	}
	return mutex.Unlock, nil
}

func githubTokenNeedsRefresh(token *oauth2.Token) bool {
	return !token.Expiry.IsZero() && time.Until(token.Expiry) <= githubTokenRefreshWindow
}

func (p *Plugin) validGitHubToken(ctx context.Context, userID, username string) (*oauth2.Token, error) {
	info, apiErr := p.getGitHubUserInfo(userID)
	if apiErr != nil {
		return nil, apiErr
	}
	if info.GitHubUsername != username {
		return nil, errGitHubConnectionChanged
	}
	if !githubTokenNeedsRefresh(info.Token) {
		return info.Token, nil
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	unlock, err := p.lockGitHubToken(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// A different request or server may have completed the renewal while we waited.
	info, apiErr = p.getGitHubUserInfo(userID)
	if apiErr != nil {
		return nil, apiErr
	}
	if info.GitHubUsername != username {
		return nil, errGitHubConnectionChanged
	}
	if !githubTokenNeedsRefresh(info.Token) {
		return info.Token, nil
	}
	if info.Token.RefreshToken == "" {
		if info.Token.Valid() {
			return info.Token, nil
		}
		return nil, errGitHubReauthorizationRequired
	}

	conf, err := p.getOAuthConfig(info.AllowedPrivateRepos)
	if err != nil {
		return nil, errors.Wrap(err, "unable to configure GitHub token renewal")
	}
	if !p.getConfiguration().UsePreregisteredApplication {
		// GitHub documents client credentials as form parameters for this grant.
		conf.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	previous := *info.Token
	refresh := previous
	// Force renewal inside our safety window instead of oauth2's ten second window.
	refresh.Expiry = time.Now().Add(-time.Hour)
	renewCtx := context.WithValue(ctx, oauth2.HTTPClient, &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
	renewed, err := conf.TokenSource(renewCtx, &refresh).Token()
	if err != nil {
		// OAuth errors can contain response bodies and credentials. Return only a
		// fixed message and distinguish a rejected refresh token from an outage.
		var oauthErr *oauth2.RetrieveError
		if errors.As(err, &oauthErr) && (oauthErr.ErrorCode == "bad_refresh_token" || oauthErr.ErrorCode == "invalid_grant" || oauthErr.ErrorCode == "expired_token") {
			return nil, errGitHubReauthorizationRequired
		}
		p.client.Log.Warn("GitHub token renewal failed; connection retained", "user_id", userID)
		return nil, errors.New("GitHub token renewal temporarily unavailable; retry later")
	}
	if renewed.AccessToken == "" || !renewed.Valid() || renewed.Expiry.IsZero() || renewed.RefreshToken == "" {
		return nil, errors.New("GitHub token renewal returned an unusable token")
	}

	// Merge only credentials. Concurrent settings changes, reconnections and
	// disconnects must survive the network round trip and the database write.
	// Once GitHub has rotated the token, finish saving even if the request was
	// cancelled. Retry the same pair under the lock without another OAuth grant.
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
	defer saveCancel()
	if err := p.saveRenewedGitHubToken(saveCtx, info, &previous, renewed); err != nil {
		p.client.Log.Warn("Unable to persist renewed GitHub credentials", "user_id", userID, "error", err.Error())
		return nil, err
	}
	p.client.Log.Info("GitHub OAuth token renewed", "user_id", userID, "expires_at", renewed.Expiry.UTC().Format(time.RFC3339))
	return renewed, nil
}

// saveRenewedGitHubToken must run while holding the user's token lock. A bounded
// retry handles transient storage failures without exchanging the old pair again.
func (p *Plugin) saveRenewedGitHubToken(ctx context.Context, info *GitHubUserInfo, previous, renewed *oauth2.Token) error {
	delay := 100 * time.Millisecond
	for {
		err := p.store.SetAtomicWithRetries(info.UserID+githubTokenKey, func(oldValue []byte) (any, error) {
			var current *GitHubUserInfo
			if decodeErr := json.Unmarshal(oldValue, &current); decodeErr != nil || current == nil {
				return nil, errGitHubConnectionChanged
			}
			if decryptErr := decryptGitHubUserInfo(current, p.getConfiguration().EncryptionKey); decryptErr != nil {
				return nil, errors.Wrap(decryptErr, "unable to read GitHub credentials during renewal")
			}
			if current.GitHubUsername != info.GitHubUsername {
				return nil, errGitHubConnectionChanged
			}
			// A write can commit even when its acknowledgement is lost.
			if current.Token.AccessToken == renewed.AccessToken && current.Token.RefreshToken == renewed.RefreshToken {
				return oldValue, nil
			}
			if current.Token.AccessToken != previous.AccessToken || current.Token.RefreshToken != previous.RefreshToken {
				return nil, errGitHubConnectionChanged
			}
			current.Token = renewed
			return encryptGitHubUserInfo(current, p.getConfiguration().EncryptionKey)
		})
		if err == nil || errors.Is(err, errGitHubConnectionChanged) {
			return err
		}
		p.client.Log.Warn("Retrying GitHub credential persistence", "user_id", info.UserID, "error", err.Error())
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Wrap(err, "unable to save renewed GitHub credentials")
		case <-timer.C:
		}
		delay = min(2*delay, 2*time.Second)
	}
}

// encryptGitHubUserInfo copies credentials so persistence never changes the
// plaintext token that an active request is using.
func encryptGitHubUserInfo(info *GitHubUserInfo, key string) (*GitHubUserInfo, error) {
	if info == nil || info.Token == nil {
		return nil, errors.New("missing GitHub credentials")
	}
	stored := *info
	token := *info.Token
	stored.Token = &token
	var err error
	token.AccessToken, err = encrypt([]byte(key), token.AccessToken)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encrypt GitHub access token")
	}
	stored.RefreshTokenEncrypted = token.RefreshToken != ""
	if stored.RefreshTokenEncrypted {
		token.RefreshToken, err = encrypt([]byte(key), token.RefreshToken)
		if err != nil {
			return nil, errors.Wrap(err, "unable to encrypt GitHub refresh token")
		}
	}
	return &stored, nil
}

func decryptGitHubUserInfo(info *GitHubUserInfo, key string) error {
	if info == nil || info.Token == nil || info.Token.AccessToken == "" {
		return errors.New("missing GitHub credentials")
	}
	access, err := decrypt([]byte(key), info.Token.AccessToken)
	if err != nil {
		return errors.Wrap(err, "unable to decrypt GitHub access token")
	}
	refresh := info.Token.RefreshToken
	if info.RefreshTokenEncrypted && refresh != "" {
		refresh, err = decrypt([]byte(key), refresh)
		if err != nil {
			return errors.Wrap(err, "unable to decrypt GitHub refresh token")
		}
	}
	info.Token.AccessToken = access
	info.Token.RefreshToken = refresh
	info.RefreshTokenEncrypted = false
	return nil
}

// updateGitHubUserPreferences preserves the latest credential pair when the
// caller loaded its user information before a concurrent renewal completed.
func (p *Plugin) updateGitHubUserPreferences(info *GitHubUserInfo, update func(*GitHubUserInfo)) error {
	return p.store.SetAtomicWithRetries(info.UserID+githubTokenKey, func(oldValue []byte) (any, error) {
		var current *GitHubUserInfo
		if err := json.Unmarshal(oldValue, &current); err != nil || current == nil || current.GitHubUsername != info.GitHubUsername {
			return nil, errGitHubConnectionChanged
		}
		update(current)
		return current, nil
	})
}

// encryptStoredGitHubRefreshTokens also migrates accounts that never make another
// GitHub request. It is idempotent, so activation can retry an interrupted scan.
func (p *Plugin) encryptStoredGitHubRefreshTokens() error {
	mutex, err := cluster.NewMutex(p.API, reEncryptMutexKey)
	if err != nil {
		return errors.Wrap(err, "unable to create refresh token migration lock")
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	if err := mutex.LockWithContext(ctx); err != nil {
		return errors.Wrap(err, "unable to acquire refresh token migration lock")
	}
	defer mutex.Unlock()
	for page := 0; ; page++ {
		keys, err := p.store.ListKeys(page, keysPerPage, pluginapi.WithChecker(func(key string) (bool, error) {
			return strings.HasSuffix(key, githubTokenKey), nil
		}))
		if err != nil {
			return errors.Wrap(err, "unable to list refresh tokens for encryption")
		}
		for _, key := range keys {
			if err := p.encryptStoredGitHubRefreshToken(key); err != nil {
				return err
			}
		}
		if len(keys) < keysPerPage {
			return nil
		}
	}
}

func (p *Plugin) encryptStoredGitHubRefreshToken(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	unlock, err := p.lockGitHubToken(ctx, strings.TrimSuffix(key, githubTokenKey))
	if err != nil {
		return err
	}
	defer unlock()
	return p.store.SetAtomicWithRetries(key, func(oldValue []byte) (any, error) {
		if len(oldValue) == 0 {
			return nil, nil
		}
		var info *GitHubUserInfo
		if err := json.Unmarshal(oldValue, &info); err != nil {
			return nil, errors.Wrap(err, "unable to decode stored GitHub credentials")
		}
		if info == nil || info.Token == nil || info.Token.RefreshToken == "" || info.RefreshTokenEncrypted {
			return oldValue, nil
		}
		key := p.getConfiguration().EncryptionKey
		// A configuration change may be waiting for the migration lock. Verify
		// the active key before writing credentials that must share one key.
		if _, err := decrypt([]byte(key), info.Token.AccessToken); err != nil {
			return nil, errors.Wrap(err, "unable to verify encryption key for stored GitHub credentials")
		}
		refresh, err := encrypt([]byte(key), info.Token.RefreshToken)
		if err != nil {
			return nil, errors.Wrap(err, "unable to encrypt stored GitHub refresh token")
		}
		info.Token.RefreshToken = refresh
		info.RefreshTokenEncrypted = true
		return info, nil
	})
}
