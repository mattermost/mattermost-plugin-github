// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"context"
	"fmt"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/google/go-github/v54/github"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost-plugin-github/server/mocks"

	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
)

const (
	MockUserID         = "mockUserID"
	MockUsername       = "mockUsername"
	MockAccessToken    = "mockAccessToken"
	MockChannelID      = "mockChannelID"
	MockCreatorID      = "mockCreatorID"
	MockBotID          = "mockBotID"
	MockOrg            = "mockOrg"
	MockSender         = "mockSender"
	MockPostMessage    = "mockPostMessage"
	MockOrgRepo        = "mockOrg/mockRepo"
	MockHead           = "mockHead"
	MockRepoName       = "mockRepoName"
	MockEventReference = "refs/heads/main"
	MockUserLogin      = "mockUser"
	MockBranch         = "mockBranch"
	MockRepo           = "mockRepo"
	MockIssueAuthor    = "issueAuthor"
	GithubBaseURL      = "https://github.com/"
)

type GitHubUserResponse struct {
	Username string `json:"username"`
}

func GetMockGHUserInfo(p *Plugin) (*GitHubUserInfo, error) {
	encryptionKey := "dummyEncryptKey1"
	p.setConfiguration(&Configuration{EncryptionKey: encryptionKey})
	encryptedToken, err := encrypt([]byte(encryptionKey), MockAccessToken)
	if err != nil {
		return nil, err
	}
	gitHubUserInfo := &GitHubUserInfo{
		UserID:         MockUserID,
		GitHubUsername: MockUsername,
		Token:          &oauth2.Token{AccessToken: encryptedToken},
		Settings:       &UserSettings{},
	}

	return gitHubUserInfo, nil
}

func GetTestSetup(t *testing.T) (*mocks.MockKvStore, *plugintest.API, *mocks.MockLogger, *mocks.MockLogger, *Context) {
	mockCtrl := gomock.NewController(t)
	defer mockCtrl.Finish()
	mockKvStore := mocks.NewMockKvStore(mockCtrl)
	mockAPI := &plugintest.API{}
	mockLogger := mocks.NewMockLogger(mockCtrl)
	mockLoggerWith := mocks.NewMockLogger(mockCtrl)
	mockContext := GetMockContext(mockLogger)

	return mockKvStore, mockAPI, mockLogger, mockLoggerWith, &mockContext
}

func GetMockContext(mockLogger *mocks.MockLogger) Context {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	return Context{
		Ctx:    ctx,
		UserID: MockUserID,
		Log:    mockLogger,
	}
}

func GetMockUserContext(p *Plugin, mockLogger *mocks.MockLogger) (*UserContext, error) {
	mockGHUserInfo, err := GetMockGHUserInfo(p)
	if err != nil {
		return nil, err
	}

	mockUserContext := &UserContext{
		GetMockContext(mockLogger),
		mockGHUserInfo,
	}

	return mockUserContext, nil
}

func GetMockPushEvent() *github.PushEvent {
	return &github.PushEvent{
		PushID: github.Int64(1),
		Head:   new(MockHead),
		Repo: &github.PushEventRepository{
			Name:     new(MockRepoName),
			FullName: new(MockOrgRepo),
			Private:  new(false),
			HTMLURL:  new(fmt.Sprintf("%s/%s", GithubBaseURL, MockOrgRepo)),
		},
		Ref:     new(MockEventReference),
		Compare: new("%s%s/compare/old...new"),
		Sender: &github.User{
			Login: new(MockUserLogin),
		},
		Commits: []*github.HeadCommit{
			{
				ID:      new("abcdef123456"),
				URL:     new(fmt.Sprintf("%s%s/commit/abcdef123456", GithubBaseURL, MockOrgRepo)),
				Message: new("Initial commit"),
				Author: &github.CommitAuthor{
					Name: new("John Doe"),
				},
			},
			{
				ID:      new("123456abcdef"),
				URL:     new(fmt.Sprintf("%s%s/commit/123456abcdef", GithubBaseURL, MockOrgRepo)),
				Message: new("Update README"),
				Author: &github.CommitAuthor{
					Name: new("Jane Smith"),
				},
			},
		},
	}
}

