// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// An action's effect comes back as a webhook that starts a new chain, out of reach of the
// server's loop protection. A short-lived marker lets the webhook side flag it as from_automation.
const (
	automationMarkerPrefix = "evbus_auto_"
	automationMarkerTTL    = 10 * time.Minute
)

// Origin IDs identify the object a change applies to. Logins and labels are case-insensitive on
// GitHub; refs are not.
func numberOrigin(number int) string {
	return "number:" + strconv.Itoa(number)
}

func commentOrigin(commentID int64) string {
	return "comment:" + strconv.FormatInt(commentID, 10)
}

func labelOrigin(number int, label string) string {
	return numberOrigin(number) + ":label:" + strings.ToLower(label)
}

func reviewerOrigin(number int, login string) string {
	return numberOrigin(number) + ":reviewer:" + strings.ToLower(login)
}

func teamReviewerOrigin(number int, slug string) string {
	return numberOrigin(number) + ":team:" + strings.ToLower(slug)
}

func assigneeOrigin(number int, login string) string {
	return numberOrigin(number) + ":assignee:" + strings.ToLower(login)
}

func automationMarkerKey(event, owner, repo, originID string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{event, strings.ToLower(owner), strings.ToLower(repo), originID}, "\x00")))
	return automationMarkerPrefix + hex.EncodeToString(sum[:16])
}

// markAutomation records that an action is about to cause, or just caused, event on the object.
func (p *Plugin) markAutomation(owner, repo, originID string, eventNames ...string) {
	for _, event := range eventNames {
		key := automationMarkerKey(event, owner, repo, originID)
		if _, err := p.store.Set(key, []byte{1}, pluginapi.SetExpiry(automationMarkerTTL)); err != nil {
			p.client.Log.Warn("Failed to store event bus automation marker", "event", event, "error", err.Error())
		}
	}
}

func (p *Plugin) isAutomationEcho(event, owner, repo, originID string) bool {
	var marker []byte
	if err := p.store.Get(automationMarkerKey(event, owner, repo, originID), &marker); err != nil {
		p.client.Log.Debug("Failed to read event bus automation marker", "event", event, "error", err.Error())
		return false
	}
	return len(marker) > 0
}
