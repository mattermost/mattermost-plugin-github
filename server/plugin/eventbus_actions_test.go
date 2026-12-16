// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi/actions"
)

// fakeGitHub is a GitHub REST API served by httptest. Unrouted requests get a 404.
type fakeGitHub struct {
	mux      *http.ServeMux
	mu       sync.Mutex
	requests []string
	tokens   []string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{mux: http.NewServeMux()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		f.tokens = append(f.tokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		f.mu.Unlock()
		f.mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	original := testOAuthServerURL
	testOAuthServerURL = server.URL
	t.Cleanup(func() { testOAuthServerURL = original })
	return f
}

func (f *fakeGitHub) reply(pattern string, status int, body any) {
	f.mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, status, body)
	})
}

func (f *fakeGitHub) handle(pattern string, handler http.HandlerFunc) {
	f.mux.HandleFunc(pattern, handler)
}

func (f *fakeGitHub) requestLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.requests...)
}

func (f *fakeGitHub) lastToken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.tokens) == 0 {
		return ""
	}
	return f.tokens[len(f.tokens)-1]
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

type actionTest struct {
	p   *Plugin
	api *plugintest.API
	rec *busRecorder
	gh  *fakeGitHub
}

func newActionTest(t *testing.T, config *Configuration) *actionTest {
	t.Helper()
	if config.EventBusTrustedPluginIds == "" {
		config.EventBusTrustedPluginIds = testTrustedPlugin
	}
	gh := newFakeGitHub(t)
	p, api := newBusTestPlugin(t, config)
	rec := expectEventBus(api)
	p.startEventBus()
	require.Equal(t, eventBusRegistered, p.eventBusStatus())
	return &actionTest{p: p, api: api, rec: rec, gh: gh}
}

// connect stores a GitHub connection for a new Mattermost user and returns the user's ID.
func (at *actionTest) connect(t *testing.T, login string) string {
	t.Helper()
	userID := model.NewId()
	info := &GitHubUserInfo{UserID: userID, GitHubUsername: login, Token: &oauth2.Token{AccessToken: "token-" + login}, Settings: &UserSettings{}}
	require.NoError(t, at.p.storeGitHubUserInfo(info, testNewKey))
	return userID
}

// serviceUser configures a connected service user named svc.
func (at *actionTest) serviceUser(t *testing.T) string {
	t.Helper()
	userID := at.connect(t, "svc")
	config := at.p.getConfiguration().Clone()
	config.EventBusServiceUsername = "svc"
	at.p.setConfiguration(config)
	at.api.On("GetUserByUsername", "svc").Return(&model.User{Id: userID, Username: "svc"}, nil).Maybe()
	return userID
}

func (at *actionTest) call(action, actingUserID string, actingAs model.ActingUserKind, fields actions.Fields) (*model.ActionResult, error) {
	return at.p.OnActionCall(&plugin.Context{}, &model.ActionCall{
		Action:         action,
		Fields:         fields,
		CallerPluginID: testTrustedPlugin,
		ActingUserID:   actingUserID,
		ActingAs:       actingAs,
	})
}

func (at *actionTest) callAs(action, userID string, fields actions.Fields) (*model.ActionResult, error) {
	return at.call(action, userID, model.ActingAsOriginUser, fields)
}

// requireDeclaredResults checks that every result is declared, as the server's filter would
// otherwise drop it silently.
func (at *actionTest) requireDeclaredResults(t *testing.T, action string, result *model.ActionResult) {
	t.Helper()
	descriptor, ok := at.rec.action(action)
	require.True(t, ok, "action %s is not registered", action)
	filtered, err := model.FilterActionResults(descriptor.Results, result.Fields)
	require.NoError(t, err)
	require.Len(t, filtered, len(result.Fields), "undeclared results of %s", action)
}

func requireAppError(t *testing.T, err error, status int, reason string) {
	t.Helper()
	require.Error(t, err)
	appErr, ok := err.(*model.AppError)
	require.True(t, ok, "want an unwrapped *model.AppError, got %T: %v", err, err)
	assert.Equal(t, status, appErr.StatusCode, appErr.Error())
	assert.Equal(t, "github.event_bus."+reason, appErr.Id)
}

func issueInputs() actions.Fields {
	return actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5)}
}

var testIssueJSON = map[string]any{
	"number":     5,
	"title":      "Crash on start",
	"body":       "<!-- template -->Steps to reproduce",
	"state":      "open",
	"user":       map[string]any{"login": "author"},
	"labels":     []map[string]any{{"name": "bug"}, {"name": "ui"}},
	"assignees":  []map[string]any{{"login": "alice"}},
	"comments":   2,
	"html_url":   "https://github.com/mattermost/server/issues/5",
	"created_at": "2026-01-02T03:04:05Z",
	"updated_at": "2026-01-03T03:04:05Z",
}

