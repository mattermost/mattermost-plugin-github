// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/go-github/v54/github"
	"github.com/gorilla/mux"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
	"github.com/mattermost/mattermost/server/public/pluginapi/experimental/bot/poster"

	"github.com/mattermost/mattermost-plugin-github/server/plugin/graphql"
)

const (
	githubTokenKey       = "_githubtoken"
	githubOauthKey       = "githuboauthkey_"
	githubUsernameKey    = "_githubusername"
	githubPrivateRepoKey = "_githubprivate"

	mm34646MutexKey   = "mm34646_token_reset_mutex"
	mm34646DoneKey    = "mm34646_token_reset_done"
	reEncryptMutexKey = "reencrypt_user_data_mutex"

	wsEventConnect    = "connect"
	wsEventDisconnect = "disconnect"
	// WSEventConfigUpdate is the WebSocket event to update the configurations on webapp.
	WSEventConfigUpdate = "config_update"
	wsEventRefresh      = "refresh"
	wsEventCreateIssue  = "createIssue"

	WSEventRefresh = "refresh"

	settingButtonsTeam   = "team"
	settingNotifications = "notifications"
	settingReminders     = "reminders"
	settingOn            = "on"
	settingOff           = "off"
	settingOnChange      = "on-change"

	notificationReasonSubscribed = "subscribed"
	dailySummary                 = "_dailySummary"

	chimeraGitHubAppIdentifier = "plugin-github"

	invalidTokenError = "401 Bad credentials" //#nosec G101 -- False positive
)

// testOAuthServerURL is the URL of a fake GitHub used for testing purposes. When set, it replaces
// github.com for OAuth, api.github.com (under /api) and uploads.github.com (under /uploads).
// It should be set through ldflags when compiling for E2E, and keep it blank otherwise
var testOAuthServerURL = ""

type KvStore interface {
	Set(key string, value any, options ...pluginapi.KVSetOption) (bool, error)
	ListKeys(page int, count int, options ...pluginapi.ListKeysOption) ([]string, error)
	Get(key string, o any) error
	Delete(key string) error
	SetAtomicWithRetries(key string, valueFunc func(oldValue []byte) (newValue any, err error)) error
}

type Plugin struct {
	plugin.MattermostPlugin
	client *pluginapi.Client

	store KvStore

	// configurationLock synchronizes access to the configuration.
	configurationLock sync.RWMutex

	// configuration is the active plugin configuration. Consult getConfiguration and
	// setConfiguration for usage.
	configuration *Configuration

	chimeraURL string

	router *mux.Router

	BotUserID   string
	poster      poster.Poster
	flowManager *FlowManager

	CommandHandlers map[string]CommandHandleFunc

	// githubPermalinkRegex is used to parse github permalinks in post messages.
	githubPermalinkRegex *regexp.Regexp

	webhookBroker *WebhookBroker
	oauthBroker   *OAuthBroker

	slaDigestCancel context.CancelFunc

	emojiMap map[string]string
}

// NewPlugin returns an instance of a Plugin.
func NewPlugin() *Plugin {
	p := &Plugin{
		githubPermalinkRegex: regexp.MustCompile(`https?://(?P<haswww>www\.)?github\.com/(?P<user>[\w-]+)/(?P<repo>[\w-.]+)/blob/(?P<commit>[\w-]+)/(?P<path>[\w-/.]+)#(?P<line>[\w-]+)?`),
	}

	p.CommandHandlers = map[string]CommandHandleFunc{
		"subscriptions": p.handleSubscriptions,
		"subscribe":     p.handleSubscribe,
		"unsubscribe":   p.handleUnsubscribe,
		"disconnect":    p.handleDisconnect,
		"todo":          p.handleTodo,
		"mute":          p.handleMuteCommand,
		"me":            p.handleMe,
		"help":          p.handleHelp,
		"":              p.handleHelp,
		"settings":      p.handleSettings,
		"issue":         p.handleIssue,
		"default-repo":  p.handleDefaultRepo,
	}

	p.createGithubEmojiMap()
	return p
}

func (p *Plugin) createGithubEmojiMap() {
	baseGithubEmojiMap := map[string]string{
		"+1":         "+1",
		"-1":         "-1",
		"thumbsup":   "+1",
		"thumbsdown": "-1",
		"laughing":   "laugh",
		"confused":   "confused",
		"heart":      "heart",
		"tada":       "hooray",
		"rocket":     "rocket",
		"eyes":       "eyes",
	}

	p.emojiMap = map[string]string{}
	for systemEmoji := range model.SystemEmojis {
		for mmBase, ghBase := range baseGithubEmojiMap {
			if strings.HasPrefix(systemEmoji, mmBase) {
				p.emojiMap[systemEmoji] = ghBase
			}
		}
	}
}

func (p *Plugin) ensurePluginAPIClient() {
	if p.client == nil {
		p.client = pluginapi.NewClient(p.API, p.Driver)
		p.store = &p.client.KV
	}
}

func (p *Plugin) GetGitHubClient(ctx context.Context, userID string) (*github.Client, error) {
	userInfo, apiErr := p.getGitHubUserInfo(userID)
	if apiErr != nil {
		return nil, apiErr
	}

	return p.githubConnectUser(ctx, userInfo), nil
}

func (p *Plugin) githubConnectUser(_ context.Context, info *GitHubUserInfo) *github.Client {
	client, err := getGitHubClient(p.githubUserHTTPClient(info), p.getConfiguration())
	if err != nil {
		p.client.Log.Warn("Failed to create GitHub client", "error", err.Error())
		return nil
	}
	return client
}

func (p *Plugin) graphQLConnect(info *GitHubUserInfo) *graphql.Client {
	conf := p.getConfiguration()
	if testOAuthServerURL != "" && conf.EnterpriseBaseURL == "" {
		return graphql.NewClientWithURL(p.client.Log, conf.getOrganizations, p.githubUserHTTPClient(info), info.GitHubUsername, conf.GitHubOrg, testOAuthServerURL+"/api/graphql")
	}
	return graphql.NewClient(p.client.Log, conf.getOrganizations, p.githubUserHTTPClient(info), info.GitHubUsername, conf.GitHubOrg, conf.EnterpriseBaseURL)
}

func (p *Plugin) githubConnectToken(token oauth2.Token) *github.Client {
	config := p.getConfiguration()

	client, err := GetGitHubClient(token, config)
	if err != nil {
		p.client.Log.Warn("Failed to create GitHub client", "error", err.Error())
		return nil
	}

	return client
}

