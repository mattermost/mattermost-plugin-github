// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/mattermost/mattermost/server/public/model"
)

// configuration captures the plugin's external configuration as exposed in the Mattermost server
// configuration, as well as values computed from the configuration. Any public fields will be
// deserialized from the Mattermost server configuration in OnConfigurationChange.
//
// As plugins are inherently concurrent (hooks being called asynchronously), and the plugin
// configuration can change at any time, access to the configuration must be synchronized. The
// strategy used in this plugin is to guard a pointer to the configuration, and clone the entire
// struct whenever it changes. You may replace this with whatever strategy you choose.
//
// If you add non-reference types to your configuration struct, be sure to rewrite Clone as a deep
// copy appropriate for your types.
type Configuration struct {
	GitHubOrg                      string `json:"githuborg"`
	GitHubOAuthClientID            string `json:"githuboauthclientid"`
	GitHubOAuthClientSecret        string `json:"githuboauthclientsecret"`
	WebhookSecret                  string `json:"webhooksecret"`
	EnableLeftSidebar              bool   `json:"enableleftsidebar"`
	EnablePrivateRepo              bool   `json:"enableprivaterepo"`
	ConnectToPrivateByDefault      bool   `json:"connecttoprivatebydefault"`
	EncryptionKey                  string `json:"encryptionkey"`
	EnterpriseBaseURL              string `json:"enterprisebaseurl"`
	EnterpriseUploadURL            string `json:"enterpriseuploadurl"`
	EnableCodePreview              string `json:"enablecodepreview"`
	EnableWebhookEventLogging      bool   `json:"enablewebhookeventlogging"`
	UsePreregisteredApplication    bool   `json:"usepreregisteredapplication"`
	ShowAuthorInCommitNotification bool   `json:"showauthorincommitnotification"`
	GetNotificationForDraftPRs     bool   `json:"getnotificationfordraftprs"`
	// ReviewTargetDays is the number of days from the review-request start until a review is "due" (0 = SLA disabled).
	// Day counting follows ReviewTargetDayType.
	ReviewTargetDays int `json:"reviewtargetdays"`
	// ReviewTargetDayType is "calendar" (default) or "business" (Mon–Fri) for computing the due date.
	ReviewTargetDayType string `json:"reviewtargetdaytype"`
	// OverdueReviewsChannelID is an optional channel ID for daily alerts when users have overdue review requests.
	OverdueReviewsChannelID string `json:"overduereviewschannelid"`
	// PauseSLADigestOnWeekends skips the overdue review digest on Saturdays and Sundays (server local timezone).
	PauseSLADigestOnWeekends bool `json:"pausesladigestonweekends"`
	// DigestServiceUsername is the Mattermost username whose GitHub connection runs the overdue review digest.
	// When empty, the plugin falls back to the lexicographically-first connected user.
	DigestServiceUsername string `json:"digestserviceusername"`
	// EventBusTrustedPluginIds lists, comma-separated, the plugins allowed to call actions and to
	// see events about private repositories.
	EventBusTrustedPluginIds string `json:"eventbustrustedpluginids"`
	// EventBusServiceUsername is the Mattermost username whose GitHub connection runs actions for
	// trusted callers that don't act as a connected user.
	EventBusServiceUsername string `json:"eventbusserviceusername"`
}