func TestOnActionCallRejectsUnknownAndUntrustedCallers(t *testing.T) {
	at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
	userID := at.connect(t, "alice")

	_, err := at.callAs("delete_repository", userID, issueInputs())
	requireAppError(t, err, http.StatusNotFound, "unknown_action")

	_, err = at.p.OnActionCall(&plugin.Context{}, &model.ActionCall{
		Action: actionGetIssue, Fields: issueInputs(), CallerPluginID: "com.example.untrusted",
		ActingUserID: userID, ActingAs: model.ActingAsOriginUser,
	})
	requireAppError(t, err, http.StatusForbidden, "caller_not_trusted")
	require.Empty(t, at.gh.requestLog())
}

func TestActionIdentity(t *testing.T) {
	botID := model.NewId()
	for _, tc := range []struct {
		name          string
		action        string
		serviceUser   bool
		connectOrigin bool
		actingAsBot   bool
		setup         func(at *actionTest)
		expectToken   string
		expectStatus  int
		expectReason  string
	}{
		{name: "connected origin user", action: actionGetIssue, connectOrigin: true, serviceUser: true, expectToken: "token-alice"},
		{name: "unconnected origin user falls back to the service user", action: actionGetIssue, serviceUser: true, expectToken: "token-svc"},
		{name: "bot falls back to the service user", action: actionGetIssue, actingAsBot: true, serviceUser: true, expectToken: "token-svc"},
		{
			name: "bot without a service user", action: actionGetIssue, actingAsBot: true,
			expectStatus: http.StatusForbidden, expectReason: "not_connected",
		},
		{
			name: "unconnected service user", action: actionGetIssue, actingAsBot: true,
			setup: func(at *actionTest) {
				config := at.p.getConfiguration().Clone()
				config.EventBusServiceUsername = "ghost"
				at.p.setConfiguration(config)
				at.api.On("GetUserByUsername", "ghost").Return(&model.User{Id: model.NewId(), Username: "ghost"}, nil)
			},
			expectStatus: http.StatusForbidden, expectReason: "service_user_unavailable",
		},
		{
			name: "missing service user", action: actionGetIssue, actingAsBot: true,
			setup: func(at *actionTest) {
				config := at.p.getConfiguration().Clone()
				config.EventBusServiceUsername = "deleted"
				at.p.setConfiguration(config)
				at.api.On("GetUserByUsername", "deleted").Return(nil, model.NewAppError("GetUserByUsername", "not_found", nil, "", http.StatusNotFound))
			},
			expectStatus: http.StatusForbidden, expectReason: "service_user_unavailable",
		},
		{
			name: "action without service account fallback", action: actionGetTodo, actingAsBot: true, serviceUser: true,
			expectStatus: http.StatusForbidden, expectReason: "not_connected",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
			at.gh.reply("GET /api/repos/mattermost/server/issues/5", http.StatusOK, testIssueJSON)
			originID := model.NewId()
			if tc.connectOrigin {
				originID = at.connect(t, "alice")
			}
			if tc.serviceUser {
				at.serviceUser(t)
			}
			if tc.setup != nil {
				tc.setup(at)
			}

			actingUserID, actingAs := originID, model.ActingAsOriginUser
			if tc.actingAsBot {
				actingUserID, actingAs = botID, model.ActingAsBot
			}
			result, err := at.call(tc.action, actingUserID, actingAs, issueInputs())

			if tc.expectReason != "" {
				requireAppError(t, err, tc.expectStatus, tc.expectReason)
				require.Empty(t, at.gh.requestLog())
				return
			}
			require.NoError(t, err)
			require.Equal(t, "Crash on start", result.Fields["title"].Text)
			require.Equal(t, tc.expectToken, at.gh.lastToken())
		})
	}
}

func TestActionInputValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action string
		fields actions.Fields
	}{
		{name: "missing owner", action: actionGetIssue, fields: actions.Fields{"repo": actions.Text("server"), "number": actions.Int(5)}},
		{name: "owner with a slash", action: actionGetIssue, fields: actions.Fields{"owner": actions.Text("a/b"), "repo": actions.Text("server"), "number": actions.Int(5)}},
		{name: "missing repo", action: actionGetPullRequest, fields: actions.Fields{"owner": actions.Text("mattermost"), "number": actions.Int(5)}},
		{name: "zero number", action: actionGetIssue, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(0)}},
		{name: "negative comment ID", action: actionGetComment, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "comment_id": actions.Int(-1)}},
		{name: "unknown comment kind", action: actionGetComment, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "comment_id": actions.Int(1), "kind": actions.Text("commit")}},
		{name: "empty search", action: actionSearchIssues, fields: actions.Fields{"query": actions.Text("  ")}},
		{name: "missing title", action: actionCreateIssue, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server")}},
		{name: "negative milestone", action: actionCreateIssue, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "title": actions.Text("t"), "milestone": actions.Int(-2)}},
		{name: "empty comment", action: actionCreateIssueComment, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5), "body": actions.Textarea(" ")}},
		{name: "no labels", action: actionAddLabels, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5), "labels": actions.Text(" , ")}},
		{name: "no label", action: actionRemoveLabel, fields: issueInputs()},
		{name: "unknown state", action: actionSetIssueState, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5), "state": actions.Text("merged")}},
		{name: "reason that doesn't match the state", action: actionSetIssueState, fields: actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5), "state": actions.Text("open"), "state_reason": actions.Text("not_planned")}},
		{name: "no reviewers", action: actionRequestReviewers, fields: issueInputs()},
		{name: "webhook without owner", action: actionGetWebhookStatus, fields: actions.Fields{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
			userID := at.connect(t, "alice")

			_, err := at.callAs(tc.action, userID, tc.fields)
			requireAppError(t, err, http.StatusBadRequest, "invalid_input")
			require.Empty(t, at.gh.requestLog())
		})
	}
}

func TestActionOrgLock(t *testing.T) {
	at := newActionTest(t, &Configuration{EnablePrivateRepo: true, GitHubOrg: "mattermost"})
	userID := at.connect(t, "alice")
	at.gh.reply("GET /api/search/issues", http.StatusOK, map[string]any{
		"total_count": 2,
		"items": []map[string]any{
			{"number": 1, "title": "In org", "repository_url": "https://api.github.com/repos/Mattermost/Server"},
			{"number": 2, "title": "Elsewhere", "repository_url": "https://api.github.com/repos/someone/else"},
		},
	})

	other := actions.Fields{"owner": actions.Text("someone"), "repo": actions.Text("else"), "number": actions.Int(1)}
	for _, action := range []string{actionGetIssue, actionCreateIssueComment, actionGetWebhookStatus} {
		fields := other
		if action == actionCreateIssueComment {
			fields = actions.Fields{"owner": actions.Text("someone"), "repo": actions.Text("else"), "number": actions.Int(1), "body": actions.Textarea("hi")}
		}
		_, err := at.callAs(action, userID, fields)
		requireAppError(t, err, http.StatusForbidden, "org_not_allowed")
	}
	require.Empty(t, at.gh.requestLog())

	result, err := at.callAs(actionSearchIssues, userID, actions.Fields{"query": actions.Text("crash")})
	require.NoError(t, err)
	require.Equal(t, "mattermost/server#1 In org", result.Fields["results"].Text)
	require.Equal(t, int64(1), result.Fields["count"].Int)
	at.requireDeclaredResults(t, actionSearchIssues, result)
}

func TestActionPrivateRepositories(t *testing.T) {
	t.Run("private repository refused while private repositories are disabled", func(t *testing.T) {
		at := newActionTest(t, &Configuration{})
		userID := at.connect(t, "alice")
		at.gh.reply("GET /api/repos/mattermost/server", http.StatusOK, map[string]any{"private": true})
		at.gh.reply("GET /api/repos/mattermost/server/issues/5", http.StatusOK, testIssueJSON)

		_, err := at.callAs(actionGetIssue, userID, issueInputs())
		requireAppError(t, err, http.StatusForbidden, "private_repos_disabled")
		require.Equal(t, []string{"GET /api/repos/mattermost/server"}, at.gh.requestLog())
	})

	t.Run("public repository allowed while private repositories are disabled", func(t *testing.T) {
		at := newActionTest(t, &Configuration{})
		userID := at.connect(t, "alice")
		at.gh.reply("GET /api/repos/mattermost/server", http.StatusOK, map[string]any{"private": false})
		at.gh.reply("GET /api/repos/mattermost/server/issues/5", http.StatusOK, testIssueJSON)

		_, err := at.callAs(actionGetIssue, userID, issueInputs())
		require.NoError(t, err)
	})

	t.Run("no repository lookup while private repositories are enabled", func(t *testing.T) {
		at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
		userID := at.connect(t, "alice")
		at.gh.reply("GET /api/repos/mattermost/server/issues/5", http.StatusOK, testIssueJSON)

		_, err := at.callAs(actionGetIssue, userID, issueInputs())
		require.NoError(t, err)
		require.Equal(t, []string{"GET /api/repos/mattermost/server/issues/5"}, at.gh.requestLog())
	})

	t.Run("search drops private results while private repositories are disabled", func(t *testing.T) {
		at := newActionTest(t, &Configuration{})
		userID := at.connect(t, "alice")
		at.gh.reply("GET /api/search/issues", http.StatusOK, map[string]any{
			"items": []map[string]any{
				{"number": 1, "title": "Public", "repository_url": "https://api.github.com/repos/a/b"},
				{"number": 2, "title": "Private", "repository_url": "https://api.github.com/repos/a/c", "repository": map[string]any{"private": true}},
			},
		})

		result, err := at.callAs(actionSearchIssues, userID, actions.Fields{"query": actions.Text("x")})
		require.NoError(t, err)
		require.Equal(t, "a/b#1 Public", result.Fields["results"].Text)
	})
}

func TestActionGitHubErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		header   map[string]string
		expected int
		reason   string
	}{
		{name: "not found", status: http.StatusNotFound, expected: http.StatusNotFound, reason: "not_found"},
		{name: "forbidden", status: http.StatusForbidden, expected: http.StatusForbidden, reason: "forbidden"},
		{name: "unprocessable", status: http.StatusUnprocessableEntity, expected: http.StatusUnprocessableEntity, reason: "invalid_request"},
		{name: "server error", status: http.StatusInternalServerError, expected: http.StatusBadGateway, reason: "github_error"},
		{
			name: "rate limited", status: http.StatusForbidden, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "4102444800"},
			expected: http.StatusTooManyRequests, reason: "rate_limited",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
			userID := at.connect(t, "alice")
			at.gh.handle("GET /api/repos/mattermost/server/issues/5", func(w http.ResponseWriter, _ *http.Request) {
				for key, value := range tc.header {
					w.Header().Set(key, value)
				}
				writeJSON(w, tc.status, map[string]any{"message": "failure"})
			})

			_, err := at.callAs(actionGetIssue, userID, issueInputs())
			requireAppError(t, err, tc.expected, tc.reason)
		})
	}

	t.Run("create issue keeps GitHub's status", func(t *testing.T) {
		at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
		userID := at.connect(t, "alice")
		at.api.On("GetUser", userID).Return(&model.User{Id: userID, Username: "alice"}, nil)
		at.gh.reply("POST /api/repos/mattermost/server/issues", http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"})

		_, err := at.callAs(actionCreateIssue, userID, actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "title": actions.Text("t")})
		requireAppError(t, err, http.StatusUnprocessableEntity, "invalid_request")
	})
}

func TestActionTimeout(t *testing.T) {
	at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
	userID := at.connect(t, "alice")
	at.gh.handle("GET /api/repos/mattermost/server/issues/5", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})

	def, ok := busActionByType(actionGetIssue)
	require.True(t, ok)
	def.Descriptor.TimeoutSeconds = 3
	handler := at.p.actionHandler(def)

	start := time.Now()
	_, err := handler(&actions.Context{CallerPluginID: testTrustedPlugin, ActingUserID: userID, ActingAs: model.ActingAsOriginUser}, issueInputs())
	requireAppError(t, err, http.StatusGatewayTimeout, "timeout")
	require.Less(t, time.Since(start), 2500*time.Millisecond)
}

func TestActionDeadline(t *testing.T) {
	require.Equal(t, 13*time.Second, actionDeadline(readActionTimeoutSeconds))
	require.Equal(t, 18*time.Second, actionDeadline(writeActionTimeoutSeconds))
	require.Equal(t, 18*time.Second, actionDeadline(0))
	require.Equal(t, time.Second, actionDeadline(2))
	for _, def := range busActionDefs() {
		require.Less(t, actionDeadline(def.Descriptor.TimeoutSeconds), time.Duration(def.Descriptor.TimeoutSeconds)*time.Second, def.Descriptor.Type)
	}
}

