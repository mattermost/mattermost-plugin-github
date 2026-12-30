// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/golang/mock/gomock"
	"github.com/google/go-github/v54/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"

	"github.com/mattermost/mattermost-plugin-github/server/mocks"
)

func testRepo() *github.Repository {
	return &github.Repository{Name: new("Server"), FullName: new("Mattermost/Server"), Owner: &github.User{Login: new("Mattermost")}}
}

func testSender() *github.User {
	return &github.User{Login: new("octocat"), Type: new("User")}
}

func testIssuesEvent(action string) *github.IssuesEvent {
	return &github.IssuesEvent{
		Action: new(action),
		Repo:   testRepo(),
		Sender: testSender(),
		Issue: &github.Issue{
			Number:      new(5),
			Title:       new("Crash on login"),
			Body:        new("  Steps:\n1. Log in\n"),
			HTMLURL:     new("https://github.com/Mattermost/Server/issues/5"),
			User:        &github.User{Login: new("author")},
			Labels:      []*github.Label{{Name: new("Bug")}, {Name: new("Triage")}},
			Assignees:   []*github.User{{Login: new("assignee")}, {Login: new("helper")}},
			Milestone:   &github.Milestone{Title: new("v10.0")},
			StateReason: new("completed"),
		},
		Assignee: &github.User{Login: new("assignee")},
		Label:    &github.Label{Name: new("Bug")},
	}
}

func testPullRequestEvent(action string) *github.PullRequestEvent {
	return &github.PullRequestEvent{
		Action: new(action),
		Repo:   testRepo(),
		Sender: testSender(),
		PullRequest: &github.PullRequest{
			Number: new(7),
			User:   &github.User{Login: new("author")},
			Base:   &github.PullRequestBranch{Ref: new("master")},
			Head:   &github.PullRequestBranch{Ref: new("feature")},
			Merged: new(true),
		},
		RequestedReviewer: &github.User{Login: new("reviewer")},
		Label:             &github.Label{Name: new("Bug")},
	}
}

func testPushEvent() *github.PushEvent {
	return &github.PushEvent{
		Ref:     new("refs/heads/master"),
		Before:  new("aaa"),
		After:   new("bbb"),
		Size:    new(2),
		Forced:  new(true),
		Repo:    &github.PushEventRepository{FullName: new("Mattermost/Server")},
		Sender:  testSender(),
		Commits: []*github.HeadCommit{{}, {}},
	}
}