func GetGitHubClient(token oauth2.Token, config *Configuration) (*github.Client, error) {
	ts := oauth2.StaticTokenSource(&token)
	tc := oauth2.NewClient(context.Background(), ts)

	return getGitHubClient(tc, config)
}

func getGitHubClient(authenticatedClient *http.Client, config *Configuration) (*github.Client, error) {
	if config.EnterpriseBaseURL == "" || config.EnterpriseUploadURL == "" {
		client := github.NewClient(authenticatedClient)
		if testOAuthServerURL != "" {
			var err error
			if client.BaseURL, err = url.Parse(testOAuthServerURL + "/api/"); err != nil {
				return nil, err
			}
			if client.UploadURL, err = url.Parse(testOAuthServerURL + "/uploads/"); err != nil {
				return nil, err
			}
		}
		return client, nil
	}
	baseURL, err := url.JoinPath(config.EnterpriseBaseURL, "api", "v3")
	if err != nil {
		return nil, err
	}

	uploadURL, err := url.JoinPath(config.EnterpriseUploadURL, "api", "v3")
	if err != nil {
		return nil, err
	}

	client, err := github.NewEnterpriseClient(baseURL, uploadURL, authenticatedClient)
	if err != nil {
		return nil, err
	}

	return client, nil
}

func (p *Plugin) setDefaultConfiguration() error {
	config := p.getConfiguration()

	changed, err := config.setDefaults(pluginapi.IsCloud(p.client.System.GetLicense()))
	if err != nil {
		return err
	}

	if changed {
		configMap, err := config.ToMap()
		if err != nil {
			return err
		}

		err = p.client.Configuration.SavePluginConfig(configMap)
		if err != nil {
			return err
		}
	}

	return nil
}