func TestReadActions(t *testing.T) {
	at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
	userID := at.connect(t, "alice")
	at.gh.reply("GET /api/repos/mattermost/server/issues/5", http.StatusOK, testIssueJSON)
	at.gh.reply("GET /api/repos/mattermost/server/pulls/7", http.StatusOK, map[string]any{
		"number": 7, "title": "Fix crash", "body": "Fixes #5<!-- checklist -->", "state": "open", "draft": true,
		"base": map[string]any{"ref": "master"}, "head": map[string]any{"ref": "fix", "sha": "abc"},
		"user":                map[string]any{"login": "author"},
		"requested_reviewers": []map[string]any{{"login": "bob"}},
		"requested_teams":     []map[string]any{{"slug": "core"}},
		"additions":           3, "deletions": 1, "changed_files": 2, "commits": 1, "mergeable_state": "clean",
	})
	at.gh.reply("GET /api/repos/mattermost/server/issues/comments/12", http.StatusOK, map[string]any{
		"id": 12, "body": "Looks good", "user": map[string]any{"login": "bob"},
		"issue_url": "https://api.github.com/repos/mattermost/server/issues/5",
	})
	at.gh.reply("GET /api/repos/mattermost/server/pulls/comments/13", http.StatusOK, map[string]any{
		"id": 13, "body": "Nit", "user": map[string]any{"login": "bob"}, "path": "main.go",
		"pull_request_url": "https://api.github.com/repos/mattermost/server/pulls/7",
	})
	at.gh.reply("GET /api/repos/mattermost/server/actions/runs/44", http.StatusOK, map[string]any{
		"id": 44, "name": "CI", "status": "completed", "conclusion": "failure", "head_branch": "master", "head_sha": "abc", "run_attempt": 1, "event": "push",
	})
	at.gh.reply("GET /api/repos/mattermost/server/actions/runs/44/jobs", http.StatusOK, map[string]any{
		"total_count": 3,
		"jobs": []map[string]any{
			{"name": "lint", "conclusion": "success"},
			{"name": "test", "conclusion": "failure"},
			{"name": "e2e", "conclusion": "timed_out"},
		},
	})

	t.Run("get_issue", func(t *testing.T) {
		result, err := at.callAs(actionGetIssue, userID, issueInputs())
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionGetIssue, result)
		assert.Equal(t, "Steps to reproduce", result.Fields["body"].Text)
		assert.Equal(t, "bug\nui", result.Fields["labels"].Text)
		assert.Equal(t, "alice", result.Fields["assignees"].Text)
		assert.Equal(t, "2026-01-02T03:04:05Z", result.Fields["created_at"].Text)
		assert.False(t, result.Fields["is_pull_request"].Bool)
	})

	t.Run("get_pull_request", func(t *testing.T) {
		result, err := at.callAs(actionGetPullRequest, userID, actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(7)})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionGetPullRequest, result)
		assert.Equal(t, "Fixes #5", result.Fields["body"].Text)
		assert.Equal(t, "bob", result.Fields["requested_reviewers"].Text)
		assert.Equal(t, "core", result.Fields["requested_teams"].Text)
		assert.True(t, result.Fields["draft"].Bool)
	})

	t.Run("get_comment", func(t *testing.T) {
		result, err := at.callAs(actionGetComment, userID, actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "comment_id": actions.Int(12)})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionGetComment, result)
		assert.Equal(t, int64(5), result.Fields["number"].Int)

		result, err = at.callAs(actionGetComment, userID, actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "comment_id": actions.Int(13), "kind": actions.Text("review")})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionGetComment, result)
		assert.Equal(t, int64(7), result.Fields["number"].Int)
		assert.Equal(t, "main.go", result.Fields["path"].Text)
	})

	t.Run("get_workflow_run", func(t *testing.T) {
		result, err := at.callAs(actionGetWorkflowRun, userID, actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "run_id": actions.Int(44)})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionGetWorkflowRun, result)
		assert.Equal(t, "test\ne2e", result.Fields["failed_jobs"].Text)
		assert.Equal(t, "failure", result.Fields["conclusion"].Text)
	})
}