func TestEmitWebhookEventMappings(t *testing.T) {
	teamRequest := testPullRequestEvent("review_requested")
	teamRequest.RequestedReviewer = nil
	teamRequest.RequestedTeam = &github.Team{Slug: new("core")}

	for _, tc := range []struct {
		name     string
		event    any
		expected string
		fields   map[string]model.EventValue
	}{
		{
			name: "pull request opened", event: testPullRequestEvent("opened"), expected: eventPullRequestOpened,
			fields: map[string]model.EventValue{"number": model.EventIntValue(7), "author_login": model.EventTextValue("author"), "base_ref": model.EventTextValue("master"), "head_ref": model.EventTextValue("feature")},
		},
		{
			name: "pull request closed", event: testPullRequestEvent("closed"), expected: eventPullRequestClosed,
			fields: map[string]model.EventValue{"merged": model.EventBoolValue(true)},
		},
		{name: "pull request reopened", event: testPullRequestEvent("reopened"), expected: eventPullRequestReopened},
		{name: "pull request ready for review", event: testPullRequestEvent("ready_for_review"), expected: eventPullRequestReadyForReview},
		{
			name: "pull request review requested", event: testPullRequestEvent("review_requested"), expected: eventPullRequestReviewRequested,
			fields: map[string]model.EventValue{"reviewer_login": model.EventTextValue("reviewer")},
		},
		{
			name: "pull request team review requested", event: teamRequest, expected: eventPullRequestReviewRequested,
			fields: map[string]model.EventValue{"team_slug": model.EventTextValue("core")},
		},
		{
			name: "pull request labeled", event: testPullRequestEvent("labeled"), expected: eventPullRequestLabeled,
			fields: map[string]model.EventValue{"label": model.EventTextValue("Bug")},
		},
		{
			name: "review submitted", event: &github.PullRequestReviewEvent{
				Action: new("submitted"), Repo: testRepo(), Sender: testSender(),
				PullRequest: &github.PullRequest{Number: new(7), User: &github.User{Login: new("author")}},
				Review:      &github.PullRequestReview{ID: github.Int64(99), State: new("APPROVED")},
			}, expected: eventPullRequestReviewSubmitted,
			fields: map[string]model.EventValue{"review_id": model.EventIntValue(99), "state": model.EventTextValue("approved")},
		},
		{
			name: "review comment created", event: &github.PullRequestReviewCommentEvent{
				Action: new("created"), Repo: testRepo(), Sender: testSender(),
				PullRequest: &github.PullRequest{Number: new(7)},
				Comment:     &github.PullRequestComment{ID: github.Int64(11), InReplyTo: github.Int64(10)},
			}, expected: eventPullRequestReviewComment,
			fields: map[string]model.EventValue{"comment_id": model.EventIntValue(11), "in_reply_to_id": model.EventIntValue(10)},
		},
		{
			name: "issue opened", event: testIssuesEvent("opened"), expected: eventIssueOpened,
			fields: map[string]model.EventValue{
				"number":       model.EventIntValue(5),
				"author_login": model.EventTextValue("author"),
				"title":        model.EventTextValue("Crash on login"),
				"body":         model.EventTextValue("Steps:\n1. Log in"),
				"html_url":     model.EventTextValue("https://github.com/Mattermost/Server/issues/5"),
				"labels":       model.EventTextValue("Bug\nTriage"),
				"assignees":    model.EventTextValue("assignee\nhelper"),
				"milestone":    model.EventTextValue("v10.0"),
			},
		},
		{
			name: "issue closed", event: testIssuesEvent("closed"), expected: eventIssueClosed,
			fields: map[string]model.EventValue{"state_reason": model.EventTextValue("completed"), "title": model.EventTextValue("Crash on login")},
		},
		{name: "issue reopened", event: testIssuesEvent("reopened"), expected: eventIssueReopened, fields: map[string]model.EventValue{"title": model.EventTextValue("Crash on login")}},
		{
			name: "issue assigned", event: testIssuesEvent("assigned"), expected: eventIssueAssigned,
			fields: map[string]model.EventValue{"assignee_login": model.EventTextValue("assignee"), "labels": model.EventTextValue("Bug\nTriage")},
		},
		{
			name: "issue labeled", event: testIssuesEvent("labeled"), expected: eventIssueLabeled,
			fields: map[string]model.EventValue{"label": model.EventTextValue("Bug"), "html_url": model.EventTextValue("https://github.com/Mattermost/Server/issues/5")},
		},
		{
			name: "issue comment created", event: &github.IssueCommentEvent{
				Action: new("created"), Repo: testRepo(), Sender: testSender(),
				Issue:   &github.Issue{Number: new(5), PullRequestLinks: &github.PullRequestLinks{URL: new("u")}},
				Comment: &github.IssueComment{ID: github.Int64(12)},
			}, expected: eventIssueCommentCreated,
			fields: map[string]model.EventValue{"comment_id": model.EventIntValue(12), "is_pull_request": model.EventBoolValue(true)},
		},
		{
			name: "push", event: testPushEvent(), expected: eventPush,
			fields: map[string]model.EventValue{"ref": model.EventTextValue("refs/heads/master"), "commit_count": model.EventIntValue(2), "forced": model.EventBoolValue(true)},
		},
		{
			name: "ref created", event: &github.CreateEvent{Ref: new("v1"), RefType: new("tag"), Repo: testRepo(), Sender: testSender()},
			expected: eventRefCreated, fields: map[string]model.EventValue{"ref": model.EventTextValue("v1"), "ref_type": model.EventTextValue("tag")},
		},
		{
			name: "ref deleted", event: &github.DeleteEvent{Ref: new("feature"), RefType: new("branch"), Repo: testRepo(), Sender: testSender()},
			expected: eventRefDeleted, fields: map[string]model.EventValue{"ref": model.EventTextValue("feature")},
		},
		{
			name: "release published", event: &github.ReleaseEvent{
				Action: new("published"), Repo: testRepo(), Sender: testSender(),
				Release: &github.RepositoryRelease{ID: github.Int64(3), TagName: new("v1.0.0"), Prerelease: new(true)},
			}, expected: eventReleasePublished,
			fields: map[string]model.EventValue{"release_id": model.EventIntValue(3), "tag": model.EventTextValue("v1.0.0"), "prerelease": model.EventBoolValue(true)},
		},
		{
			name: "workflow run completed", event: &github.WorkflowRunEvent{
				Action: new("completed"), Repo: testRepo(), Sender: testSender(),
				WorkflowRun: &github.WorkflowRun{ID: github.Int64(44), WorkflowID: github.Int64(4), Conclusion: new("failure"), HeadBranch: new("master"), HeadSHA: new("abc"), RunAttempt: new(2), Event: new("push")},
			}, expected: eventWorkflowRunCompleted,
			fields: map[string]model.EventValue{"run_id": model.EventIntValue(44), "conclusion": model.EventTextValue("failure"), "run_attempt": model.EventIntValue(2), "trigger_event": model.EventTextValue("push")},
		},
		{name: "discussion created", event: &github.DiscussionEvent{
			Action: new("created"), Repo: testRepo(), Sender: testSender(), Discussion: &github.Discussion{Number: new(8)},
		}, expected: eventDiscussionCreated, fields: map[string]model.EventValue{"number": model.EventIntValue(8)}},
		{name: "discussion comment created", event: &github.DiscussionCommentEvent{
			Action: new("created"), Repo: testRepo(), Sender: testSender(),
			Discussion: &github.Discussion{Number: new(8)}, Comment: &github.CommentDiscussion{ID: github.Int64(13)},
		}, expected: eventDiscussionCommentCreated, fields: map[string]model.EventValue{"comment_id": model.EventIntValue(13)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, api := newBusTestPlugin(t, &Configuration{})
			rec := expectEventBus(api)
			expectEmits(api, rec, nil)
			p.startEventBus()

			p.emitWebhookEvent(tc.event, "delivery-1")

			emits := rec.emitted()
			require.Len(t, emits, 1)
			e := emits[0]
			require.Equal(t, tc.expected, e.name)
			require.Nil(t, e.opts, "webhook events have no origin user")
			requireValidPayload(t, rec, e)

			assert.Equal(t, "mattermost", e.payload["owner"].Text)
			assert.Equal(t, "server", e.payload["repo"].Text)
			assert.Equal(t, "octocat", e.payload["sender_login"].Text)
			assert.False(t, e.payload["sender_is_bot"].Bool)
			assert.False(t, e.payload["from_automation"].Bool)
			assert.Equal(t, "delivery-1", e.payload["delivery_id"].Text)
			for key, value := range tc.fields {
				assert.Equal(t, value, e.payload[key], key)
			}
		})
	}
}

