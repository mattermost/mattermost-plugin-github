// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
)

const githubTokenRefreshWindow = 5 * time.Minute

var (
	errGitHubReauthorizationRequired = errors.New("GitHub authorization expired; reconnect using /github connect")
	errGitHubConnectionChanged       = errors.New("GitHub connection changed; retry the request")
)

// githubUserTransport obtains current credentials for every request, including
// clients retained across a token rotation. It never retries a GitHub mutation.
type githubUserTransport struct {
	plugin   *Plugin
	userID   string
	username string
	base     http.RoundTripper
	origins  map[string]bool
}

func (t *githubUserTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.origins[req.URL.Scheme+"://"+req.URL.Host] {
		// Archive downloads can redirect away from the configured API origin.
		unsigned := req.Clone(req.Context())
		unsigned.Header.Del("Authorization")
		return t.base.RoundTrip(unsigned)
	}
	token, err := t.plugin.validGitHubToken(req.Context(), t.userID, t.username)
	if err != nil {
		return nil, err
	}
	authorized := req.Clone(req.Context())
	token.SetAuthHeader(authorized)
	return t.base.RoundTrip(authorized)
}

func (p *Plugin) githubUserHTTPClient(info *GitHubUserInfo) *http.Client {
	if info.Token.RefreshToken == "" && info.Token.Expiry.IsZero() {
		return oauth2.NewClient(context.Background(), oauth2.StaticTokenSource(info.Token))
	}
	config := p.getConfiguration()
	addresses := []string{"https://api.github.com", "https://uploads.github.com"}
	if testOAuthServerURL != "" {
		addresses = []string{testOAuthServerURL}
	}
	if config.EnterpriseBaseURL != "" && config.EnterpriseUploadURL != "" {
		addresses = []string{config.EnterpriseBaseURL, config.EnterpriseUploadURL}
	} else if config.EnterpriseBaseURL != "" {
		addresses = append(addresses, config.EnterpriseBaseURL)
	}
	origins := map[string]bool{}
	for _, address := range addresses {
		if parsed, err := url.Parse(address); err == nil && parsed.Host != "" {
			origins[parsed.Scheme+"://"+parsed.Host] = true
		}
	}
	return &http.Client{Transport: &githubUserTransport{
		plugin: p, userID: info.UserID, username: info.GitHubUsername, base: http.DefaultTransport,
		origins: origins,
	}}
}

func (p *Plugin) lockGitHubToken(ctx context.Context, userID string) (func(), error) {
	mutex, err := cluster.NewMutex(p.API, "github_token_"+userID)
	if err != nil {
		return nil, errors.New("unable to create GitHub token lock")
	}
	if err := mutex.LockWithContext(ctx); err != nil {
		return nil, errors.New("unable to acquire GitHub token lock")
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
		return nil, errors.New("unable to configure GitHub token renewal")
	}
	if !p.getConfiguration().UsePreregisteredApplication {
		// GitHub documents client credentials as form parameters for this grant.
		conf.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	previous := *info.Token
	refresh := previous
	// Force renewal inside our safety window instead of oauth2's ten second window.
	refresh.Expiry = time.Now().Add(-time.Hour)
	renewed, err := conf.TokenSource(ctx, &refresh).Token()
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
	err = p.store.SetAtomicWithRetries(userID+githubTokenKey, func(oldValue []byte) (any, error) {
		var current *GitHubUserInfo
		if decodeErr := json.Unmarshal(oldValue, &current); decodeErr != nil || current == nil {
			return nil, errGitHubConnectionChanged
		}
		if decryptErr := decryptGitHubUserInfo(current, p.getConfiguration().EncryptionKey); decryptErr != nil {
			return nil, errors.New("unable to read GitHub credentials during renewal")
		}
		if current.GitHubUsername != username || current.Token.AccessToken != previous.AccessToken || current.Token.RefreshToken != previous.RefreshToken {
			return nil, errGitHubConnectionChanged
		}
		current.Token = renewed
		return encryptGitHubUserInfo(current, p.getConfiguration().EncryptionKey)
	})
	if err != nil {
		p.client.Log.Warn("Unable to persist renewed GitHub credentials", "user_id", userID)
		return nil, errors.New("unable to save renewed GitHub credentials; retry later")
	}
	p.client.Log.Info("GitHub OAuth token renewed", "user_id", userID, "expires_at", renewed.Expiry.UTC().Format(time.RFC3339))
	return renewed, nil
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
		return nil, errors.New("unable to encrypt GitHub access token")
	}
	stored.RefreshTokenEncrypted = token.RefreshToken != ""
	if stored.RefreshTokenEncrypted {
		token.RefreshToken, err = encrypt([]byte(key), token.RefreshToken)
		if err != nil {
			return nil, errors.New("unable to encrypt GitHub refresh token")
		}
	}
	return &stored, nil
}

func decryptGitHubUserInfo(info *GitHubUserInfo, key string) error {
	if info.Token == nil {
		return errors.New("missing GitHub credentials")
	}
	access, err := decrypt([]byte(key), info.Token.AccessToken)
	if err != nil {
		return errors.New("unable to decrypt GitHub access token")
	}
	refresh := info.Token.RefreshToken
	if info.RefreshTokenEncrypted && refresh != "" {
		refresh, err = decrypt([]byte(key), refresh)
		if err != nil {
			return errors.New("unable to decrypt GitHub refresh token")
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