func TestWriteActionsAndLoopGuardMarkers(t *testing.T) {
	at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
	userID := at.connect(t, "alice")
	at.api.On("GetUser", userID).Return(&model.User{Id: userID, Username: "alice"}, nil)

	echo := func(event, origin string) bool {
		return at.p.isAutomationEcho(event, "mattermost", "server", origin)
	}

	t.Run("create_issue marks the new issue", func(t *testing.T) {
		var request map[string]any
		at.gh.handle("POST /api/repos/mattermost/server/issues", func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			require.NoError(t, json.Unmarshal(body, &request))
			writeJSON(w, http.StatusCreated, map[string]any{"number": 9, "html_url": "https://github.com/mattermost/server/issues/9"})
		})

		result, err := at.callAs(actionCreateIssue, userID, actions.Fields{
			"owner": actions.Text("mattermost"), "repo": actions.Text("server"),
			"title": actions.Text("New"), "body": actions.Textarea("Details"),
			"labels": actions.Text("bug, ui, bug"), "assignees": actions.Text("alice"),
		})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionCreateIssue, result)
		require.Equal(t, int64(9), result.Fields["number"].Int)
		require.Equal(t, []any{"bug", "ui"}, request["labels"])
		require.True(t, echo(eventIssueOpened, numberOrigin(9)))
	})

	t.Run("create_issue_comment marks the new comment", func(t *testing.T) {
		at.gh.reply("POST /api/repos/mattermost/server/issues/5/comments", http.StatusCreated, map[string]any{"id": 77, "html_url": "https://github.com/c/77"})

		result, err := at.callAs(actionCreateIssueComment, userID, actions.Fields{
			"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5), "body": actions.Textarea("Thanks"),
		})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionCreateIssueComment, result)
		require.True(t, echo(eventIssueCommentCreated, commentOrigin(77)))
	})

	t.Run("add_labels marks before calling GitHub", func(t *testing.T) {
		at.gh.handle("POST /api/repos/mattermost/server/issues/5/labels", func(w http.ResponseWriter, _ *http.Request) {
			assert.True(t, echo(eventIssueLabeled, labelOrigin(5, "bug")))
			assert.True(t, echo(eventPullRequestLabeled, labelOrigin(5, "help wanted")))
			writeJSON(w, http.StatusOK, []map[string]any{{"name": "bug"}, {"name": "help wanted"}})
		})

		result, err := at.callAs(actionAddLabels, userID, actions.Fields{
			"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5), "labels": actions.Text("Bug\nhelp wanted"),
		})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionAddLabels, result)
		require.Equal(t, "bug\nhelp wanted", result.Fields["labels"].Text)
	})

	t.Run("remove_label", func(t *testing.T) {
		at.gh.reply("DELETE /api/repos/mattermost/server/issues/5/labels/bug", http.StatusOK, []map[string]any{})

		result, err := at.callAs(actionRemoveLabel, userID, actions.Fields{
			"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5), "label": actions.Text("bug"),
		})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionRemoveLabel, result)
		require.True(t, result.Fields["removed"].Bool)
	})

	t.Run("set_issue_state marks before calling GitHub", func(t *testing.T) {
		at.gh.handle("PATCH /api/repos/mattermost/server/issues/5", func(w http.ResponseWriter, r *http.Request) {
			assert.True(t, echo(eventIssueClosed, numberOrigin(5)))
			assert.True(t, echo(eventPullRequestClosed, numberOrigin(5)))
			var request map[string]any
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
			assert.Equal(t, "closed", request["state"])
			assert.Equal(t, "not_planned", request["state_reason"])
			writeJSON(w, http.StatusOK, map[string]any{"state": "closed", "state_reason": "not_planned"})
		})

		result, err := at.callAs(actionSetIssueState, userID, actions.Fields{
			"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(5),
			"state": actions.Text("closed"), "state_reason": actions.Text("not_planned"),
		})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionSetIssueState, result)
		require.Equal(t, "closed", result.Fields["state"].Text)
	})

	t.Run("request_reviewers marks before calling GitHub", func(t *testing.T) {
		at.gh.handle("POST /api/repos/mattermost/server/pulls/7/requested_reviewers", func(w http.ResponseWriter, _ *http.Request) {
			assert.True(t, echo(eventPullRequestReviewRequested, reviewerOrigin(7, "bob")))
			assert.True(t, echo(eventPullRequestReviewRequested, teamReviewerOrigin(7, "core")))
			writeJSON(w, http.StatusCreated, map[string]any{
				"requested_reviewers": []map[string]any{{"login": "bob"}},
				"requested_teams":     []map[string]any{{"slug": "core"}},
			})
		})

		result, err := at.callAs(actionRequestReviewers, userID, actions.Fields{
			"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "number": actions.Int(7),
			"reviewers": actions.Text("Bob"), "team_reviewers": actions.Text("core"),
		})
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionRequestReviewers, result)
		require.Equal(t, "bob", result.Fields["requested_reviewers"].Text)
	})
}

func TestServiceAccountActionChecksActingUserChannelPermission(t *testing.T) {
	at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
	at.serviceUser(t)
	originID, channelID := model.NewId(), model.NewId()
	at.api.On("HasPermissionToChannel", originID, channelID, model.PermissionCreatePost).Return(false)

	_, err := at.callAs(actionCreateIssue, originID, actions.Fields{
		"owner": actions.Text("mattermost"), "repo": actions.Text("server"), "title": actions.Text("t"), "channel_id": actions.Text(channelID),
	})
	requireAppError(t, err, http.StatusForbidden, "forbidden")
	require.Empty(t, at.gh.requestLog())
}

func testHook(id int, events ...string) map[string]any {
	return map[string]any{
		"id": id, "active": true, "events": events,
		"config": map[string]any{"url": "https://mm.example.com/plugins/github/webhook/"},
	}
}

func newWebhookActionTest(t *testing.T) *actionTest {
	t.Helper()
	at := newActionTest(t, &Configuration{EnablePrivateRepo: true, WebhookSecret: "secret"})
	at.api.On("GetConfig").Return(&model.Config{ServiceSettings: model.ServiceSettings{SiteURL: model.NewPointer("https://mm.example.com")}}).Maybe()
	return at
}

func (at *actionTest) connectAdmin(t *testing.T, roles string) string {
	t.Helper()
	userID := at.connect(t, "admin")
	at.api.On("GetUser", userID).Return(&model.User{Id: userID, Roles: roles}, nil)
	return userID
}