func TestEmitWebhookEventIgnoresUnmappedEvents(t *testing.T) {
	for name, event := range map[string]any{
		"pull request edited":    testPullRequestEvent("edited"),
		"pull request unlabeled": testPullRequestEvent("unlabeled"),
		"issue edited":           testIssuesEvent("edited"),
		"issue unassigned":       testIssuesEvent("unassigned"),
		"issue comment edited":   &github.IssueCommentEvent{Action: new("edited"), Repo: testRepo(), Sender: testSender()},
		"review dismissed":       &github.PullRequestReviewEvent{Action: new("dismissed"), Repo: testRepo(), Sender: testSender()},
		"release created":        &github.ReleaseEvent{Action: new("created"), Repo: testRepo(), Sender: testSender()},
		"workflow run requested": &github.WorkflowRunEvent{Action: new("requested"), Repo: testRepo(), Sender: testSender()},
		"workflow job":           &github.WorkflowJobEvent{Action: new("completed"), Repo: testRepo(), Sender: testSender()},
		"discussion answered":    &github.DiscussionEvent{Action: new("answered"), Repo: testRepo(), Sender: testSender()},
		"star":                   &github.StarEvent{Action: new("created"), Repo: testRepo()},
		"ping":                   &github.PingEvent{},
		"no repository":          &github.IssuesEvent{Action: new("opened"), Sender: testSender()},
	} {
		t.Run(name, func(t *testing.T) {
			p, api := newBusTestPlugin(t, &Configuration{})
			rec := expectEventBus(api)
			expectEmits(api, rec, nil).Maybe()
			p.startEventBus()

			p.emitWebhookEvent(event, "delivery")
			require.Empty(t, rec.emitted())
		})
	}
}