func (p *Plugin) OnActivate() error {
	p.ensurePluginAPIClient()

	if testOAuthServerURL != "" {
		p.client.Log.Warn("GitHub OAuth, REST and GraphQL endpoints are overridden; this build is for E2E testing only", "url", testOAuthServerURL)
	}

	_, err := getSiteURL(p.client)
	if err != nil {
		return err
	}

	err = p.setDefaultConfiguration()
	if err != nil {
		return errors.Wrap(err, "failed to set default configuration")
	}

	p.registerChimeraURL()
	if p.getConfiguration().UsePreregisteredApplication && p.chimeraURL == "" {
		return errors.New("cannot use pre-registered application if Chimera URL is not set or empty. " +
			"For now using pre-registered application is intended for Cloud instances only. " +
			"If you are running on-prem disable the setting and use a custom application, otherwise set PluginSettings.ChimeraOAuthProxyURL")
	}

	p.initializeAPI()

	p.webhookBroker = NewWebhookBroker(p.sendGitHubPingEvent)
	p.oauthBroker = NewOAuthBroker(p.sendOAuthCompleteEvent)

	botID, err := p.client.Bot.EnsureBot(&model.Bot{
		OwnerId:     Manifest.Id, // Workaround to support older server version affected by https://github.com/mattermost/mattermost-server/pull/21560
		Username:    "github",
		DisplayName: "GitHub",
		Description: "Created by the GitHub plugin.",
	}, pluginapi.ProfileImagePath(filepath.Join("assets", "profile.png")))
	if err != nil {
		return errors.Wrap(err, "failed to ensure github bot")
	}
	p.BotUserID = botID

	p.poster = poster.NewPoster(&p.client.Post, p.BotUserID)
	flowManager, err := p.NewFlowManager()
	if err != nil {
		return errors.Wrap(err, "failed to create flow manager")
	}
	p.flowManager = flowManager

	registerGitHubToUsernameMappingCallback(p.getGitHubToUsernameMapping)

	go func() {
		resetErr := p.forceResetAllMM34646()
		if resetErr != nil {
			p.client.Log.Debug("failed to reset user tokens", "error", resetErr.Error())
		}
		if err := p.encryptStoredGitHubRefreshTokens(); err != nil {
			p.client.Log.Warn("Failed to encrypt stored GitHub refresh tokens; migration will retry on next activation", "error", err.Error())
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	p.slaDigestCancel = cancel
	go p.runSLADigestScheduler(ctx)

	return nil
}

func (p *Plugin) OnDeactivate() error {
	if p.slaDigestCancel != nil {
		p.slaDigestCancel()
	}
	p.webhookBroker.Close()
	p.oauthBroker.Close()
	return nil
}

func (p *Plugin) getPostPropsForReaction(reaction *model.Reaction) (org, repo string, id float64, objectType string, ok bool) {
	post, err := p.client.Post.GetPost(reaction.PostId)
	if err != nil {
		p.client.Log.Debug("Error fetching post for reaction", "error", err.Error())
		return org, repo, id, objectType, false
	}

	if post.UserId != p.BotUserID {
		return org, repo, id, objectType, false
	}

	// Getting the Github repository from notification post props
	repo, ok = post.GetProp(postPropGithubRepo).(string)
	if !ok || repo == "" {
		return org, repo, id, objectType, false
	}

	orgRepo := strings.Split(repo, "/")
	if len(orgRepo) != 2 {
		p.client.Log.Debug("Invalid organization repository")
		return org, repo, id, objectType, false
	}

	org, repo = orgRepo[0], orgRepo[1]

	// Getting the Github object id from notification post props
	id, ok = post.GetProp(postPropGithubObjectID).(float64)
	if !ok || id == 0 {
		return org, repo, id, objectType, false
	}

	// Getting the Github object type from notification post props
	objectType, ok = post.GetProp(postPropGithubObjectType).(string)
	if !ok || objectType == "" {
		return org, repo, id, objectType, false
	}

	return org, repo, id, objectType, true
}

func (p *Plugin) ReactionHasBeenAdded(c *plugin.Context, reaction *model.Reaction) {
	githubEmoji := p.emojiMap[reaction.EmojiName]
	if githubEmoji == "" {
		return
	}

	owner, repo, id, objectType, ok := p.getPostPropsForReaction(reaction)
	if !ok {
		return
	}

	info, appErr := p.getGitHubUserInfo(reaction.UserId)
	if appErr != nil {
		if appErr.ID != apiErrorIDNotConnected {
			p.client.Log.Debug("Error in getting user info", "error", appErr.Error())
		}
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	ghClient := p.githubConnectUser(ctx, info)
	switch objectType {
	case githubObjectTypeIssueComment:
		if _, _, err := ghClient.Reactions.CreateIssueCommentReaction(context.Background(), owner, repo, int64(id), githubEmoji); err != nil {
			p.client.Log.Debug("Error occurred while creating issue comment reaction", "error", err.Error())
			return
		}
	case githubObjectTypeIssue:
		if _, _, err := ghClient.Reactions.CreateIssueReaction(context.Background(), owner, repo, int(id), githubEmoji); err != nil {
			p.client.Log.Debug("Error occurred while creating issue reaction", "error", err.Error())
			return
		}
	case githubObjectTypePRReviewComment:
		if _, _, err := ghClient.Reactions.CreatePullRequestCommentReaction(context.Background(), owner, repo, int64(id), githubEmoji); err != nil {
			p.client.Log.Debug("Error occurred while creating PR review comment reaction", "error", err.Error())
			return
		}
	default:
		return
	}
}

func (p *Plugin) ReactionHasBeenRemoved(c *plugin.Context, reaction *model.Reaction) {
	githubEmoji := p.emojiMap[reaction.EmojiName]
	if githubEmoji == "" {
		return
	}

	owner, repo, id, objectType, ok := p.getPostPropsForReaction(reaction)
	if !ok {
		return
	}

	info, appErr := p.getGitHubUserInfo(reaction.UserId)
	if appErr != nil {
		if appErr.ID != apiErrorIDNotConnected {
			p.client.Log.Debug("Error in getting user info", "error", appErr.Error())
		}
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	ghClient := p.githubConnectUser(ctx, info)
	switch objectType {
	case githubObjectTypeIssueComment:
		reactions, _, err := ghClient.Reactions.ListIssueCommentReactions(context.Background(), owner, repo, int64(id), &github.ListOptions{})
		if err != nil {
			p.client.Log.Debug("Error getting issue comment reaction list", "error", err.Error())
			return
		}

		for _, reactionObj := range reactions {
			if info.UserID == reaction.UserId && p.emojiMap[reaction.EmojiName] == reactionObj.GetContent() {
				if _, err = ghClient.Reactions.DeleteIssueCommentReaction(context.Background(), owner, repo, int64(id), reactionObj.GetID()); err != nil {
					p.client.Log.Debug("Error occurred while removing issue comment reaction", "error", err.Error())
				}
				return
			}
		}
	case githubObjectTypeIssue:
		reactions, _, err := ghClient.Reactions.ListIssueReactions(context.Background(), owner, repo, int(id), &github.ListOptions{})
		if err != nil {
			p.client.Log.Debug("Error getting issue reaction list", "error", err.Error())
			return
		}

		for _, reactionObj := range reactions {
			if info.UserID == reaction.UserId && p.emojiMap[reaction.EmojiName] == reactionObj.GetContent() {
				if _, err = ghClient.Reactions.DeleteIssueReaction(context.Background(), owner, repo, int(id), reactionObj.GetID()); err != nil {
					p.client.Log.Debug("Error occurred while removing issue reaction", "error", err.Error())
				}
				return
			}
		}
	case githubObjectTypePRReviewComment:
		reactions, _, err := ghClient.Reactions.ListPullRequestCommentReactions(context.Background(), owner, repo, int64(id), &github.ListOptions{})
		if err != nil {
			p.client.Log.Debug("Error getting PR review comment reaction list", "error", err.Error())
			return
		}

		for _, reactionObj := range reactions {
			if info.UserID == reaction.UserId && p.emojiMap[reaction.EmojiName] == reactionObj.GetContent() {
				if _, err = ghClient.Reactions.DeletePullRequestCommentReaction(context.Background(), owner, repo, int64(id), reactionObj.GetID()); err != nil {
					p.client.Log.Debug("Error occurred while removing PR review comment reaction", "error", err.Error())
				}
				return
			}
		}
	default:
		return
	}
}

func (p *Plugin) OnInstall(c *plugin.Context, event model.OnInstallEvent) error {
	conf := p.getConfiguration()

	// Don't start wizard if OAuth is configured
	if conf.IsOAuthConfigured() {
		p.client.Log.Debug("OAuth is configured, skipping setup wizard",
			"GitHubOAuthClientID", lastN(conf.GitHubOAuthClientID, 4),
			"GitHubOAuthClientSecret", lastN(conf.GitHubOAuthClientSecret, 4),
			"UsePreregisteredApplication", conf.UsePreregisteredApplication)
		return nil
	}

	return p.flowManager.StartSetupWizard(event.UserId, "")
}

func (p *Plugin) OnPluginClusterEvent(c *plugin.Context, ev model.PluginClusterEvent) {
	p.HandleClusterEvent(ev)
}

// registerChimeraURL fetches the Chimera URL from server settings or env var and sets it in the plugin object.
func (p *Plugin) registerChimeraURL() {
	chimeraURLSetting := p.client.Configuration.GetConfig().PluginSettings.ChimeraOAuthProxyURL
	if chimeraURLSetting != nil {
		p.chimeraURL = *chimeraURLSetting
	}
}

func (p *Plugin) MessageWillBePosted(c *plugin.Context, post *model.Post) (*model.Post, string) {
	// If not enabled in config, ignore.
	config := p.getConfiguration()
	if config.EnableCodePreview == "disable" {
		return nil, ""
	}

	if post.UserId == "" {
		return nil, ""
	}

	shouldProcessMessage, err := p.client.Post.ShouldProcessMessage(post)
	if err != nil {
		p.client.Log.Warn("Error while checking if the message should be processed", "error", err.Error())
		return nil, ""
	}

	if !shouldProcessMessage {
		return nil, ""
	}

	msg := post.Message
	info, appErr := p.getGitHubUserInfo(post.UserId)
	if appErr != nil {
		if appErr.ID != apiErrorIDNotConnected {
			p.client.Log.Warn("Error in getting user info", "error", appErr.Message)
		}
		return nil, ""
	}
	// TODO: make this part of the Plugin struct and reuse it.
	ghClient := p.githubConnectUser(context.Background(), info)

	replacements := p.getReplacements(msg)
	post.Message = p.makeReplacements(msg, replacements, ghClient)
	return post, ""
}

func (p *Plugin) getOAuthConfig(privateAllowed bool) (*oauth2.Config, error) {
	config := p.getConfiguration()

	repo := github.ScopePublicRepo
	if config.EnablePrivateRepo && privateAllowed {
		// means that asks scope for private repositories
		repo = github.ScopeRepo
	}
	scopes := []string{string(repo), string(github.ScopeNotifications), string(github.ScopeReadOrg), string(github.ScopeAdminOrgHook)}

	if config.UsePreregisteredApplication {
		p.client.Log.Debug("Using Chimera Proxy OAuth configuration")
		return p.getOAuthConfigForChimeraApp(scopes)
	}

	baseURL := config.getBaseURL()
	if testOAuthServerURL != "" {
		baseURL = testOAuthServerURL + "/"
	}

	authURL, err := url.JoinPath(baseURL, "login", "oauth", "authorize")
	if err != nil {
		return nil, errors.Wrap(err, "failed to build AuthURL")
	}
	tokenURL, err := url.JoinPath(baseURL, "login", "oauth", "access_token")
	if err != nil {
		return nil, errors.Wrap(err, "failed to build TokenURL")
	}

	return &oauth2.Config{
		ClientID:     config.GitHubOAuthClientID,
		ClientSecret: config.GitHubOAuthClientSecret,
		Scopes:       scopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:   authURL,
			TokenURL:  tokenURL,
			AuthStyle: oauth2.AuthStyleInHeader,
		},
	}, nil
}

func (p *Plugin) getOAuthConfigForChimeraApp(scopes []string) (*oauth2.Config, error) {
	baseURL := fmt.Sprintf("%s/v1/github/%s", p.chimeraURL, chimeraGitHubAppIdentifier)

	authURL, err := url.JoinPath(baseURL, "oauth", "authorize")
	if err != nil {
		return nil, errors.Wrap(err, "failed to build AuthURL")
	}
	tokenURL, err := url.JoinPath(baseURL, "oauth", "token")
	if err != nil {
		return nil, errors.Wrap(err, "failed to build TokenURL")
	}
	redirectURL, err := buildPluginURL(p.client, "oauth", "token")
	if err != nil {
		return nil, errors.Wrap(err, "failed to build RedirectURL")
	}

	return &oauth2.Config{
		ClientID:     "placeholder",
		ClientSecret: "placeholder",
		Scopes:       scopes,
		RedirectURL:  redirectURL,
		Endpoint: oauth2.Endpoint{
			AuthURL:   authURL,
			TokenURL:  tokenURL,
			AuthStyle: oauth2.AuthStyleInHeader,
		},
	}, nil
}

const oauthScopesHeader = "X-OAuth-Scopes"

func (p *Plugin) validateOAuthScopes(resp *github.Response, privateAllowed bool) error {
	if privateAllowed && p.getConfiguration().EnablePrivateRepo {
		return nil
	}

	if resp == nil || resp.Response == nil {
		return errors.New("missing GitHub API response for scope validation")
	}

	scopeHeader := resp.Header.Get(oauthScopesHeader)
	granted := parseScopes(scopeHeader)

	if slices.Contains(granted, string(github.ScopeRepo)) {
		return fmt.Errorf("token was granted %q scope but only %q was requested", github.ScopeRepo, github.ScopePublicRepo)
	}

	return nil
}

func parseScopes(header string) []string {
	var scopes []string
	for s := range strings.SplitSeq(header, ",") {
		s = strings.TrimSpace(s)
		if s != "" {
			scopes = append(scopes, s)
		}
	}
	return scopes
}

type GitHubUserInfo struct {
	UserID                string
	Token                 *oauth2.Token
	GitHubUsername        string
	LastToDoPostAt        int64
	Settings              *UserSettings
	AllowedPrivateRepos   bool
	RefreshTokenEncrypted bool `json:",omitempty"`

	// MM34646ResetTokenDone is set for a user whose token has been reset for MM-34646.
	MM34646ResetTokenDone bool
}

type UserSettings struct {
	SidebarButtons        string `json:"sidebar_buttons"`
	DailyReminder         bool   `json:"daily_reminder"`
	DailyReminderOnChange bool   `json:"daily_reminder_on_change"`
	Notifications         bool   `json:"notifications"`
}

func (p *Plugin) storeGitHubUserInfo(info *GitHubUserInfo, encryptionKey string) error {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	unlock, err := p.lockGitHubToken(ctx, info.UserID)
	if err != nil {
		return err
	}
	defer unlock()
	stored, err := encryptGitHubUserInfo(info, encryptionKey)
	if err != nil {
		return err
	}
	if _, err := p.store.Set(info.UserID+githubTokenKey, stored); err != nil {
		return errors.Wrap(err, "error occurred while trying to store user info into KV store")
	}

	return nil
}

func (p *Plugin) getGitHubUserInfo(userID string) (*GitHubUserInfo, *APIErrorResponse) {
	config := p.getConfiguration()

	var userInfo *GitHubUserInfo
	err := p.store.Get(userID+githubTokenKey, &userInfo)
	if err != nil {
		return nil, &APIErrorResponse{ID: "", Message: "Unable to get user info.", StatusCode: http.StatusInternalServerError}
	}
	if userInfo == nil {
		return nil, &APIErrorResponse{ID: apiErrorIDNotConnected, Message: "Must connect user account to GitHub first.", StatusCode: http.StatusBadRequest}
	}

	if err := decryptGitHubUserInfo(userInfo, config.EncryptionKey); err != nil {
		p.client.Log.Error("Failed to decrypt access token", "error", err.Error())
		return nil, &APIErrorResponse{ID: "", Message: "Unable to decrypt access token.", StatusCode: http.StatusInternalServerError}
	}

	return userInfo, nil
}

func (p *Plugin) storeGitHubToUserIDMapping(githubUsername, userID string) error {
	_, err := p.store.Set(githubUsername+githubUsernameKey, []byte(userID))
	if err != nil {
		return errors.Wrap(err, "encountered error saving github username mapping")
	}

	return nil
}

func (p *Plugin) getGitHubToUserIDMapping(githubUsername string) string {
	var data []byte
	err := p.store.Get(githubUsername+githubUsernameKey, &data)
	if err != nil {
		p.client.Log.Warn("Error occurred while getting the user ID from KV store using the Github username", "error", err.Error())
		return ""
	}

	return string(data)
}

// getGitHubToUsernameMapping maps a GitHub username to the corresponding Mattermost username, if any.
func (p *Plugin) getGitHubToUsernameMapping(githubUsername string) string {
	user, _ := p.client.User.Get(p.getGitHubToUserIDMapping(githubUsername))
	if user == nil {
		return ""
	}

	return user.Username
}

func (p *Plugin) disconnectGitHubAccount(userID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	unlock, err := p.lockGitHubToken(ctx, userID)
	if err != nil {
		return err
	}
	defer unlock()
	return p.disconnectGitHubAccountLocked(userID)
}

func (p *Plugin) disconnectGitHubAccountLocked(userID string) error {
	// Disconnect does not need plaintext credentials and must also work when
	// decryption is unavailable after an encryption key configuration error.
	var userInfo *GitHubUserInfo
	if err := p.store.Get(userID+githubTokenKey, &userInfo); err != nil {
		return errors.Wrap(err, "unable to load GitHub connection for disconnect")
	}
	if userInfo == nil {
		return nil
	}
	if err := p.store.Delete(userID + githubTokenKey); err != nil {
		return errors.Wrap(err, "unable to delete GitHub connection")
	}

	if err := p.store.Delete(userInfo.GitHubUsername + githubUsernameKey); err != nil {
		p.client.Log.Warn("Failed to delete github username mapping from KV store", "userID", userID, "error", err.Error())
	}

	if err := p.store.Delete(userID + githubPrivateRepoKey); err != nil {
		p.client.Log.Warn("Failed to delete github private repo key from KV store", "userID", userID, "error", err.Error())
	}

	user, err := p.client.User.Get(userID)
	if err != nil {
		p.client.Log.Warn("Failed to get user props", "userID", userID, "error", err.Error())
	} else {
		_, ok := user.Props["git_user"]
		if ok {
			delete(user.Props, "git_user")
			err := p.client.User.Update(user)
			if err != nil {
				p.client.Log.Warn("Failed to update user props", "userID", userID, "error", err.Error())
			}
		}
	}

	p.client.Frontend.PublishWebSocketEvent(
		wsEventDisconnect,
		nil,
		&model.WebsocketBroadcast{UserId: userID},
	)
	return nil
}

// reEncryptUserData re-encrypts all connected users' access tokens when
// the encryption key changes. Users whose tokens cannot be migrated are
// force-disconnected and notified to reconnect.
// A cluster mutex ensures only one node performs the migration in HA setups.
func (p *Plugin) reEncryptUserData(newEncryptionKey, previousEncryptionKey string) {
	m, err := cluster.NewMutex(p.API, reEncryptMutexKey)
	if err != nil {
		p.client.Log.Warn("Failed to create cluster mutex for encryption key rotation", "error", err.Error())
		return
	}
	m.Lock()
	defer m.Unlock()

	checker := func(key string) (keep bool, err error) {
		return strings.HasSuffix(key, githubTokenKey), nil
	}

	var allKeys []string
	for page := 0; ; page++ {
		keys, err := p.store.ListKeys(page, keysPerPage, pluginapi.WithChecker(checker))
		if err != nil {
			p.client.Log.Warn("Encryption key changed but failed to list user keys for re-encryption, proceeding with keys collected so far",
				"page", fmt.Sprintf("%d", page), "keys_collected", fmt.Sprintf("%d", len(allKeys)), "error", err.Error())
			break
		}
		allKeys = append(allKeys, keys...)
		if len(keys) < keysPerPage {
			break
		}
	}

	if len(allKeys) == 0 {
		return
	}

	auditRec := plugin.MakeAuditRecord("reEncryptUserData", model.AuditStatusFail)
	defer p.API.LogAuditRec(auditRec)
	model.AddEventParameterAuditableToAuditRec(auditRec, "re_encrypt_user_data", ReEncryptUserDataAuditParams{
		TotalUsers: len(allKeys),
	})

	p.client.Log.Info("Encryption key changed, re-encrypting user tokens",
		"user_count", fmt.Sprintf("%d", len(allKeys)))

	var migrated, forceDisconnected int
	for _, key := range allKeys {
		userID := strings.TrimSuffix(key, githubTokenKey)

		githubUsername, err := p.reEncryptUserToken(key, newEncryptionKey, previousEncryptionKey)
		if err != nil {
			p.client.Log.Warn("Failed to re-encrypt user token during encryption key rotation",
				"user_id", userID, "error", err.Error())
			auditRec.AddErrorDesc(fmt.Sprintf("user %s: %s", userID, err.Error()))
			p.forceDisconnectUser(userID, githubUsername)
			forceDisconnected++
		} else {
			migrated++
		}
	}

	if forceDisconnected == 0 {
		auditRec.Success()
	}
	auditRec.AddEventResultState(ReEncryptUserDataAuditResult{
		Migrated:          migrated,
		ForceDisconnected: forceDisconnected,
	})
}

// reEncryptUserToken decrypts a single user's token with the old key and
// re-encrypts it with the new key. Returns the GitHub username (best-effort,
// may be empty) and any error encountered.
func (p *Plugin) reEncryptUserToken(kvKey, newEncryptionKey, previousEncryptionKey string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	unlock, err := p.lockGitHubToken(ctx, strings.TrimSuffix(kvKey, githubTokenKey))
	if err != nil {
		return "", err
	}
	defer unlock()

	var username string
	err = p.store.SetAtomicWithRetries(kvKey, func(oldValue []byte) (any, error) {
		var userInfo *GitHubUserInfo
		if decodeErr := json.Unmarshal(oldValue, &userInfo); decodeErr != nil {
			return nil, errors.Wrap(decodeErr, "could not load user info")
		}
		if userInfo == nil {
			return nil, errors.New("user info not found")
		}
		username = userInfo.GitHubUsername
		if userInfo.Token == nil || userInfo.Token.AccessToken == "" {
			return nil, errors.New("user has no token to encrypt")
		}

		key := previousEncryptionKey
		if _, decryptErr := decrypt([]byte(newEncryptionKey), userInfo.Token.AccessToken); decryptErr == nil {
			if userInfo.Token.RefreshToken == "" || userInfo.RefreshTokenEncrypted {
				return oldValue, nil
			}
			key = newEncryptionKey
		}
		if decryptErr := decryptGitHubUserInfo(userInfo, key); decryptErr != nil {
			return nil, errors.Wrap(decryptErr, "could not decrypt token with previous key")
		}
		return encryptGitHubUserInfo(userInfo, newEncryptionKey)
	})
	return username, err
}

// forceDisconnectUser performs a best-effort cleanup of a user's encrypted
// data and notifies them to reconnect
func (p *Plugin) forceDisconnectUser(userID, githubUsername string) {
	if err := p.store.Delete(userID + githubTokenKey); err != nil {
		p.client.Log.Warn("forceDisconnectUser: failed to delete github token",
			"user_id", userID, "error", err.Error())
	}

	if err := p.store.Delete(userID + githubPrivateRepoKey); err != nil {
		p.client.Log.Warn("forceDisconnectUser: failed to delete github private repo key",
			"user_id", userID, "error", err.Error())
	}

	user, err := p.client.User.Get(userID)
	if err != nil {
		p.client.Log.Warn("forceDisconnectUser: failed to get user props",
			"user_id", userID, "error", err.Error())
	} else {
		if githubUsername == "" {
			if gitUser, ok := user.Props["git_user"]; ok {
				githubUsername = gitUser
			}
		}
		if _, ok := user.Props["git_user"]; ok {
			delete(user.Props, "git_user")
			if err := p.client.User.Update(user); err != nil {
				p.client.Log.Warn("forceDisconnectUser: failed to update user props",
					"user_id", userID, "error", err.Error())
			}
		}
	}

	if githubUsername != "" {
		if err := p.store.Delete(githubUsername + githubUsernameKey); err != nil {
			p.client.Log.Warn("forceDisconnectUser: failed to delete username mapping",
				"user_id", userID, "error", err.Error())
		}
	}

	p.client.Frontend.PublishWebSocketEvent(
		wsEventDisconnect,
		nil,
		&model.WebsocketBroadcast{UserId: userID},
	)

	p.CreateBotDMPost(userID,
		"Your GitHub connection has been reset due to a change in the plugin configuration. Please reconnect your account using `/github connect`.",
		"custom_git_disconnect")
}

func (p *Plugin) openIssueCreateModal(userID string, channelID string, title string) {
	p.client.Frontend.PublishWebSocketEvent(
		wsEventCreateIssue,
		map[string]any{
			"title":      title,
			"channel_id": channelID,
		},
		&model.WebsocketBroadcast{UserId: userID},
	)
}

// CreateBotDMPost posts a direct message using the bot account.
// Any error are not returned and instead logged.
func (p *Plugin) CreateBotDMPost(userID, message, postType string) {
	channel, err := p.client.Channel.GetDirect(userID, p.BotUserID)
	if err != nil {
		p.client.Log.Warn("Couldn't get bot's DM channel", "userID", userID, "error", err.Error())
		return
	}

	post := &model.Post{
		UserId:    p.BotUserID,
		ChannelId: channel.Id,
		Message:   truncatePostMessage(message),
		Type:      postType,
	}

	if err = p.client.Post.CreatePost(post); err != nil {
		p.client.Log.Warn("Failed to create DM post", "user_id", userID, "channel_id", post.ChannelId, "error", err.Error())
		return
	}
}

func truncatePostMessage(message string) string {
	const truncationMarker = "\n\n_… message truncated_"
	return truncateMessageAtRunes(message, model.PostMessageMaxRunesV2, truncationMarker)
}

func (p *Plugin) CheckIfDuplicateDailySummary(userID, text string) (bool, error) {
	previousSummary, err := p.GetDailySummaryText(userID)
	if err != nil {
		return false, err
	}
	if previousSummary == text {
		return true, nil
	}

	return false, nil
}

func (p *Plugin) StoreDailySummaryText(userID, summaryText string) error {
	_, err := p.store.Set(userID+dailySummary, []byte(summaryText))
	if err != nil {
		return err
	}

	return nil
}

func (p *Plugin) GetDailySummaryText(userID string) (string, error) {
	var summaryByte []byte
	err := p.store.Get(userID+dailySummary, &summaryByte)
	if err != nil {
		return "", err
	}

	return string(summaryByte), nil
}

func (p *Plugin) PostToDo(info *GitHubUserInfo, userID string) error {
	ctx := context.Background()
	text, err := p.GetToDo(ctx, info, p.githubConnectUser(ctx, info))
	if err != nil {
		return err
	}

	if info.Settings.DailyReminderOnChange {
		isSameSummary, err := p.CheckIfDuplicateDailySummary(userID, text)
		if err != nil {
			return err
		}
		if isSameSummary {
			return nil
		}
		err = p.StoreDailySummaryText(userID, text)
		if err != nil {
			return err
		}
	}
	p.CreateBotDMPost(info.UserID, text, "custom_git_todo")
	return nil
}

func (p *Plugin) GetToDo(ctx context.Context, info *GitHubUserInfo, githubClient *github.Client) (string, error) {
	config := p.getConfiguration()
	baseURL := config.getBaseURL()
	orgList := p.configuration.getOrganizations()

	var issueResults *github.IssuesSearchResult
	var err error
	cErr := p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		issueResults, _, err = githubClient.Search.Issues(ctx, getReviewSearchQuery(info.GitHubUsername, orgList), &github.SearchOptions{})
		if err != nil {
			return err
		}
		return nil
	})
	if cErr != nil {
		return "", errors.Wrap(cErr, "error occurred while searching for reviews")
	}

	var notifications []*github.Notification
	cErr = p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		notifications, _, err = githubClient.Activity.ListNotifications(ctx, &github.NotificationListOptions{})
		if err != nil {
			return err
		}
		return nil
	})
	if cErr != nil {
		return "", errors.Wrap(cErr, "error occurred while listing notifications")
	}

	var yourPrs *github.IssuesSearchResult
	cErr = p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		yourPrs, _, err = githubClient.Search.Issues(ctx, getYourPrsSearchQuery(info.GitHubUsername, orgList), &github.SearchOptions{})
		if err != nil {
			return err
		}
		return nil
	})
	if cErr != nil {
		return "", errors.Wrap(cErr, "error occurred while searching for PRs")
	}

	var yourAssignments *github.IssuesSearchResult
	cErr = p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		yourAssignments, _, err = githubClient.Search.Issues(ctx, getYourAssigneeSearchQuery(info.GitHubUsername, orgList), &github.SearchOptions{})
		if err != nil {
			return err
		}
		return nil
	})
	if cErr != nil {
		return "", errors.Wrap(cErr, "error occurred while searching for assignments")
	}

	var text strings.Builder
	text.WriteString("##### Unread Messages\n")

	notificationCount := 0
	var notificationContent strings.Builder
	for _, n := range notifications {
		if n.GetReason() == notificationReasonSubscribed {
			continue
		}

		if n.GetRepository() == nil {
			p.client.Log.Warn("Unable to get repository for notification in todo list. Skipping.")
			continue
		}

		if p.checkOrg(n.GetRepository().GetOwner().GetLogin()) != nil {
			continue
		}

		notificationSubject := n.GetSubject()
		notificationType := notificationSubject.GetType()
		switch notificationType {
		case "RepositoryVulnerabilityAlert":
			message := fmt.Sprintf("[Vulnerability Alert for %v](%v)", n.GetRepository().GetFullName(), fixGithubNotificationSubjectURL(n.GetSubject().GetURL(), ""))
			fmt.Fprintf(&notificationContent, "* %v\n", message)
		default:
			issueURL := n.GetSubject().GetURL()
			issueNumIndex := strings.LastIndex(issueURL, "/")
			issueNum := issueURL[issueNumIndex+1:]
			subjectURL := n.GetSubject().GetURL()
			if n.GetSubject().GetLatestCommentURL() != "" {
				subjectURL = n.GetSubject().GetLatestCommentURL()
			}

			notificationTitle := notificationSubject.GetTitle()
			notificationURL := fixGithubNotificationSubjectURL(subjectURL, issueNum)
			notificationContent.WriteString(getToDoDisplayText(baseURL, notificationTitle, notificationURL, notificationType, n.GetRepository()))
		}

		notificationCount++
	}

	if notificationCount == 0 {
		text.WriteString("You don't have any unread messages.\n")
	} else {
		fmt.Fprintf(&text, "You have %v unread messages:\n", notificationCount)
		text.WriteString(notificationContent.String())
	}

	text.WriteString("##### Review Requests\n")

	targetDays := config.ReviewTargetDays
	dayType := config.reviewTargetDayType()
	now := time.Now()

	if issueResults.GetTotal() == 0 {
		text.WriteString("You don't have any pull requests awaiting your review.\n")
	} else {
		fmt.Fprintf(&text, "You have %v pull requests awaiting your review:\n", issueResults.GetTotal())

		for _, pr := range issueResults.Issues {
			line := strings.TrimSuffix(getToDoDisplayText(baseURL, pr.GetTitle(), pr.GetHTMLURL(), "", nil), "\n")
			slaStart := p.effectiveReviewSLAStart(prRefFromIssue(pr, baseURL), info.GitHubUsername)
			if suffix, _ := reviewSLAMarkdown(slaStart, targetDays, now, dayType); suffix != "" {
				line += suffix
			}
			text.WriteString(line + "\n")
		}
	}

	text.WriteString("##### Your Open Pull Requests\n")

	if yourPrs.GetTotal() == 0 {
		text.WriteString("You don't have any open pull requests.\n")
	} else {
		fmt.Fprintf(&text, "You have %v open pull requests:\n", yourPrs.GetTotal())

		for _, pr := range yourPrs.Issues {
			text.WriteString(getToDoDisplayText(baseURL, pr.GetTitle(), pr.GetHTMLURL(), "", nil))
		}
	}

	text.WriteString("##### Your Assignments\n")

	if yourAssignments.GetTotal() == 0 {
		text.WriteString("You don't have any assignments.\n")
	} else {
		fmt.Fprintf(&text, "You have %v assignments:\n", yourAssignments.GetTotal())

		for _, assign := range yourAssignments.Issues {
			text.WriteString(getToDoDisplayText(baseURL, assign.GetTitle(), assign.GetHTMLURL(), "", nil))
		}
	}

	return text.String(), nil
}

