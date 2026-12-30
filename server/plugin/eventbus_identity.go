// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"net/http"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi/actions"
)

// actionIdentity is who an action runs as.
type actionIdentity struct {
	// userID is the Mattermost user whose GitHub connection runs the action, and who must be
	// allowed to post wherever the action posts.
	userID string
	info   *GitHubUserInfo
	// actingUserID and actingAs are what the server says the caller acts as.
	actingUserID      string
	actingAs          model.ActingUserKind
	viaServiceAccount bool
}

// resolveActionIdentity decides whose GitHub connection runs an action. A caller acting for the
// chain's origin user uses that user's connection. A plugin bot, or a user who hasn't connected
// GitHub, falls back to the admin-configured service user for trusted callers when the action
// allows it. Attributes are caller-supplied and never decide identity.
func (p *Plugin) resolveActionIdentity(ctx *actions.Context, allowServiceAccount bool) (*actionIdentity, *model.AppError) {
	const where = "resolveActionIdentity"
	identity := &actionIdentity{actingUserID: ctx.ActingUserID, actingAs: ctx.ActingAs}

	if ctx.ActingAs == model.ActingAsOriginUser && model.IsValidId(ctx.ActingUserID) {
		info, apiErr := p.getGitHubUserInfo(ctx.ActingUserID)
		if apiErr == nil {
			identity.userID = ctx.ActingUserID
			identity.info = info
			return identity, nil
		}
		if apiErr.ID != apiErrorIDNotConnected {
			return nil, busError(where, "user_lookup_failed", http.StatusInternalServerError, apiErr.Message)
		}
	}

	if !allowServiceAccount {
		return nil, busError(where, "not_connected", http.StatusForbidden, "the acting user must have connected a GitHub account")
	}

	config := p.getConfiguration()
	if !config.isEventBusTrustedPlugin(ctx.CallerPluginID) {
		return nil, busError(where, "caller_not_trusted", http.StatusForbidden, ctx.CallerPluginID)
	}
	if config.EventBusServiceUsername == "" {
		return nil, busError(where, "not_connected", http.StatusForbidden, "the acting user has not connected a GitHub account and no service user is configured")
	}

	user, err := p.client.User.GetByUsername(config.EventBusServiceUsername)
	if err != nil || user == nil {
		p.client.Log.Warn("Event bus service user not found", "username", config.EventBusServiceUsername)
		return nil, busError(where, "service_user_unavailable", http.StatusForbidden, "the configured service user was not found")
	}
	info, apiErr := p.getGitHubUserInfo(user.Id)
	if apiErr != nil {
		p.client.Log.Warn("Event bus service user is not connected to GitHub", "username", config.EventBusServiceUsername, "error", apiErr.Message)
		return nil, busError(where, "service_user_unavailable", http.StatusForbidden, "the configured service user has not connected a GitHub account")
	}

	identity.userID = user.Id
	identity.info = info
	identity.viaServiceAccount = true
	return identity, nil
}