func TestEmitWebhookEventResolvesMattermostUsers(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{})
	rec := expectEventBus(api)
	expectEmits(api, rec, nil)
	p.startEventBus()

	senderID, assigneeID := model.NewId(), model.NewId()
	require.NoError(t, p.storeGitHubToUserIDMapping("octocat", senderID))
	require.NoError(t, p.storeGitHubToUserIDMapping("assignee", assigneeID))
	require.NoError(t, p.storeGitHubToUserIDMapping("author", "not-a-valid-id"))

	event := testIssuesEvent("assigned")
	event.Sender.Type = new("Bot")
	p.emitWebhookEvent(event, "")

	emits := rec.emitted()
	require.Len(t, emits, 1)
	payload := emits[0].payload
	require.Equal(t, senderID, payload["sender_user_id"].Text)
	require.Equal(t, assigneeID, payload["assignee_user_id"].Text)
	require.NotContains(t, payload, "author_user_id")
	require.True(t, payload["sender_is_bot"].Bool)
	require.NotContains(t, payload, "delivery_id")
	requireValidPayload(t, rec, emits[0])
}

func TestEmitIssueOpenedMetadata(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{})
	rec := expectEventBus(api)
	expectEmits(api, rec, nil)
	p.startEventBus()

	authorID := model.NewId()
	require.NoError(t, p.storeGitHubToUserIDMapping("author", authorID))

	event := testIssuesEvent("opened")
	event.Issue.Title = new(strings.Repeat("ü", model.EventTextMaxRunes+10))
	event.Issue.Body = new(strings.Repeat("a", 5000))
	event.Issue.Labels = []*github.Label{{Name: new(strings.Repeat("x", model.EventTextMaxRunes))}, {Name: new("Bug")}}
	event.Issue.Assignees = nil
	event.Issue.Milestone = nil
	p.emitWebhookEvent(event, "")

	emits := rec.emitted()
	require.Len(t, emits, 1)
	payload := emits[0].payload
	requireValidPayload(t, rec, emits[0])

	assert.Equal(t, authorID, payload["author_user_id"].Text)
	title := payload["title"].Text
	assert.Equal(t, model.EventTextMaxRunes, utf8.RuneCountInString(title))
	assert.True(t, strings.HasSuffix(title, "…"))
	body := payload["body"].Text
	assert.Equal(t, model.EventTextMaxRunes, utf8.RuneCountInString(body))
	assert.True(t, strings.HasSuffix(body, "…"))
	assert.NotContains(t, payload, "labels", "a clipped label list would mislead filters")
	assert.Equal(t, model.EventTextValue(""), payload["assignees"])
	assert.NotContains(t, payload, "milestone")
}

func TestEmitWebhookEventHonorsOrgLock(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{GitHubOrg: "mattermost"})
	rec := expectEventBus(api)
	expectEmits(api, rec, nil)
	p.startEventBus()

	other := testIssuesEvent("opened")
	other.Repo = &github.Repository{FullName: new("someone/else")}
	p.emitWebhookEvent(other, "")
	require.Empty(t, rec.emitted())

	p.emitWebhookEvent(testIssuesEvent("opened"), "")
	require.Len(t, rec.emitted(), 1)
}