func (p *Plugin) HasUnreads(info *GitHubUserInfo) bool {
	username := info.GitHubUsername
	ctx := context.Background()
	githubClient := p.githubConnectUser(ctx, info)
	orgList := p.configuration.getOrganizations()

	var issues *github.IssuesSearchResult
	var err error
	cErr := p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		query := getReviewSearchQuery(username, orgList)
		issues, _, err = githubClient.Search.Issues(ctx, query, &github.SearchOptions{})
		if err != nil {
			p.client.Log.Warn("Failed to search for review", "query", query, "error", err.Error())
			return err
		}
		return nil
	})
	if cErr != nil {
		return false
	}

	var yourPrs *github.IssuesSearchResult
	cErr = p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		query := getYourPrsSearchQuery(username, orgList)
		yourPrs, _, err = githubClient.Search.Issues(ctx, query, &github.SearchOptions{})
		if err != nil {
			p.client.Log.Warn("Failed to search for PRs", "query", query, "error", "error", err.Error())
			return err
		}
		return nil
	})
	if cErr != nil {
		return false
	}

	var yourAssignments *github.IssuesSearchResult
	cErr = p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		query := getYourAssigneeSearchQuery(username, orgList)
		yourAssignments, _, err = githubClient.Search.Issues(ctx, query, &github.SearchOptions{})
		if err != nil {
			p.client.Log.Warn("Failed to search for assignments", "query", query, "error", "error", err.Error())
			return err
		}
		return nil
	})
	if cErr != nil {
		return false
	}

	relevantNotifications := false
	var notifications []*github.Notification
	cErr = p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		notifications, _, err = githubClient.Activity.ListNotifications(ctx, &github.NotificationListOptions{})
		if err != nil {
			p.client.Log.Warn("Failed to list notifications", "error", err.Error())
			return err
		}
		return nil
	})
	if cErr != nil {
		return false
	}

	for _, n := range notifications {
		if n.GetReason() == notificationReasonSubscribed {
			continue
		}

		if n.GetRepository() == nil {
			p.client.Log.Warn("Unable to get repository for notification in todo list. Skipping.")
			continue
		}

		if p.checkOrg(n.GetRepository().GetOwner().GetLogin()) != nil {
			continue
		}

		relevantNotifications = true
		break
	}

	if issues.GetTotal() == 0 && !relevantNotifications && yourPrs.GetTotal() == 0 && yourAssignments.GetTotal() == 0 {
		return false
	}

	return true
}

