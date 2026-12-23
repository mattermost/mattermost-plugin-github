// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginv2

import "sync"

// actorTokens holds Core's proof that a user is making a request, while that request runs.
// Core refuses a post made as a user without it.
type actorTokens struct {
	mu     sync.Mutex
	byUser map[string]actorToken
}

type actorToken struct {
	value    string
	requests int
}

// begin stores the token of a request. The caller runs the returned function when the request ends.
func (t *actorTokens) begin(userID, token string) func() {
	if userID == "" || token == "" {
		return func() {}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byUser == nil {
		t.byUser = map[string]actorToken{}
	}
	t.byUser[userID] = actorToken{value: token, requests: t.byUser[userID].requests + 1}
	return func() { t.end(userID) }
}

func (t *actorTokens) end(userID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.byUser[userID]
	entry.requests--
	if entry.requests <= 0 {
		delete(t.byUser, userID)
		return
	}
	t.byUser[userID] = entry
}

func (t *actorTokens) get(userID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.byUser[userID].value
}