func (c *Configuration) ToMap() (map[string]any, error) {
	var out map[string]any
	data, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(data, &out)
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (c *Configuration) setDefaults(isCloud bool) (bool, error) {
	changed := false

	if c.EncryptionKey == "" {
		secret, err := generateSecret()
		if err != nil {
			return false, err
		}

		c.EncryptionKey = secret
		changed = true
	}

	if c.WebhookSecret == "" {
		secret, err := generateSecret()
		if err != nil {
			return false, err
		}

		c.WebhookSecret = secret
		changed = true
	}

	if isCloud && !c.UsePreregisteredApplication && !c.IsOAuthConfigured() {
		c.UsePreregisteredApplication = true
		changed = true
	}

	return changed, nil
}

func (c *Configuration) getBaseURL() string {
	if c.EnterpriseBaseURL != "" {
		return c.EnterpriseBaseURL + "/"
	}

	return "https://github.com/"
}

// UnmarshalJSON accepts ReviewTargetDays as a number or a numeric string. Earlier manifests gave it
// the string default "0", which servers stored as-is, and a decode error here would stop the plugin
// from loading any configuration or registering its slash command.
func (c *Configuration) UnmarshalJSON(data []byte) error {
	type plainConfiguration Configuration
	aux := struct {
		*plainConfiguration
		ReviewTargetDays json.RawMessage `json:"reviewtargetdays"`
	}{plainConfiguration: (*plainConfiguration)(c)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	c.ReviewTargetDays = parseIntSetting(aux.ReviewTargetDays)
	return nil
}

// parseIntSetting returns 0 for missing or unparseable values.
func parseIntSetting(raw json.RawMessage) int {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0
	}
	switch v := value.(type) {
	case float64:
		return int(v)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}

func (c *Configuration) sanitize() {
	c.EnterpriseBaseURL = strings.TrimRight(c.EnterpriseBaseURL, "/")
	c.EnterpriseUploadURL = strings.TrimRight(c.EnterpriseUploadURL, "/")
	c.OverdueReviewsChannelID = strings.TrimSpace(c.OverdueReviewsChannelID)
	c.DigestServiceUsername = strings.TrimSpace(c.DigestServiceUsername)
	c.EventBusServiceUsername = strings.TrimPrefix(strings.TrimSpace(c.EventBusServiceUsername), "@")
	if c.ReviewTargetDays < 0 {
		c.ReviewTargetDays = 0
	}
	c.ReviewTargetDayType = normalizeSLADayType(c.ReviewTargetDayType)

	// Trim spaces around org and OAuth credentials
	c.GitHubOrg = strings.TrimSpace(c.GitHubOrg)
	c.GitHubOAuthClientID = strings.TrimSpace(c.GitHubOAuthClientID)
	c.GitHubOAuthClientSecret = strings.TrimSpace(c.GitHubOAuthClientSecret)
}

func (c *Configuration) IsOAuthConfigured() bool {
	return (c.GitHubOAuthClientID != "" && c.GitHubOAuthClientSecret != "") ||
		c.UsePreregisteredApplication
}

// IsSASS return if SASS GitHub at https://github.com is used.
func (c *Configuration) IsSASS() bool {
	return c.EnterpriseBaseURL == "" && c.EnterpriseUploadURL == ""
}

func (c *Configuration) ClientConfiguration() map[string]any {
	return map[string]any{
		"left_sidebar_enabled":   c.EnableLeftSidebar,
		"review_target_days":     c.ReviewTargetDays,
		"review_target_day_type": c.reviewTargetDayType(),
	}
}

func (c *Configuration) slaDigestPausedAt(t time.Time) bool {
	return c.PauseSLADigestOnWeekends && isWeekend(t)
}

func (c *Configuration) reviewTargetDayType() string {
	return normalizeSLADayType(c.ReviewTargetDayType)
}

// Clone shallow copies the configuration. Your implementation may require a deep copy if
// your configuration has reference types.
func (c *Configuration) Clone() *Configuration {
	clone := *c
	return &clone
}

// IsValid checks if all needed fields are set.
func (c *Configuration) IsValid() error {
	if !c.UsePreregisteredApplication {
		if c.GitHubOAuthClientID == "" {
			return errors.New("must have a github oauth client id")
		}
		if c.GitHubOAuthClientSecret == "" {
			return errors.New("must have a github oauth client secret")
		}
	}

	if c.UsePreregisteredApplication && c.EnterpriseBaseURL != "" {
		return errors.New("cannot use pre-registered application with GitHub enterprise")
	}

	if c.EncryptionKey == "" {
		return errors.New("must have an encryption key")
	}

	return nil
}

// getConfiguration retrieves the active configuration under lock, making it safe to use
// concurrently. The active configuration may change underneath the client of this method, but
// the struct returned by this API call is considered immutable.
func (p *Plugin) getConfiguration() *Configuration {
	p.configurationLock.RLock()
	defer p.configurationLock.RUnlock()

	if p.configuration == nil {
		return &Configuration{}
	}

	return p.configuration
}

// setConfiguration replaces the active configuration under lock.
//
// Do not call setConfiguration while holding the configurationLock, as sync.Mutex is not
// reentrant. In particular, avoid using the plugin API entirely, as this may in turn trigger a
// hook back into the plugin. If that hook attempts to acquire this lock, a deadlock may occur.
//
// This method panics if setConfiguration is called with the existing configuration. This almost
// certainly means that the configuration was modified without being cloned and may result in
// an unsafe access.
func (p *Plugin) setConfiguration(configuration *Configuration) {
	p.configurationLock.Lock()
	defer p.configurationLock.Unlock()

	if configuration != nil && p.configuration == configuration {
		// Ignore assignment if the configuration struct is empty. Go will optimize the
		// allocation for same to point at the same memory address, breaking the check
		// above.
		if reflect.ValueOf(*configuration).NumField() == 0 {
			return
		}

		panic("setConfiguration called with the existing configuration")
	}

	p.configuration = configuration
}

// OnConfigurationChange is invoked when configuration changes may have been made.
func (p *Plugin) OnConfigurationChange() error {
	p.ensurePluginAPIClient()

	configuration := new(Configuration)

	// Load the public configuration fields from the Mattermost server configuration.
	err := p.client.Configuration.LoadPluginConfiguration(configuration)
	if err != nil {
		return errors.Wrap(err, "failed to load plugin configuration")
	}

	configuration.sanitize()

	previousConfig := p.getConfiguration()
	previousEncryptionKey := previousConfig.EncryptionKey

	p.sendWebsocketEventIfNeeded(previousConfig, configuration)

	if previousEncryptionKey != "" && configuration.EncryptionKey != "" &&
		previousEncryptionKey != configuration.EncryptionKey {
		go p.reEncryptUserData(configuration.EncryptionKey, previousEncryptionKey)
	}

	p.setConfiguration(configuration)

	// Also picks up the event bus being enabled at runtime and settings that change descriptors.
	if p.eventBus.activated.Load() {
		p.registerEventBus()
	}

	command, err := p.getCommand(configuration)
	if err != nil {
		return errors.Wrap(err, "failed to get command")
	}

	err = p.client.SlashCommand.Register(command)
	if err != nil {
		return errors.Wrap(err, "failed to register command")
	}

	return nil
}

func (p *Plugin) sendWebsocketEventIfNeeded(oldConfig, newConfig *Configuration) {
	// If the plugin just started, oldConfig is the zero value.
	// Hence, an unnecessary websocket event is sent.
	// Given that oldConfig is never nil, that case is hard to catch.
	if !reflect.DeepEqual(oldConfig.ClientConfiguration(), newConfig.ClientConfiguration()) {
		p.client.Frontend.PublishWebSocketEvent(
			WSEventConfigUpdate,
			newConfig.ClientConfiguration(),
			&model.WebsocketBroadcast{},
		)
	}
}

func generateSecret() (string, error) {
	b := make([]byte, 256)
	_, err := rand.Read(b)
	if err != nil {
		return "", err
	}
	s := base64.RawStdEncoding.EncodeToString(b)

	s = s[:32]

	return s, nil
}

// eventBusTrustedPlugins returns the valid, distinct plugin IDs of EventBusTrustedPluginIds.
func (c *Configuration) eventBusTrustedPlugins() []string {
	var trusted []string
	for _, id := range strings.FieldsFunc(c.EventBusTrustedPluginIds, func(r rune) bool {
		return r == ',' || r == '\n' || r == ' ' || r == '\t' || r == '\r'
	}) {
		if model.IsValidPluginId(id) && !slices.Contains(trusted, id) {
			trusted = append(trusted, id)
		}
	}
	return trusted
}

func (c *Configuration) isEventBusTrustedPlugin(pluginID string) bool {
	return pluginID != "" && slices.Contains(c.eventBusTrustedPlugins(), pluginID)
}

func (c *Configuration) getOrganizations() []string {
	if c.GitHubOrg == "" {
		return []string{}
	}

	list := strings.Split(c.GitHubOrg, ",")
	allOrgs := []string{}
	for _, org := range list {
		org = strings.TrimSpace(strings.ToLower(org))
		if org != "" {
			allOrgs = append(allOrgs, org)
		}
	}

	return allOrgs
}