func (p *Plugin) checkOrg(org string) error {
	config := p.getConfiguration()

	orgList := config.getOrganizations()
	if len(orgList) == 0 {
		return nil
	}

	if slices.Contains(orgList, strings.ToLower(org)) {
		return nil
	}

	return errors.Errorf("only repositories in the %v organization(s) are supported", config.GitHubOrg)
}

func (p *Plugin) isUserOrganizationMember(githubClient *github.Client, user *github.User, info *GitHubUserInfo, organization string) bool {
	if organization == "" {
		return false
	}

	var isMember bool
	var err error
	cErr := p.useGitHubClient(info, func(info *GitHubUserInfo, token *oauth2.Token) error {
		isMember, _, err = githubClient.Organizations.IsMember(context.Background(), organization, *user.Login)
		if err != nil {
			return err
		}
		return nil
	})
	if cErr != nil {
		p.client.Log.Warn("Failed to check if user is an org member", "GitHub username", *user.Login, "error", cErr.Error())
		return false
	}

	return isMember
}

func (p *Plugin) isOrganizationLocked() bool {
	config := p.getConfiguration()
	configOrg := strings.TrimSpace(config.GitHubOrg)

	return configOrg != ""
}

func (p *Plugin) sendRefreshEvent(userID string) {
	if _, apiErr := p.getGitHubUserInfo(userID); apiErr != nil {
		if apiErr.ID != apiErrorIDNotConnected {
			p.client.Log.Debug("Failed to get github user info", "error", apiErr.Error())
		}
		return
	}

	p.client.Frontend.PublishWebSocketEvent(
		wsEventRefresh,
		nil,
		&model.WebsocketBroadcast{UserId: userID},
	)
}