func TestGetWebhookStatusAction(t *testing.T) {
	at := newWebhookActionTest(t)
	at.serviceUser(t)
	at.gh.reply("GET /api/repos/mattermost/server/hooks", http.StatusOK, []map[string]any{
		{"id": 1, "config": map[string]any{"url": "https://elsewhere.example.com/hook"}},
		testHook(2, pluginWebhookEvents[1:]...),
	})

	result, err := at.call(actionGetWebhookStatus, model.NewId(), model.ActingAsBot, actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server")})
	require.NoError(t, err)
	at.requireDeclaredResults(t, actionGetWebhookStatus, result)
	assert.True(t, result.Fields["configured"].Bool)
	assert.Equal(t, int64(2), result.Fields["hook_id"].Int)
	assert.Equal(t, webhookLevelRepository, result.Fields["level"].Text)
	assert.Equal(t, pluginWebhookEvents[0], result.Fields["missing_events"].Text)
	assert.True(t, result.Fields["verified"].Bool)
}

func TestEnsureWebhookAction(t *testing.T) {
	repoInputs := actions.Fields{"owner": actions.Text("mattermost"), "repo": actions.Text("server")}

	t.Run("requires a system admin", func(t *testing.T) {
		at := newWebhookActionTest(t)
		userID := at.connectAdmin(t, "system_user")
		_, err := at.callAs(actionEnsureWebhook, userID, repoInputs)
		requireAppError(t, err, http.StatusForbidden, "sysadmin_required")
		require.Empty(t, at.gh.requestLog())
	})

	t.Run("refuses the service account", func(t *testing.T) {
		at := newWebhookActionTest(t)
		at.serviceUser(t)
		_, err := at.call(actionEnsureWebhook, model.NewId(), model.ActingAsBot, repoInputs)
		requireAppError(t, err, http.StatusForbidden, "not_connected")
	})

	t.Run("creates a repository webhook", func(t *testing.T) {
		at := newWebhookActionTest(t)
		userID := at.connectAdmin(t, "system_user system_admin")
		at.gh.reply("GET /api/repos/mattermost/server/hooks", http.StatusOK, []map[string]any{})
		at.gh.reply("GET /api/orgs/mattermost", http.StatusNotFound, map[string]any{"message": "Not Found"})
		var created map[string]any
		at.gh.handle("POST /api/repos/mattermost/server/hooks", func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&created))
			writeJSON(w, http.StatusCreated, testHook(3, pluginWebhookEvents...))
		})

		result, err := at.callAs(actionEnsureWebhook, userID, repoInputs)
		require.NoError(t, err)
		at.requireDeclaredResults(t, actionEnsureWebhook, result)
		assert.True(t, result.Fields["created"].Bool)
		assert.Equal(t, int64(3), result.Fields["hook_id"].Int)
		assert.Empty(t, result.Fields["missing_events"].Text)
		config := created["config"].(map[string]any)
		assert.Equal(t, "https://mm.example.com/plugins/github/webhook", config["url"])
		assert.Equal(t, "secret", config["secret"])
	})

	t.Run("repairs an existing webhook instead of adding one", func(t *testing.T) {
		at := newWebhookActionTest(t)
		userID := at.connectAdmin(t, "system_admin")
		hook := testHook(4, "push")
		hook["active"] = false
		at.gh.reply("GET /api/repos/mattermost/server/hooks", http.StatusOK, []map[string]any{hook})
		var edit map[string]any
		at.gh.handle("PATCH /api/repos/mattermost/server/hooks/4", func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&edit))
			writeJSON(w, http.StatusOK, testHook(4, pluginWebhookEvents...))
		})

		result, err := at.callAs(actionEnsureWebhook, userID, repoInputs)
		require.NoError(t, err)
		assert.True(t, result.Fields["updated"].Bool)
		assert.False(t, result.Fields["created"].Bool)
		assert.Equal(t, true, edit["active"])
		assert.Len(t, edit["events"], len(pluginWebhookEvents))
		assert.NotContains(t, at.gh.requestLog(), "POST /api/repos/mattermost/server/hooks")
	})

	t.Run("refuses to create when the organization's webhooks can't be checked", func(t *testing.T) {
		at := newWebhookActionTest(t)
		userID := at.connectAdmin(t, "system_admin")
		at.gh.reply("GET /api/repos/mattermost/server/hooks", http.StatusOK, []map[string]any{})
		at.gh.reply("GET /api/orgs/mattermost", http.StatusOK, map[string]any{"login": "mattermost"})
		at.gh.reply("GET /api/orgs/mattermost/hooks", http.StatusForbidden, map[string]any{"message": "Must have admin rights"})

		_, err := at.callAs(actionEnsureWebhook, userID, repoInputs)
		requireAppError(t, err, http.StatusConflict, "webhook_unverifiable")
		assert.NotContains(t, at.gh.requestLog(), "POST /api/repos/mattermost/server/hooks")
	})

	t.Run("uses an existing organization webhook", func(t *testing.T) {
		at := newWebhookActionTest(t)
		userID := at.connectAdmin(t, "system_admin")
		at.gh.reply("GET /api/repos/mattermost/server/hooks", http.StatusOK, []map[string]any{})
		at.gh.reply("GET /api/orgs/mattermost", http.StatusOK, map[string]any{"login": "mattermost"})
		at.gh.reply("GET /api/orgs/mattermost/hooks", http.StatusOK, []map[string]any{testHook(5, "*")})

		result, err := at.callAs(actionEnsureWebhook, userID, repoInputs)
		require.NoError(t, err)
		assert.Equal(t, webhookLevelOrganization, result.Fields["level"].Text)
		assert.False(t, result.Fields["created"].Bool)
		assert.False(t, result.Fields["updated"].Bool)
	})

	t.Run("organization webhook for a user account", func(t *testing.T) {
		at := newWebhookActionTest(t)
		userID := at.connectAdmin(t, "system_admin")
		at.gh.reply("GET /api/orgs/someone", http.StatusNotFound, map[string]any{"message": "Not Found"})

		_, err := at.callAs(actionEnsureWebhook, userID, actions.Fields{"owner": actions.Text("someone")})
		requireAppError(t, err, http.StatusBadRequest, "invalid_input")
	})
}