func GetMockPushEventWithoutCommit() *github.PushEvent {
	return &github.PushEvent{
		PushID: github.Int64(1),
		Head:   new(MockHead),
		Repo: &github.PushEventRepository{
			Name:     new(MockRepoName),
			FullName: new(MockOrgRepo),
			Private:  new(false),
			HTMLURL:  new(fmt.Sprintf("%s%s", GithubBaseURL, MockOrgRepo)),
		},
		Ref:     new(MockEventReference),
		Compare: new(fmt.Sprintf("%s%s/compare/old...new", GithubBaseURL, MockOrgRepo)),
		Sender: &github.User{
			Login: new(MockUserLogin),
		},
	}
}

func GetMockSubscriptions() *Subscriptions {
	return &Subscriptions{
		Repositories: map[string][]*Subscription{
			"mockorg/mockrepo": {
				{
					ChannelID:  "channel1",
					CreatorID:  "user1",
					Features:   Features("pushes"),
					Flags:      SubscriptionFlags{},
					Repository: MockOrgRepo,
				},
				{
					ChannelID:  "channel2",
					CreatorID:  "user2",
					Features:   Features("creates"),
					Flags:      SubscriptionFlags{},
					Repository: MockOrgRepo,
				},
				{
					ChannelID:  "channel2",
					CreatorID:  "user3",
					Features:   Features("deletes"),
					Flags:      SubscriptionFlags{},
					Repository: MockOrgRepo,
				},
				{
					ChannelID:  "channel4",
					CreatorID:  "user4",
					Features:   Features("issue_comments"),
					Flags:      SubscriptionFlags{},
					Repository: MockOrgRepo,
				},
				{
					ChannelID:  "channel5",
					CreatorID:  "user5",
					Features:   Features("pull_reviews"),
					Flags:      SubscriptionFlags{},
					Repository: MockOrgRepo,
				},
			},
		},
	}
}

func GetMockCreateEvent() *github.CreateEvent {
	return &github.CreateEvent{
		Ref:     new("v1.0.0"),
		RefType: new("tag"),
		Repo: &github.Repository{
			Name:     new(MockRepoName),
			FullName: new(MockOrgRepo),
			Private:  new(false),
			HTMLURL:  new(fmt.Sprintf("%s%s", GithubBaseURL, MockOrgRepo)),
		},
		Sender: &github.User{
			Login: new(MockUserLogin),
		},
	}
}

func GetMockCreateEventWithUnsupportedRefType() *github.CreateEvent {
	return &github.CreateEvent{
		Ref:     new("feature/new-feature"),
		RefType: new("unsupported"),
		Repo: &github.Repository{
			Name:     new(MockRepoName),
			FullName: new(MockOrgRepo),
			Private:  new(false),
			HTMLURL:  new(fmt.Sprintf("%s%s", GithubBaseURL, MockOrgRepo)),
		},
		Sender: &github.User{
			Login: new(MockUserLogin),
		},
	}
}

func GetMockDeleteEvent() *github.DeleteEvent {
	return &github.DeleteEvent{
		Ref:     new(MockBranch),
		RefType: new("branch"),
		Repo: &github.Repository{
			Name:     new(MockRepoName),
			FullName: new(MockOrgRepo),
			Private:  new(false),
			HTMLURL:  new(fmt.Sprintf("%s%s", GithubBaseURL, MockOrgRepo)),
		},
		Sender: &github.User{
			Login: new(MockUserLogin),
		},
	}
}

func GetMockDeleteEventWithInvalidType() *github.DeleteEvent {
	return &github.DeleteEvent{
		Ref:     new(MockBranch),
		RefType: new("invalidType"),
		Repo: &github.Repository{
			Name:     new(MockRepoName),
			FullName: new(MockOrgRepo),
			Private:  new(false),
			HTMLURL:  new(fmt.Sprintf("%s%s", GithubBaseURL, MockOrgRepo)),
		},
		Sender: &github.User{
			Login: new(MockUserLogin),
		},
	}
}