// getUsername returns the GitHub username for a given Mattermost user,
// if the user is connected to GitHub via this plugin.
// Otherwise it return the Mattermost username. It will be escaped via backticks.
func (p *Plugin) getUsername(mmUserID string) (string, error) {
	info, apiEr := p.getGitHubUserInfo(mmUserID)
	if apiEr != nil {
		if apiEr.ID != apiErrorIDNotConnected {
			return "", apiEr
		}

		user, appEr := p.client.User.Get(mmUserID)
		if appEr != nil {
			return "", appEr
		}

		return fmt.Sprintf("`@%s`", user.Username), nil
	}

	return "@" + info.GitHubUsername, nil
}

func (p *Plugin) useGitHubClient(info *GitHubUserInfo, toRun func(info *GitHubUserInfo, token *oauth2.Token) error) error {
	err := toRun(info, info.Token)
	if err != nil {
		p.client.Log.Warn("Error occurred while using the Github client", "error", err.Error())
	}

	if isGitHubAuthFailure(err) {
		p.handleAuthFailure(info, err)
	}

	return err
}

// isGitHubAuthFailure reports whether err indicates the stored OAuth token is no
// longer usable: a 401, or a 403 from SAML SSO enforcement.
//
// We use two detection paths because the plugin talks to GitHub through both the
// REST client (go-github) and the GraphQL client (githubv4), and they surface
// errors differently.
func isGitHubAuthFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errGitHubReauthorizationRequired) {
		return true
	}

	// REST API: go-github returns a typed *github.ErrorResponse with the HTTP status.
	var ghErr *github.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil {
		switch ghErr.Response.StatusCode {
		case http.StatusUnauthorized:
			return true
		case http.StatusForbidden:
			// Not every 403 is an auth failure; only SAML SSO revocation requires reconnect.
			return isSAMLError(ghErr)
		}
	}

	// GraphQL API: githubv4 returns untyped errors with status and message embedded
	// in err.Error(), so match on known substrings instead.
	errMsg := err.Error()
	if strings.Contains(errMsg, invalidTokenError) {
		return true
	}
	if strings.Contains(errMsg, "non-200 OK status code: 401") {
		return true
	}
	// Match SAML content, not bare 403 — unrelated permission errors also return 403.
	return strings.Contains(errMsg, "SAML enforcement") || strings.Contains(errMsg, "saml_failure")
}