func TestWebhookSetupEnsureAllowUnverified(t *testing.T) {
	at := newWebhookActionTest(t)
	userID := at.connect(t, "admin")
	at.gh.reply("GET /api/repos/mattermost/server/hooks", http.StatusOK, []map[string]any{})
	at.gh.reply("GET /api/orgs/mattermost", http.StatusOK, map[string]any{"login": "mattermost"})
	at.gh.reply("GET /api/orgs/mattermost/hooks", http.StatusNotFound, map[string]any{"message": "Not Found"})
	at.gh.reply("POST /api/repos/mattermost/server/hooks", http.StatusCreated, testHook(6, pluginWebhookEvents...))

	info, apiErr := at.p.getGitHubUserInfo(userID)
	require.Nil(t, apiErr)
	identity := &actionIdentity{userID: userID, info: info}
	setup, appErr := at.p.actionWebhookSetup(t.Context(), actionEnsureWebhook, identity)
	require.Nil(t, appErr)

	result, err := setup.ensure("mattermost", "server", true)
	require.NoError(t, err)
	require.True(t, result.Created)
	require.Equal(t, webhookLevelRepository, result.Level)
}

func TestParseListInput(t *testing.T) {
	require.Equal(t, []string{"a", "b"}, parseListInput(" a, b ,a,"))
	require.Equal(t, []string{"help wanted", "a,b"}, parseListInput("help wanted\na,b\n\n"))
	require.Nil(t, parseListInput(" "))
}

func TestRepoFromAPIURL(t *testing.T) {
	owner, repo := repoFromAPIURL("https://ghe.example.com/api/v3/repos/Mattermost/Server")
	require.Equal(t, "mattermost", owner)
	require.Equal(t, "server", repo)
	owner, repo = repoFromAPIURL("https://example.com/other")
	require.Empty(t, owner)
	require.Empty(t, repo)
}

func TestActionCallRequiresActivePlugin(t *testing.T) {
	p, _ := newBusTestPlugin(t, &Configuration{EventBusTrustedPluginIds: testTrustedPlugin})
	p.client = nil
	_, err := p.OnActionCall(&plugin.Context{}, &model.ActionCall{Action: actionGetIssue, CallerPluginID: testTrustedPlugin})
	requireAppError(t, err, http.StatusServiceUnavailable, "not_ready")
}

func TestActionHandlerRechecksTrust(t *testing.T) {
	at := newActionTest(t, &Configuration{EnablePrivateRepo: true})
	userID := at.connect(t, "alice")
	config := at.p.getConfiguration().Clone()
	config.EventBusTrustedPluginIds = "com.example.other"
	at.p.setConfiguration(config)

	def, _ := busActionByType(actionGetIssue)
	_, err := at.p.actionHandler(def)(&actions.Context{CallerPluginID: testTrustedPlugin, ActingUserID: userID, ActingAs: model.ActingAsOriginUser}, issueInputs())
	requireAppError(t, err, http.StatusForbidden, "caller_not_trusted")
	at.api.AssertNotCalled(t, "GetUserByUsername", mock.Anything)
}