func GetMockPullRequestReviewEvent(action, state, repo string, isPrivate bool, reviewer, author string) *github.PullRequestReviewEvent {
	return &github.PullRequestReviewEvent{
		Action: new(action),
		Repo: &github.Repository{
			Name:     new(repo),
			FullName: new(MockOrgRepo),
			Private:  new(isPrivate),
			HTMLURL:  new(fmt.Sprintf("%s%s", GithubBaseURL, MockOrgRepo)),
		},
		Sender: &github.User{Login: new(reviewer)},
		Review: &github.PullRequestReview{
			User: &github.User{
				Login: new(reviewer),
			},
			State: new(state),
		},
		PullRequest: &github.PullRequest{
			User: &github.User{Login: new(author)},
		},
	}
}

func GetMockPullRequestReviewCommentEvent(action, body, sender string) *github.PullRequestReviewCommentEvent {
	return &github.PullRequestReviewCommentEvent{
		Action: new(action),
		Repo: &github.Repository{
			Name:     new(MockRepoName),
			FullName: new(MockOrgRepo),
			Private:  new(false),
			HTMLURL:  new(fmt.Sprintf("%s%s", GithubBaseURL, MockOrgRepo)),
		},
		Comment: &github.PullRequestComment{
			ID:      github.Int64(12345),
			Body:    new(body),
			HTMLURL: new(fmt.Sprintf("%s%s/pull/1#discussion_r12345", GithubBaseURL, MockOrgRepo)),
		},
		Sender: &github.User{
			Login: new(sender),
		},
		PullRequest: &github.PullRequest{
			User: &github.User{Login: new(MockIssueAuthor)},
		},
	}
}

func GetMockPullRequestReviewCommentReplyEvent(action, body, sender string, replyTo int64) *github.PullRequestReviewCommentEvent {
	event := GetMockPullRequestReviewCommentEvent(action, body, sender)
	event.Comment.InReplyTo = new(replyTo)
	return event
}

func GetMockIssueCommentEvent(action, body, sender string) *github.IssueCommentEvent {
	return &github.IssueCommentEvent{
		Action: new(action),
		Repo: &github.Repository{
			Name:     new(MockRepo),
			FullName: new(MockOrgRepo),
			Private:  new(false),
		},
		Comment: &github.IssueComment{
			Body: new(body),
		},
		Issue: &github.Issue{
			User:      &github.User{Login: new(MockIssueAuthor)},
			Assignees: []*github.User{{Login: new("assigneeUser")}},
		},
		Sender: &github.User{
			Login: new(sender),
		},
	}
}

func GetMockIssueCommentEventWithURL(action, body, sender, url string) *github.IssueCommentEvent {
	event := GetMockIssueCommentEvent(action, body, sender)
	event.Issue.HTMLURL = new(url)
	return event
}

func GetMockIssueCommentEventWithAssignees(eventType, action, body, sender string, assignees []string) *github.IssueCommentEvent {
	assigneeUsers := make([]*github.User, len(assignees))
	for i, assignee := range assignees {
		assigneeUsers[i] = &github.User{Login: new(assignee)}
	}

	return &github.IssueCommentEvent{
		Action: new(action),
		Repo: &github.Repository{
			Name:     new(MockRepo),
			FullName: new(MockOrgRepo),
			Private:  new(false),
		},
		Comment: &github.IssueComment{
			Body: new(body),
		},
		Issue: &github.Issue{
			User:      &github.User{Login: new(MockIssueAuthor)},
			Assignees: assigneeUsers,
			HTMLURL:   new(fmt.Sprintf("%s%s/%s/123", GithubBaseURL, MockOrgRepo, eventType)),
		},
		Sender: &github.User{
			Login: new(sender),
		},
	}
}

func GetMockPullRequestEvent(action, repoName string, isPrivate bool, sender, user, assignee string) *github.PullRequestEvent {
	return &github.PullRequestEvent{
		Action: new(action),
		Repo: &github.Repository{
			Name:     new(repoName),
			FullName: new(fmt.Sprintf("mockOrg/%s", repoName)),
			Private:  new(isPrivate),
		},
		PullRequest: &github.PullRequest{
			User:               &github.User{Login: new(user)},
			HTMLURL:            new(fmt.Sprintf("%s%s/%s/pull/123", GithubBaseURL, MockOrgRepo, repoName)),
			Assignee:           &github.User{Login: new(assignee)},
			RequestedReviewers: []*github.User{{Login: new(user)}},
		},
		Sender: &github.User{
			Login: new(sender),
		},
		RequestedReviewer: &github.User{Login: new(user)},
	}
}