func preferAuthErr(existing, candidate error) error {
	if existing == nil {
		return candidate
	}
	if candidate == nil {
		return existing
	}
	if isGitHubAuthFailure(candidate) && !isGitHubAuthFailure(existing) {
		return candidate
	}
	return existing
}

func isSAMLError(ghErr *github.ErrorResponse) bool {
	if ghErr.Response.Header.Get("X-GitHub-SSO") != "" {
		return true
	}
	if strings.Contains(ghErr.Message, "SAML") {
		return true
	}
	for _, e := range ghErr.Errors {
		if strings.Contains(e.Message, "SAML") {
			return true
		}
	}
	return false
}

func (p *Plugin) handleRevokedToken(info *GitHubUserInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	unlock, err := p.lockGitHubToken(ctx, info.UserID)
	if err != nil {
		p.client.Log.Warn("Unable to lock GitHub connection for disconnect", "user_id", info.UserID, "error", err.Error())
		return
	}
	defer unlock()
	current, apiErr := p.getGitHubUserInfo(info.UserID)
	if apiErr != nil || current.GitHubUsername != info.GitHubUsername || current.Token.AccessToken != info.Token.AccessToken {
		// A concurrent request may already have renewed or disconnected this account.
		return
	}
	if err := p.disconnectGitHubAccountLocked(info.UserID); err != nil {
		p.client.Log.Warn("Unable to disconnect revoked GitHub account", "user_id", info.UserID, "error", err.Error())
		return
	}
	p.CreateBotDMPost(info.UserID, "Your Github account was disconnected due to an invalid or revoked authorization token. Reconnect your account using the `/github connect` command.", "custom_git_revoked_token")
}