func TestEmitWebhookEventDoesNoWorkWhenNotRegistered(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{})
	ctrl := gomock.NewController(t)
	// Any KV access fails the test.
	p.store = mocks.NewMockKvStore(ctrl)
	api.On("ListEventContributions", (*model.EventCatalogOptions)(nil)).Return(nil, nil).Once()
	p.startEventBus()

	p.emitWebhookEvent(testIssuesEvent("assigned"), "delivery")
	api.AssertNotCalled(t, "EmitEvent", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestWebhookFromAutomationMarkers(t *testing.T) {
	p, api := newBusTestPlugin(t, &Configuration{})
	rec := expectEventBus(api)
	expectEmits(api, rec, nil)
	p.startEventBus()

	p.markAutomation("mattermost", "server", labelOrigin(5, "BUG"), eventIssueLabeled)
	p.markAutomation("Mattermost", "Server", numberOrigin(5), eventIssueClosed)

	p.emitWebhookEvent(testIssuesEvent("labeled"), "")
	p.emitWebhookEvent(testIssuesEvent("closed"), "")
	p.emitWebhookEvent(testIssuesEvent("reopened"), "")
	other := testIssuesEvent("labeled")
	other.Label.Name = new("enhancement")
	p.emitWebhookEvent(other, "")
	pr := testPullRequestEvent("labeled")
	pr.PullRequest.Number = new(5)
	p.emitWebhookEvent(pr, "")

	emits := rec.emitted()
	require.Len(t, emits, 5)
	assert.True(t, emits[0].payload["from_automation"].Bool, "marked label")
	assert.True(t, emits[1].payload["from_automation"].Bool, "marked close")
	assert.False(t, emits[2].payload["from_automation"].Bool, "reopen was not marked")
	assert.False(t, emits[3].payload["from_automation"].Bool, "other label was not marked")
	assert.False(t, emits[4].payload["from_automation"].Bool, "pull request label was not marked")
}

type recordingStore struct {
	pluginapi.MemoryStore
	options map[string]pluginapi.KVSetOptions
}

func (s *recordingStore) Set(key string, value any, options ...pluginapi.KVSetOption) (bool, error) {
	var opts pluginapi.KVSetOptions
	for _, o := range options {
		o(&opts)
	}
	if s.options == nil {
		s.options = map[string]pluginapi.KVSetOptions{}
	}
	s.options[key] = opts
	return s.MemoryStore.Set(key, value, options...)
}

func TestAutomationMarkersExpire(t *testing.T) {
	p, _ := newBusTestPlugin(t, &Configuration{})
	store := &recordingStore{}
	p.store = store

	p.markAutomation("mattermost", "server", numberOrigin(1), eventIssueClosed, eventPullRequestClosed)
	require.Len(t, store.options, 2)
	for key, opts := range store.options {
		require.Contains(t, key, automationMarkerPrefix)
		require.LessOrEqual(t, len(key), model.KeyValueKeyMaxRunes)
		require.Equal(t, int64(automationMarkerTTL.Seconds()), opts.ExpireInSeconds)
	}
	require.True(t, p.isAutomationEcho(eventPullRequestClosed, "mattermost", "server", numberOrigin(1)))
	require.False(t, p.isAutomationEcho(eventPullRequestClosed, "mattermost", "server", numberOrigin(2)))
}

func signedWebhookRequest(t *testing.T, secret, eventType string, event any) *http.Request {
	t.Helper()
	body, err := json.Marshal(event)
	require.NoError(t, err)
	signature, err := signBody([]byte(secret), body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", eventType)
	req.Header.Set("X-GitHub-Delivery", "delivery-42")
	req.Header.Set("X-Hub-Signature", "sha1="+hex.EncodeToString(signature))
	return req
}

func TestHandleWebhookEmitsBusEvent(t *testing.T) {
	const secret = "webhook-secret"

	t.Run("public repository", func(t *testing.T) {
		p, api := newBusTestPlugin(t, &Configuration{WebhookSecret: secret})
		rec := expectEventBus(api)
		expectEmits(api, rec, nil)
		p.startEventBus()

		event := testPushEvent()
		event.Repo.Name = new("Server")
		event.Repo.Owner = &github.User{Login: new("Mattermost")}
		w := httptest.NewRecorder()
		p.handleWebhook(w, signedWebhookRequest(t, secret, "push", event))

		require.Equal(t, http.StatusOK, w.Code)
		emits := rec.emitted()
		require.Len(t, emits, 1)
		require.Equal(t, eventPush, emits[0].name)
		require.Equal(t, "delivery-42", emits[0].payload["delivery_id"].Text)
	})

	t.Run("private repository while private repositories are disabled", func(t *testing.T) {
		p, api := newBusTestPlugin(t, &Configuration{WebhookSecret: secret})
		rec := expectEventBus(api)
		expectEmits(api, rec, nil).Maybe()
		p.startEventBus()

		event := testPushEvent()
		event.Repo.Private = new(true)
		w := httptest.NewRecorder()
		p.handleWebhook(w, signedWebhookRequest(t, secret, "push", event))
		require.Empty(t, rec.emitted())
	})

	t.Run("bad signature", func(t *testing.T) {
		p, api := newBusTestPlugin(t, &Configuration{WebhookSecret: secret})
		rec := expectEventBus(api)
		expectEmits(api, rec, nil).Maybe()
		p.startEventBus()

		w := httptest.NewRecorder()
		p.handleWebhook(w, signedWebhookRequest(t, "wrong", "push", testPushEvent()))
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.Empty(t, rec.emitted())
	})
}