func GetMockIssuesEvent(action, repoName string, isPrivate bool, author, sender, assignee string) *github.IssuesEvent {
	return &github.IssuesEvent{
		Action: &action,
		Repo:   &github.Repository{FullName: &repoName, Private: &isPrivate},
		Issue:  &github.Issue{User: &github.User{Login: &author}},
		Sender: &github.User{Login: &sender},
		Assignee: func() *github.User {
			if assignee == "" {
				return nil
			}
			return &github.User{Login: &assignee}
		}(),
	}
}

func GetMockStarEvent(repo, org string, isPrivate bool, sender string) *github.StarEvent {
	return &github.StarEvent{
		Repo: &github.Repository{
			Name:     new(repo),
			Private:  new(isPrivate),
			FullName: new(fmt.Sprintf("%s/%s", repo, org)),
		},
		Sender: &github.User{Login: new(sender)},
	}
}

func GetMockReleaseEvent(repo, org, action, sender string) *github.ReleaseEvent {
	return &github.ReleaseEvent{
		Action: &action,
		Repo: &github.Repository{
			Name:     new(repo),
			Owner:    &github.User{Login: new(org)},
			FullName: new(fmt.Sprintf("%s/%s", repo, org)),
		},
		Sender: &github.User{Login: new(sender)},
	}
}

func GetMockDiscussionEvent(repo, org, sender string) *github.DiscussionEvent {
	return &github.DiscussionEvent{
		Repo: &github.Repository{
			Name:     new(repo),
			Owner:    &github.User{Login: new(org)},
			FullName: new(fmt.Sprintf("%s/%s", repo, org)),
		},
		Sender: &github.User{Login: new(sender)},
		Discussion: &github.Discussion{
			Number: new(123),
		},
	}
}

func GetMockWorkflowRunEvent(action, conclusion, repo, org, sender string) *github.WorkflowRunEvent {
	return &github.WorkflowRunEvent{
		Action: new(action),
		Repo: &github.Repository{
			Name:     new(repo),
			Owner:    &github.User{Login: new(org)},
			FullName: new(fmt.Sprintf("%s/%s", org, repo)),
			HTMLURL:  new(fmt.Sprintf("%s%s/%s", GithubBaseURL, org, repo)),
		},
		Sender: &github.User{Login: new(sender)},
		Workflow: &github.Workflow{
			Name: new("CI Pipeline"),
		},
		WorkflowRun: &github.WorkflowRun{
			Conclusion: new(conclusion),
			HeadBranch: new("main"),
			HeadSHA:    new("abc1234567"),
			HTMLURL:    new(fmt.Sprintf("%s%s/%s/actions/runs/99999", GithubBaseURL, org, repo)),
			RunNumber:  new(42),
		},
	}
}

func GetMockWorkflowJobEvent(action, conclusion, repo, org, sender string) *github.WorkflowJobEvent {
	return &github.WorkflowJobEvent{
		Action: github.String(action),
		Repo: &github.Repository{
			Name:     github.String(repo),
			Owner:    &github.User{Login: github.String(org)},
			FullName: github.String(fmt.Sprintf("%s/%s", org, repo)),
			HTMLURL:  github.String(fmt.Sprintf("%s%s/%s", GithubBaseURL, org, repo)),
		},
		Sender: &github.User{Login: github.String(sender)},
		WorkflowJob: &github.WorkflowJob{
			Conclusion:   github.String(conclusion),
			WorkflowName: github.String("CI Pipeline"),
			HeadSHA:      github.String("abc1234567"),
		},
	}
}

func GetMockDiscussionCommentEvent(repo, org, action, sender string) *github.DiscussionCommentEvent {
	return &github.DiscussionCommentEvent{
		Action: &action,
		Repo: &github.Repository{
			Name:     new(repo),
			Owner:    &github.User{Login: new(org)},
			FullName: new(fmt.Sprintf("%s/%s", repo, org)),
		},
		Sender: &github.User{Login: new(sender)},
		Comment: &github.CommentDiscussion{
			ID: github.Int64(456),
		},
	}
}