const (
	authFailureDMKey      = "auth_failure_dm_"
	authFailureDMCooldown = time.Hour
)

func (p *Plugin) handleAuthFailure(info *GitHubUserInfo, err error) {
	if ssoURL := extractSSOAuthorizeURL(err); ssoURL != "" {
		p.dmSAMLReauthorize(info, ssoURL)
		return
	}
	p.handleRevokedToken(info)
}

func (p *Plugin) dmSAMLReauthorize(info *GitHubUserInfo, ssoURL string) {
	// Throttle only DM once per cooldown window per user.
	ok, err := p.store.Set(authFailureDMKey+info.UserID, []byte("1"),
		pluginapi.SetExpiry(authFailureDMCooldown),
		pluginapi.SetAtomic(nil),
	)
	if err != nil {
		p.client.Log.Warn("Failed to set SAML reauthorize DM cooldown", "error", err.Error())
	}
	if !ok {
		return
	}
	msg := fmt.Sprintf(
		"Your GitHub SAML SSO session expired, so GitHub temporarily blocked this plugin from acting on your behalf. "+
			"Re-authorize SSO for your organization here: %s\n\n"+
			"You do not need to run `/github connect` again — once SSO is re-authorized, this account will keep working.",
		ssoURL,
	)
	p.CreateBotDMPost(info.UserID, msg, "custom_git_saml_reauth")
}

// extractSSOAuthorizeURL pulls the SSO reauthorization url that GitHub
// includes in the X-GitHub-SSO header on SAML enforced 403 responses
func extractSSOAuthorizeURL(err error) string {
	var ghErr *github.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil {
		return ""
	}
	header := ghErr.Response.Header.Get("X-GitHub-SSO")
	if header == "" {
		return ""
	}
	for part := range strings.SplitSeq(header, ";") {
		part = strings.TrimSpace(part)
		if u, ok := strings.CutPrefix(part, "url="); ok {
			return strings.TrimSpace(u)
		}
	}
	return ""
}
