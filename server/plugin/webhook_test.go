// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/google/go-github/v54/github"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"

	"github.com/mattermost/mattermost-plugin-github/server/mocks"
)

const (
	webhookSecret      = "whsecret"
	orgMember          = "org-member"
	orgCollaborator    = "org-collaborator"
	gitHubOrginization = "test-org"
)

func TestHandleWebhookBodySizeLimit(t *testing.T) {
	t.Run("rejects oversized request body", func(t *testing.T) {
		_, mockAPI, _, _, _ := GetTestSetup(t)
		p := NewPlugin()
		p.initializeAPI()
		p.SetAPI(mockAPI)
		p.client = pluginapi.NewClient(mockAPI, p.Driver)
		p.setConfiguration(&Configuration{
			WebhookSecret: webhookSecret,
		})

		mockAPI.On("LogInfo", "Webhook event received")

		oversizedBody := strings.NewReader(strings.Repeat("x", 26*1024*1024))
		req := httptest.NewRequest(http.MethodPost, "/webhook", oversizedBody)
		req.Header.Set("X-Hub-Signature", "sha1=invalid")
		w := httptest.NewRecorder()

		p.handleWebhook(w, req)

		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	})

	t.Run("accepts normal sized request body", func(t *testing.T) {
		_, mockAPI, _, _, _ := GetTestSetup(t)
		p := NewPlugin()
		p.initializeAPI()
		p.SetAPI(mockAPI)
		p.client = pluginapi.NewClient(mockAPI, p.Driver)
		p.setConfiguration(&Configuration{
			WebhookSecret: webhookSecret,
		})

		mockAPI.On("LogInfo", "Webhook event received")

		body := `{"zen": "test"}`
		req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
		req.Header.Set("X-Hub-Signature", "sha1=invalid")
		w := httptest.NewRecorder()

		p.handleWebhook(w, req)

		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
}

func TestPostPushEvent(t *testing.T) {
	tests := []struct {
		name      string
		pushEvent *github.PushEvent
		setup     func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:      "No subscription found",
			pushEvent: GetMockPushEvent(),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get(SubscriptionsKey, mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:      "No commits found in event",
			pushEvent: GetMockPushEventWithoutCommit(),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
			},
		},
		{
			name:      "Error creating post",
			pushEvent: GetMockPushEvent(),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post")
			},
		},
		{
			name:      "Successful handle post push event",
			pushEvent: GetMockPushEvent(),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
		p := getPluginTest(mockAPI, mockKVStore)

		t.Run(tc.name, func(t *testing.T) {
			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.postPushEvent(tc.pushEvent)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostPushEventRenderStyle(t *testing.T) {
	mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
	p := getPluginTest(mockAPI, mockKVStore)
	mockAPI.ExpectedCalls = nil

	mockKVStore.EXPECT().Get(SubscriptionsKey, gomock.Any()).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
		"mockorg/mockrepo": {
			{ChannelID: "default", Features: Features("pushes"), Repository: MockOrgRepo},
			{ChannelID: "skip-body", Features: Features("pushes"), Flags: SubscriptionFlags{RenderStyle: "skip-body"}, Repository: MockOrgRepo},
		},
	})).Times(1)

	messages := map[string]string{}
	mockAPI.On("CreatePost", mock.Anything).Run(func(args mock.Arguments) {
		post := args.Get(0).(*model.Post)
		messages[post.ChannelId] = post.Message
	}).Return(&model.Post{}, nil).Times(2)

	event := GetMockPushEvent()
	event.Commits[0].Message = new("Initial commit\n\nCommit body")
	p.postPushEvent(event)

	mockAPI.AssertExpectations(t)
	require.Contains(t, messages["default"], "Commit body")
	require.Contains(t, messages["skip-body"], "Initial commit")
	require.NotContains(t, messages["skip-body"], "Commit body")
}

func TestPostCreateEvent(t *testing.T) {
	tests := []struct {
		name        string
		createEvent *github.CreateEvent
		setup       func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:        "No subscription found",
			createEvent: GetMockCreateEvent(),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get(SubscriptionsKey, mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:        "Unsupported ref type",
			createEvent: GetMockCreateEventWithUnsupportedRefType(),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
			},
		},
		{
			name:        "Error creating post",
			createEvent: GetMockCreateEvent(),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post")
			},
		},
		{
			name:        "Successfully handle post create event",
			createEvent: GetMockCreateEvent(),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.postCreateEvent(tc.createEvent)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostDeleteEvent(t *testing.T) {
	tests := []struct {
		name        string
		deleteEvent *github.DeleteEvent
		setup       func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:        "No subscription found",
			deleteEvent: GetMockDeleteEvent(),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get(SubscriptionsKey, mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:        "Non-tag and non-branch event",
			deleteEvent: GetMockDeleteEventWithInvalidType(),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
			},
		},
		{
			name:        "Error creating post",
			deleteEvent: GetMockDeleteEvent(),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post")
			},
		},
		{
			name:        "Successful handle post delete event",
			deleteEvent: GetMockDeleteEvent(),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.postDeleteEvent(tc.deleteEvent)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostIssueCommentEvent(t *testing.T) {
	tests := []struct {
		name        string
		event       *github.IssueCommentEvent
		setup       func(*plugintest.API, *mocks.MockKvStore)
		expectedErr string
	}{
		{
			name:  "No subscriptions found",
			event: GetMockIssueCommentEvent(actionCreated, "mockBody", "mockUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get(SubscriptionsKey, mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Event action is not created",
			event: GetMockIssueCommentEvent("edited", "mockBody", "mockUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
			},
		},
		{
			name:  "Successful event handling with no label filtering",
			event: GetMockIssueCommentEvent(actionCreated, "mockBody", "mockUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "Error creating post",
			event: GetMockIssueCommentEvent(actionCreated, "mockBody", "mockUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post").Times(1)
			},
		},
		{
			name:  "Successful handle post issue comment event",
			event: GetMockIssueCommentEvent(actionCreated, "mockBody", "mockUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.postIssueCommentEvent(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestSenderMutedByReceiver(t *testing.T) {
	tests := []struct {
		name   string
		userID string
		sender string
		setup  func(*mocks.MockKvStore, *plugintest.API)
		assert func(t *testing.T, muted bool)
	}{
		{
			name:   "Sender is muted",
			userID: "user1",
			sender: "sender1",
			setup: func(mockKVStore *mocks.MockKvStore, _ *plugintest.API) {
				mockKVStore.EXPECT().Get("user1-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Do(func(key string, value any) {
					*value.(*[]byte) = []byte("sender1,sender2")
				}).Times(1)
			},
			assert: func(t *testing.T, muted bool) {
				assert.True(t, muted, "Expected sender to be muted")
			},
		},
		{
			name:   "Sender is not muted",
			userID: "user1",
			sender: "sender3",
			setup: func(mockKVStore *mocks.MockKvStore, _ *plugintest.API) {
				mockKVStore.EXPECT().Get("user1-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Do(func(key string, value any) {
					*value.(*[]byte) = []byte("sender1,sender2")
				}).Times(1)
			},
			assert: func(t *testing.T, muted bool) {
				assert.False(t, muted, "Expected sender to not be muted")
			},
		},
		{
			name:   "Sender is muted with different casing",
			userID: "user1",
			sender: "Sender1",
			setup: func(mockKVStore *mocks.MockKvStore, _ *plugintest.API) {
				mockKVStore.EXPECT().Get("user1-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Do(func(key string, value any) {
					*value.(*[]byte) = []byte("sender1,sender2")
				}).Times(1)
			},
			assert: func(t *testing.T, muted bool) {
				assert.True(t, muted, "Expected sender to be muted regardless of casing")
			},
		},
		{
			name:   "Empty muted users list",
			userID: "user1",
			sender: "sender1",
			setup: func(mockKVStore *mocks.MockKvStore, _ *plugintest.API) {
				mockKVStore.EXPECT().Get("user1-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Do(func(key string, value any) {
					*value.(*[]byte) = []byte("")
				}).Times(1)
			},
			assert: func(t *testing.T, muted bool) {
				assert.False(t, muted, "Expected sender to not be muted when mute list is empty")
			},
		},
		{
			name:   "Error fetching muted users",
			userID: "user1",
			sender: "sender1",
			setup: func(mockKVStore *mocks.MockKvStore, mockAPI *plugintest.API) {
				mockKVStore.EXPECT().Get("user1-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(errors.New("store error")).Times(1)
				mockAPI.On("LogWarn", "Failed to get muted users", "userID", "user1").Times(1)
			},
			assert: func(t *testing.T, muted bool) {
				assert.False(t, muted, "Expected sender to not be muted due to store error")
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockKVStore, mockAPI)

			muted := p.senderMutedByReceiver(tc.userID, tc.sender)

			tc.assert(t, muted)
			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostPullRequestReviewEvent(t *testing.T) {
	tests := []struct {
		name  string
		event *github.PullRequestReviewEvent
		setup func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:  "No subscriptions found",
			event: GetMockPullRequestReviewEvent("submitted", "approved", MockRepo, false, "authorUser", "reviewerUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get(SubscriptionsKey, mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Unsupported action in event",
			event: GetMockPullRequestReviewEvent("deleted", "approved", MockRepo, false, "authorUser", "reviewerUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
			},
		},
		{
			name:  "Unsupported review state",
			event: GetMockPullRequestReviewEvent("submitted", "canceled", MockRepo, false, "authorUser", "reviewerUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("LogDebug", "Unhandled review state", "state", "canceled").Times(1)
			},
		},
		{
			name:  "Error creating post",
			event: GetMockPullRequestReviewEvent("submitted", "approved", MockRepo, false, "authorUser", "reviewerUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post").Times(1)
			},
		},
		{
			name:  "Successful handling of pull request review event",
			event: GetMockPullRequestReviewEvent("submitted", "approved", MockRepo, false, "authorUser", "reviewerUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.postPullRequestReviewEvent(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostPullRequestReviewCommentEvent(t *testing.T) {
	tests := []struct {
		name  string
		event *github.PullRequestReviewCommentEvent
		setup func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:  "Non-created action is ignored",
			event: GetMockPullRequestReviewCommentEvent(actionEdited, "body", MockUserLogin),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "No subscriptions found",
			event: GetMockPullRequestReviewCommentEvent(actionCreated, "This is a review comment", MockUserLogin),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get(SubscriptionsKey, mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Error creating post",
			event: GetMockPullRequestReviewCommentEvent(actionCreated, "This is a review comment", MockUserLogin),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post").Times(1)
			},
		},
		{
			name:  "Successful handling of created review comment event",
			event: GetMockPullRequestReviewCommentEvent(actionCreated, "This is a review comment", MockUserLogin),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockSubscription(mockKVStore)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.postPullRequestReviewCommentEvent(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestHandleReviewCommentMentionNotification(t *testing.T) {
	tests := []struct {
		name  string
		event *github.PullRequestReviewCommentEvent
		setup func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:  "Unsupported action edited",
			event: GetMockPullRequestReviewCommentEvent(actionEdited, "mention @otherUser", MockUserLogin),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Commenter is the same as mentioned user",
			event: GetMockPullRequestReviewCommentEvent(actionCreated, "mention @mockUser", MockUserLogin),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Mentioned user is PR author (handled separately)",
			event: GetMockPullRequestReviewCommentEvent(actionCreated, "mention @issueAuthor", MockUserLogin),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Mentioned user not mapped to Mattermost",
			event: GetMockPullRequestReviewCommentEvent(actionCreated, "mention @otherUser", MockUserLogin),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("otherUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Successful mention notification",
			event: GetMockPullRequestReviewCommentEvent(actionCreated, "mention @otherUser", MockUserLogin),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("otherUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("otherUserID")).Times(1)
				mockKVStore.EXPECT().Get("otherUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("otherUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "otherUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.handleReviewCommentMentionNotification(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestHandleReviewCommentAuthorNotification(t *testing.T) {
	tests := []struct {
		name  string
		event *github.PullRequestReviewCommentEvent
		setup func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:  "Unsupported action edited",
			event: GetMockPullRequestReviewCommentEvent(actionEdited, "body", MockUserLogin),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Sender is the PR author",
			event: GetMockPullRequestReviewCommentReplyEvent(actionCreated, "body", MockIssueAuthor, 99),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Top-level review comment is covered by the review submitted notification",
			event: GetMockPullRequestReviewCommentEvent(actionCreated, "body", MockUserLogin),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Author not mapped to Mattermost",
			event: GetMockPullRequestReviewCommentReplyEvent(actionCreated, "body", MockUserLogin, 99),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Successful author notification for thread reply",
			event: GetMockPullRequestReviewCommentReplyEvent(actionCreated, "body", MockUserLogin, 99),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKVStore.EXPECT().Get("authorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("authorUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "authorUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "Muted sender suppresses author notification",
			event: GetMockPullRequestReviewCommentReplyEvent(actionCreated, "body", MockUserLogin, 99),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKVStore.EXPECT().Get("authorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(func(key string, value any) error {
					if v, ok := value.(*[]byte); ok {
						*v = []byte(MockUserLogin)
					}
					return nil
				}).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.handleReviewCommentAuthorNotification(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestHandleCommentMentionNotification(t *testing.T) {
	tests := []struct {
		name      string
		event     *github.IssueCommentEvent
		setup     func(*plugintest.API, *mocks.MockKvStore)
		assertDMs func(*testing.T, *plugintest.API)
	}{
		{
			name:  "Unsupported action",
			event: GetMockIssueCommentEvent(actionEdited, "mockBody", "mockUser"),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Commenter is the same as mentioned user",
			event: GetMockIssueCommentEvent(actionCreated, "mention @mockUser", "mockUser"),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Comment mentions issue author",
			event: GetMockIssueCommentEvent(actionCreated, "mention @issueAuthor", "mockUser"),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Error getting channel details",
			event: GetMockIssueCommentEvent(actionCreated, "mention @otherUser", "mockUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("otherUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Error getting channel details",
			event: GetMockIssueCommentEvent(actionCreated, "mention @otherUser", "mockUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("otherUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("otherUserID")).Times(1)
				mockKVStore.EXPECT().Get("otherUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "otherUserID", "mockBotID").Return(nil, &model.AppError{Message: "error getting channel"}).Times(1)
			},
		},
		{
			name:  "Error creating post",
			event: GetMockIssueCommentEvent(actionCreated, "mention @otherUser", "mockUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("otherUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("otherUserID")).Times(1)
				mockKVStore.EXPECT().Get("otherUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("otherUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "otherUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error creating mention post", "error", "error creating post").Times(1)
			},
		},
		{
			name:  "Successful mention notification",
			event: GetMockIssueCommentEvent(actionCreated, "mention @otherUser", "mockUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("otherUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("otherUserID")).Times(1)
				mockKVStore.EXPECT().Get("otherUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("otherUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "otherUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "Muted sender suppresses mention notification",
			event: GetMockIssueCommentEvent(actionCreated, "mention @otherUser", "mockUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("otherUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("otherUserID")).Times(1)
				mockKVStore.EXPECT().Get("otherUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(func(key string, value any) error {
					*value.(*[]byte) = []byte("mockUser,anotherUser")
					return nil
				}).Times(1)
			},
			assertDMs: func(t *testing.T, mockAPI *plugintest.API) {
				t.Helper()
				mockAPI.AssertNotCalled(t, "GetDirectChannel", mock.Anything, mock.Anything)
				mockAPI.AssertNotCalled(t, "CreatePost", mock.Anything)
			},
		},
	}
	for _, tc := range tests {
		mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
		p := getPluginTest(mockAPI, mockKVStore)

		t.Run(tc.name, func(t *testing.T) {
			tc.setup(mockAPI, mockKVStore)

			p.handleCommentMentionNotification(tc.event)

			if tc.assertDMs != nil {
				tc.assertDMs(t, mockAPI)
			}
			mockAPI.AssertExpectations(t)
		})
	}
}

func TestHandleCommentAuthorNotification(t *testing.T) {
	tests := []struct {
		name  string
		event *github.IssueCommentEvent
		setup func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:  "Author is the commenter",
			event: GetMockIssueCommentEvent(actionCreated, "mockBody", "issueAuthor"),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Unsupported action",
			event: GetMockIssueCommentEvent(actionEdited, "mockBody", "mockUser"),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Author not mapped to user ID",
			event: GetMockIssueCommentEvent(actionCreated, "mockBody", "mockUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Author has no permission to repo",
			event: GetMockIssueCommentEvent(actionCreated, "mockBody", "mockUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
			},
		},
		{
			name:  "Unhandled issue type",
			event: GetMockIssueCommentEventWithURL(actionCreated, "mockBody", "mockUser", "https://mockurl.com/unhandledType/123"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockAPI.On("LogDebug", "Unhandled issue type", "type", "unhandledType").Times(1)
			},
		},
		{
			name:  "Error creating post",
			event: GetMockIssueCommentEventWithURL(actionCreated, "mockBody", "mockUser", "https://mockurl.com/issues/123"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKVStore.EXPECT().Get("authorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("authorUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "authorUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil, &model.AppError{Message: "error creating post"}).Times(1)
			},
		},
		{
			name:  "Successful notification",
			event: GetMockIssueCommentEventWithURL(actionCreated, "mockBody", "mockUser", "https://mockurl.com/issues/123"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKVStore.EXPECT().Get("authorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("authorUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "authorUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			tc.setup(mockAPI, mockKVStore)

			p.handleCommentAuthorNotification(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestHandleCommentAssigneeNotification(t *testing.T) {
	tests := []struct {
		name  string
		event *github.IssueCommentEvent
		setup func(*plugintest.API, *mocks.MockKvStore)
	}{
		{
			name:  "Edited action is ignored",
			event: GetMockIssueCommentEventWithAssignees("pull", actionEdited, "mockBody", "mockUser", []string{"assigneeUser"}),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Deleted action is ignored",
			event: GetMockIssueCommentEventWithAssignees("pull", actionDeleted, "mockBody", "mockUser", []string{"assigneeUser"}),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Unsupported issue type",
			event: GetMockIssueCommentEventWithAssignees("mockType", actionCreated, "mockBody", "mockUser", []string{"assigneeUser"}),
			setup: func(mockAPI *plugintest.API, _ *mocks.MockKvStore) {
				mockAPI.On("LogDebug", "Unhandled issue type", "Type", "mockType")
			},
		},
		{
			name:  "Assignee is the author",
			event: GetMockIssueCommentEventWithAssignees("issues", actionCreated, "mockBody", "assigneeUser", []string{"assigneeUser"}),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("assigneeUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Issue author is assignee",
			event: GetMockIssueCommentEventWithAssignees("issues", actionCreated, "mockBody", "assigneeUser", []string{"issueAuthor"}),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("issueAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("issueAuthor")).Times(1)
			},
		},
		{
			name:  "Assignee is the sender",
			event: GetMockIssueCommentEventWithAssignees("issues", actionCreated, "mockBody", "mockUser", []string{"mockUser"}),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("mockUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Comment mentions assignee (self-mention)",
			event: GetMockIssueCommentEventWithAssignees("issues", actionCreated, "mention @assigneeUser", "mockUser", []string{"assigneeUser"}),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("assigneeUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("assigneeUserID")).Times(1)
				mockKVStore.EXPECT().Get("assigneeUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "No permission to the repo",
			event: GetMockIssueCommentEventWithAssignees("issues", actionCreated, "mockBody", "mockUser", []string{"assigneeUser"}),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("assigneeUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("assigneeUserID")).Times(1)
				mockKVStore.EXPECT().Get("assigneeUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			tc.setup(mockAPI, mockKVStore)

			p.handleCommentAssigneeNotification(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestHandlePullRequestNotification(t *testing.T) {
	tests := []struct {
		name      string
		event     *github.PullRequestEvent
		setup     func(*plugintest.API, *mocks.MockKvStore)
		assertDMs func(*testing.T, *plugintest.API)
	}{
		{
			name:  "Review requested by sender",
			event: GetMockPullRequestEvent("review_requested", "mockRepo", false, "senderUser", "senderUser", ""),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Review requested with no repo permission",
			event: GetMockPullRequestEvent("review_requested", "mockRepo", true, "senderUser", "requestedReviewer", ""),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("requestedReviewer_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Pull request closed by author",
			event: GetMockPullRequestEvent(actionClosed, "mockRepo", false, "authorUser", "authorUser", ""),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Pull request closed successfully",
			event: GetMockPullRequestEvent(actionClosed, "mockRepo", false, "authorUser", "senderUser", ""),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("senderUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKVStore.EXPECT().Get("authorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("authorUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "authorUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "Pull request reopened with no repo permission",
			event: GetMockPullRequestEvent(actionReopened, "mockRepo", true, "authorUser", "senderUser", ""),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("senderUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "Pull request assigned to self",
			event: GetMockPullRequestEvent(actionAssigned, "mockRepo", false, "assigneeUser", "assigneeUser", "assigneeUser"),
			setup: func(_ *plugintest.API, _ *mocks.MockKvStore) {},
		},
		{
			name:  "Pull request assigned successfully",
			event: GetMockPullRequestEvent(actionAssigned, "mockRepo", false, "senderUser", "assigneeUser", "assigneeUser"),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("assigneeUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("assigneeUserID")).Times(1)
				mockKVStore.EXPECT().Get("assigneeUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("assigneeUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "assigneeUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "Review requested with valid user ID",
			event: GetMockPullRequestEvent("review_requested", "mockRepo", false, "senderUser", "requestedReviewer", ""),
			setup: func(mockAPI *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("requestedReviewer_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("requestedUserID")).Times(1)
				mockKVStore.EXPECT().Get("requestedUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockKVStore.EXPECT().Get("requestedUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "requestedUserID", "mockBotID").Return(&model.Channel{Id: "mockChannelID"}, nil)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "Muted sender suppresses PR closed notification to author",
			event: GetMockPullRequestEvent(actionClosed, "mockRepo", false, "senderUser", "prAuthor", ""),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("prAuthor_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("prAuthorUserID")).Times(1)
				mockKVStore.EXPECT().Get("prAuthorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(func(key string, value any) error {
					*value.(*[]byte) = []byte("senderUser,otherBot")
					return nil
				}).Times(1)
			},
			assertDMs: func(t *testing.T, mockAPI *plugintest.API) {
				t.Helper()
				mockAPI.AssertNotCalled(t, "GetDirectChannel", mock.Anything, mock.Anything)
				mockAPI.AssertNotCalled(t, "CreatePost", mock.Anything)
			},
		},
		{
			name:  "Muted sender suppresses PR assigned notification to assignee",
			event: GetMockPullRequestEvent(actionAssigned, "mockRepo", false, "senderUser", "prAuthor", "assigneeUser"),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("assigneeUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("assigneeUserID")).Times(1)
				mockKVStore.EXPECT().Get("assigneeUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(func(key string, value any) error {
					*value.(*[]byte) = []byte("senderUser")
					return nil
				}).Times(1)
			},
			assertDMs: func(t *testing.T, mockAPI *plugintest.API) {
				t.Helper()
				mockAPI.AssertNotCalled(t, "GetDirectChannel", mock.Anything, mock.Anything)
				mockAPI.AssertNotCalled(t, "CreatePost", mock.Anything)
			},
		},
		{
			name:  "Muted sender suppresses PR review requested notification",
			event: GetMockPullRequestEvent("review_requested", "mockRepo", false, "senderUser", "requestedReviewer", ""),
			setup: func(_ *plugintest.API, mockKVStore *mocks.MockKvStore) {
				mockKVStore.EXPECT().Get("requestedReviewer_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("requestedUserID")).Times(1)
				mockKVStore.EXPECT().Get("requestedUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(func(key string, value any) error {
					*value.(*[]byte) = []byte("senderUser")
					return nil
				}).Times(1)
			},
			assertDMs: func(t *testing.T, mockAPI *plugintest.API) {
				t.Helper()
				mockAPI.AssertNotCalled(t, "GetDirectChannel", mock.Anything, mock.Anything)
				mockAPI.AssertNotCalled(t, "CreatePost", mock.Anything)
			},
		},
		{
			name: "Unhandled event action",
			event: GetMockPullRequestEvent(
				"unsupported_action", "mockRepo", false, "senderUser", "", ""),
			setup: func(mockAPI *plugintest.API, _ *mocks.MockKvStore) {
				mockAPI.On("LogDebug", "Unhandled event action", "action", "unsupported_action").Return(nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKVStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKVStore)

			mockAPI.ExpectedCalls = nil
			tc.setup(mockAPI, mockKVStore)

			p.handlePullRequestNotification(tc.event)

			if tc.assertDMs != nil {
				tc.assertDMs(t, mockAPI)
			}
			mockAPI.AssertExpectations(t)
		})
	}
}

func TestHandleIssueNotification(t *testing.T) {
	mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
	p := getPluginTest(mockAPI, mockKvStore)

	tests := []struct {
		name      string
		event     *github.IssuesEvent
		setup     func()
		assertDMs func(*testing.T)
	}{
		{
			name:  "issue closed by author",
			event: GetMockIssuesEvent(actionClosed, MockRepo, false, "authorUser", "authorUser", ""),
			setup: func() {},
		},
		{
			name:  "issue closed successfully",
			event: GetMockIssuesEvent(actionClosed, MockRepo, true, "authorUser", "senderUser", ""),
			setup: func() {
				mockKvStore.EXPECT().Get("authorUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKvStore.EXPECT().Get("authorUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "issue reopened with no repo permission",
			event: GetMockIssuesEvent(actionReopened, MockRepo, true, "authorUser", "senderUser", ""),
			setup: func() {
				mockKvStore.EXPECT().Get("authorUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "issue assigned to self",
			event: GetMockIssuesEvent(actionAssigned, MockRepo, false, "assigneeUser", "assigneeUser", "assigneeUser"),
			setup: func() {},
		},
		{
			name:  "issue assigned successfully",
			event: GetMockIssuesEvent(actionAssigned, MockRepo, false, "senderUser", "assigneeUser", "assigneeUser"),
			setup: func() {
				mockKvStore.EXPECT().Get("assigneeUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("assigneeUserID")).Times(1)
			},
		},
		{
			name:  "issue assigned with no repo permission for assignee",
			event: GetMockIssuesEvent(actionAssigned, MockRepo, true, "senderUser", "demoassigneeUser", "assigneeUser"),
			setup: func() {
				mockKvStore.EXPECT().Get("assigneeUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("assigneeUserID")).Times(1)
			},
		},
		{
			name:  "muted sender suppresses issue closed notification to author",
			event: GetMockIssuesEvent(actionClosed, MockRepo, false, "authorUser", "senderUser", ""),
			setup: func() {
				mockKvStore.EXPECT().Get("authorUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKvStore.EXPECT().Get("authorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(func(key string, value any) error {
					*value.(*[]byte) = []byte("senderUser,otherBot")
					return nil
				}).Times(1)
			},
			assertDMs: func(t *testing.T) {
				t.Helper()
				mockAPI.AssertNotCalled(t, "GetDirectChannel", mock.Anything, mock.Anything)
				mockAPI.AssertNotCalled(t, "CreatePost", mock.Anything)
			},
		},
		{
			name:  "muted sender suppresses issue assigned notification to assignee",
			event: GetMockIssuesEvent(actionAssigned, MockRepo, false, "authorUser", "senderUser", "assigneeUser"),
			setup: func() {
				mockKvStore.EXPECT().Get("assigneeUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("assigneeUserID")).Times(1)
				mockKvStore.EXPECT().Get("assigneeUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(func(key string, value any) error {
					*value.(*[]byte) = []byte("senderUser")
					return nil
				}).Times(1)
			},
			assertDMs: func(t *testing.T) {
				t.Helper()
				mockAPI.AssertNotCalled(t, "GetDirectChannel", mock.Anything, mock.Anything)
				mockAPI.AssertNotCalled(t, "CreatePost", mock.Anything)
			},
		},
		{
			name:  "unhandled event action",
			event: GetMockIssuesEvent("unsupported_action", MockRepo, false, "senderUser", "", ""),
			setup: func() {
				mockAPI.On("LogDebug", "Unhandled event action", "action", "unsupported_action").Return(nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.ExpectedCalls = nil
			mockAPI.Calls = nil
			tc.setup()

			p.handleIssueNotification(tc.event)

			if tc.assertDMs != nil {
				tc.assertDMs(t)
			}
			mockAPI.AssertExpectations(t)
		})
	}
}

func TestHandlePullRequestReviewNotification(t *testing.T) {
	mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
	p := getPluginTest(mockAPI, mockKvStore)

	tests := []struct {
		name      string
		event     *github.PullRequestReviewEvent
		setup     func()
		assertDMs func(*testing.T)
	}{
		{
			name:  "review submitted by author",
			event: GetMockPullRequestReviewEvent(actionSubmitted, "approved", MockRepo, false, "authorUser", "authorUser"),
			setup: func() {},
		},
		{
			name:  "review action not submitted",
			event: GetMockPullRequestReviewEvent("dismissed", "approved", MockRepo, false, "authorUser", "reviewerUser"),
			setup: func() {},
		},
		{
			name:  "review with author not mapped to user ID",
			event: GetMockPullRequestReviewEvent(actionSubmitted, "approved", MockRepo, false, "unknownAuthor", "reviewerUser"),
			setup: func() {
				mockKvStore.EXPECT().Get("reviewerUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "private repo, no permission for author",
			event: GetMockPullRequestReviewEvent(actionSubmitted, "approved", MockRepo, true, "authorUser", "reviewerUser"),
			setup: func() {
				mockKvStore.EXPECT().Get("reviewerUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKvStore.EXPECT().Get("authorUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
			},
		},
		{
			name:  "successful review notification",
			event: GetMockPullRequestReviewEvent(actionSubmitted, "approved", MockRepo, false, "authorUser", "reviewerUser"),
			setup: func() {
				mockKvStore.EXPECT().Get("reviewerUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKvStore.EXPECT().Get("authorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("GetDirectChannel", "authorUserID", "mockBotID").Return(nil, &model.AppError{Message: "error getting channel"}).Times(1)
				mockAPI.On("LogWarn", "Couldn't get bot's DM channel", "userID", "authorUserID", "error", "error getting channel")
				// Once to fetch the review's inline comments, once to send the refresh event.
				mockKvStore.EXPECT().Get("authorUserID_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(2)
			},
		},
		{
			name:  "muted sender suppresses review notification to PR author",
			event: GetMockPullRequestReviewEvent(actionSubmitted, "approved", MockRepo, false, "reviewerUser", "authorUser"),
			setup: func() {
				mockKvStore.EXPECT().Get("authorUser_githubusername", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(setByteValue("authorUserID")).Times(1)
				mockKvStore.EXPECT().Get("authorUserID-muted-users", mock.MatchedBy(func(val any) bool {
					_, ok := val.(*[]uint8)
					return ok
				})).DoAndReturn(func(key string, value any) error {
					*value.(*[]byte) = []byte("reviewerUser,otherBot")
					return nil
				}).Times(1)
			},
			assertDMs: func(t *testing.T) {
				t.Helper()
				mockAPI.AssertNotCalled(t, "GetDirectChannel", mock.Anything, mock.Anything)
				mockAPI.AssertNotCalled(t, "CreatePost", mock.Anything)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.ExpectedCalls = nil
			mockAPI.Calls = nil
			tc.setup()

			p.handlePullRequestReviewNotification(tc.event)

			if tc.assertDMs != nil {
				tc.assertDMs(t)
			}
			mockAPI.AssertExpectations(t)
		})
	}
}

// reviewCommentsPath is the GitHub API path the review comments of the mock review event are fetched from.
const reviewCommentsPath = "/api/v3/repos/mockOrg/mockRepo/pulls/42/reviews/7/comments"

// getMockReviewEventWithIDs returns a review event that identifies its repository owner,
// pull request and review, as needed to fetch the review's inline comments.
func getMockReviewEventWithIDs() *github.PullRequestReviewEvent {
	event := GetMockPullRequestReviewEvent(actionSubmitted, "commented", MockRepo, false, "reviewerUser", "authorUser")
	event.Repo.Owner = &github.User{Login: new(MockOrg)}
	event.PullRequest.Number = new(42)
	event.Review.ID = github.Int64(7)
	event.Review.HTMLURL = new("https://github.com/mockOrg/mockRepo/pull/42#pullrequestreview-7")
	return event
}

// setUpReviewCommentsServer points the plugin at a fake GitHub server that answers the
// review comments request with handler.
func setUpReviewCommentsServer(t *testing.T, p *Plugin, handler http.HandlerFunc) {
	t.Helper()
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	config := p.getConfiguration().Clone()
	config.EnterpriseBaseURL = ts.URL

	p.setConfiguration(config)
}

// expectConnectedUser makes the KV store return a connected GitHub user for userID.
func expectConnectedUser(t *testing.T, p *Plugin, mockKvStore *mocks.MockKvStore, userID string, times int) {
	t.Helper()
	encryptedToken, err := encrypt([]byte(p.getConfiguration().EncryptionKey), MockAccessToken)
	require.NoError(t, err)

	mockKvStore.EXPECT().Get(userID+githubTokenKey, mock.MatchedBy(func(val any) bool {
		_, ok := val.(**GitHubUserInfo)
		return ok
	})).DoAndReturn(func(_ string, value any) error {
		*value.(**GitHubUserInfo) = &GitHubUserInfo{
			UserID: userID,
			Token:  &oauth2.Token{AccessToken: encryptedToken},
		}
		return nil
	}).Times(times)
}

func writeReviewComments(t *testing.T, w http.ResponseWriter, urls ...string) {
	t.Helper()
	var body []string
	for _, u := range urls {
		body = append(body, fmt.Sprintf(`{"path":"server/plugin/webhook.go","html_url":%q}`, u))
	}
	w.Header().Set("Content-Type", "application/json")
	_, err := w.Write([]byte("[" + strings.Join(body, ",") + "]"))
	assert.NoError(t, err)
}

func TestGetReviewComments(t *testing.T) {
	const commentURL = "https://github.com/mockOrg/mockRepo/pull/42#discussion_r1"

	t.Run("author not connected", func(t *testing.T) {
		mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
		p := getPluginTest(mockAPI, mockKvStore)
		setUpReviewCommentsServer(t, p, func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected request to %s", r.URL.Path)
		})
		mockKvStore.EXPECT().Get("authorUserID"+githubTokenKey, gomock.Any()).Return(nil).Times(1)

		comments, more := p.getReviewComments("authorUserID", getMockReviewEventWithIDs())
		assert.Nil(t, comments)
		assert.False(t, more)
	})

	t.Run("token lookup fails", func(t *testing.T) {
		mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
		p := getPluginTest(mockAPI, mockKvStore)
		setUpReviewCommentsServer(t, p, func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected request to %s", r.URL.Path)
		})
		mockKvStore.EXPECT().Get("authorUserID"+githubTokenKey, gomock.Any()).Return(errors.New("kv error")).Times(1)

		comments, more := p.getReviewComments("authorUserID", getMockReviewEventWithIDs())
		assert.Nil(t, comments)
		assert.False(t, more)
	})

	t.Run("GitHub request fails", func(t *testing.T) {
		mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
		p := getPluginTest(mockAPI, mockKvStore)
		setUpReviewCommentsServer(t, p, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		expectConnectedUser(t, p, mockKvStore, "authorUserID", 1)
		mockAPI.On("LogWarn", "Error occurred while using the Github client", "error", mock.Anything).Times(1)

		comments, more := p.getReviewComments("authorUserID", getMockReviewEventWithIDs())
		assert.Nil(t, comments)
		assert.False(t, more)
		mockAPI.AssertExpectations(t)
	})

	t.Run("fetches the review's comments", func(t *testing.T) {
		mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
		p := getPluginTest(mockAPI, mockKvStore)
		setUpReviewCommentsServer(t, p, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, reviewCommentsPath, r.URL.Path)
			assert.Equal(t, "20", r.URL.Query().Get("per_page"))
			assert.Equal(t, "Bearer "+MockAccessToken, r.Header.Get("Authorization"))
			writeReviewComments(t, w, commentURL)
		})
		expectConnectedUser(t, p, mockKvStore, "authorUserID", 1)

		comments, more := p.getReviewComments("authorUserID", getMockReviewEventWithIDs())
		require.Len(t, comments, 1)
		assert.Equal(t, commentURL, comments[0].GetHTMLURL())
		assert.False(t, more)
	})

	t.Run("reports more comments past the first page", func(t *testing.T) {
		mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
		p := getPluginTest(mockAPI, mockKvStore)
		setUpReviewCommentsServer(t, p, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=2&per_page=20>; rel="next"`, r.Host, reviewCommentsPath))
			writeReviewComments(t, w, commentURL)
		})
		expectConnectedUser(t, p, mockKvStore, "authorUserID", 1)

		comments, more := p.getReviewComments("authorUserID", getMockReviewEventWithIDs())
		require.Len(t, comments, 1)
		assert.True(t, more)
	})
}

func TestHandlePullRequestReviewNotificationCommentLinks(t *testing.T) {
	const commentURL = "https://github.com/mockOrg/mockRepo/pull/42#discussion_r1"

	tests := []struct {
		name     string
		handler  http.HandlerFunc
		logWarn  bool
		contains []string
		excludes []string
	}{
		{
			name: "links fetched comments in the DM",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeReviewComments(t, w, commentURL)
			},
			contains: []string{"* [View comment on `server/plugin/webhook.go`](" + commentURL + ")"},
			excludes: []string{"and more comments"},
		},
		{
			name: "sends the DM without links when the fetch fails",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", http.StatusInternalServerError)
			},
			logWarn:  true,
			contains: []string{"commented on your pull request"},
			excludes: []string{"View comment", "and more comments"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKvStore)
			setUpReviewCommentsServer(t, p, tc.handler)

			mockKvStore.EXPECT().Get("authorUser_githubusername", gomock.Any()).DoAndReturn(setByteValue("authorUserID")).Times(1)
			mockKvStore.EXPECT().Get("authorUserID-muted-users", gomock.Any()).Return(nil).Times(1)
			// Once to fetch the review's inline comments, once to send the refresh event.
			expectConnectedUser(t, p, mockKvStore, "authorUserID", 2)
			if tc.logWarn {
				mockAPI.On("LogWarn", "Error occurred while using the Github client", "error", mock.Anything).Times(1)
			}
			mockAPI.On("GetDirectChannel", "authorUserID", MockBotID).Return(&model.Channel{Id: "dmChannelID"}, nil).Times(1)
			var message string
			mockAPI.On("CreatePost", mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
				post := args.Get(0).(*model.Post)
				assert.Equal(t, "dmChannelID", post.ChannelId)
				assert.Equal(t, "custom_git_review", post.Type)
				message = post.Message
			}).Return(&model.Post{}, nil).Times(1)
			mockAPI.On("PublishWebSocketEvent", wsEventRefresh, mock.Anything, mock.Anything).Return().Times(1)

			p.handlePullRequestReviewNotification(getMockReviewEventWithIDs())

			mockAPI.AssertExpectations(t)
			for _, s := range tc.contains {
				assert.Contains(t, message, s)
			}
			for _, s := range tc.excludes {
				assert.NotContains(t, message, s)
			}
		})
	}
}

func TestHandlePullRequestReviewNotificationThreadReplies(t *testing.T) {
	const (
		reply      = `{"path":"server/plugin/webhook.go","html_url":"https://github.com/mockOrg/mockRepo/pull/42#discussion_r2","in_reply_to_id":1}`
		newComment = `{"path":"server/plugin/webhook.go","html_url":"https://github.com/mockOrg/mockRepo/pull/42#discussion_r3"}`
	)

	tests := []struct {
		name     string
		comments []string
		expectDM bool
	}{
		{
			name:     "skips the DM for a review holding only a thread reply",
			comments: []string{reply},
		},
		{
			name:     "sends the DM for a review mixing a thread reply and a new comment",
			comments: []string{reply, newComment},
			expectDM: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
			p := getPluginTest(mockAPI, mockKvStore)
			setUpReviewCommentsServer(t, p, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, err := w.Write([]byte("[" + strings.Join(tc.comments, ",") + "]"))
				assert.NoError(t, err)
			})

			mockKvStore.EXPECT().Get("authorUser_githubusername", gomock.Any()).DoAndReturn(setByteValue("authorUserID")).Times(1)
			mockKvStore.EXPECT().Get("authorUserID-muted-users", gomock.Any()).Return(nil).Times(1)
			if tc.expectDM {
				// Once to fetch the review's inline comments, once to send the refresh event.
				expectConnectedUser(t, p, mockKvStore, "authorUserID", 2)
				mockAPI.On("GetDirectChannel", "authorUserID", MockBotID).Return(&model.Channel{Id: "dmChannelID"}, nil).Times(1)
				mockAPI.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(&model.Post{}, nil).Times(1)
				mockAPI.On("PublishWebSocketEvent", wsEventRefresh, mock.Anything, mock.Anything).Return().Times(1)
			} else {
				expectConnectedUser(t, p, mockKvStore, "authorUserID", 1)
			}

			p.handlePullRequestReviewNotification(getMockReviewEventWithIDs())

			mockAPI.AssertExpectations(t)
			if !tc.expectDM {
				mockAPI.AssertNotCalled(t, "CreatePost", mock.Anything)
			}
		})
	}
}

func TestIsThreadRepliesOnlyReview(t *testing.T) {
	reply := &github.PullRequestComment{InReplyTo: github.Int64(1)}
	newComment := &github.PullRequestComment{}

	tests := []struct {
		name         string
		state        string
		body         string
		comments     []*github.PullRequestComment
		moreComments bool
		expected     bool
	}{
		{name: "comment-only review of thread replies", state: "commented", comments: []*github.PullRequestComment{reply, reply}, expected: true},
		{name: "review with a whitespace-only body", state: "commented", body: " \n", comments: []*github.PullRequestComment{reply}, expected: true},
		{name: "review with a body", state: "commented", body: "Looks good", comments: []*github.PullRequestComment{reply}},
		{name: "approving review", state: "approved", comments: []*github.PullRequestComment{reply}},
		{name: "review requesting changes", state: "changes_requested", comments: []*github.PullRequestComment{reply}},
		{name: "review with a new comment", state: "commented", comments: []*github.PullRequestComment{reply, newComment}},
		{name: "review without fetched comments", state: "commented"},
		{name: "review with more comments than fetched", state: "commented", comments: []*github.PullRequestComment{reply}, moreComments: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			review := &github.PullRequestReview{State: new(tc.state), Body: new(tc.body)}
			assert.Equal(t, tc.expected, isThreadRepliesOnlyReview(review, tc.comments, tc.moreComments))
		})
	}
}

func TestPostStarEvent(t *testing.T) {
	mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
	p := getPluginTest(mockAPI, mockKvStore)

	tests := []struct {
		name  string
		event *github.StarEvent
		setup func()
	}{
		{
			name:  "no subscribed channels for repository",
			event: GetMockStarEvent(MockRepo, MockOrg, false, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "error creating post",
			event: GetMockStarEvent(MockRepo, MockOrg, false, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockrepo/mockorg": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureStars, Repository: MockRepo},
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDeletes, Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post")
			},
		},
		{
			name:  "successful star event notification",
			event: GetMockStarEvent(MockRepo, MockOrg, false, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockrepo/mockorg": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureStars, Repository: MockRepo},
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDeletes, Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.ExpectedCalls = nil
			tc.setup()

			p.postStarEvent(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostReleaseEvent(t *testing.T) {
	mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
	p := getPluginTest(mockAPI, mockKvStore)

	tests := []struct {
		name  string
		event *github.ReleaseEvent
		setup func()
	}{
		{
			name:  "no subscribed channels for repository",
			event: GetMockReleaseEvent(MockRepo, MockOrg, "created", MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "unsupported action",
			event: GetMockReleaseEvent(MockRepo, MockOrg, "edited", MockSender),
			setup: func() {},
		},
		{
			name:  "error creating post",
			event: GetMockReleaseEvent(MockRepo, MockOrg, "created", MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockrepo/mockorg": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureReleases, Repository: MockRepo},
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDeletes, Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post")
			},
		},
		{
			name:  "successful release event notification",
			event: GetMockReleaseEvent(MockRepo, MockOrg, "created", MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockrepo/mockorg": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureReleases, Repository: MockRepo},
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDeletes, Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.ExpectedCalls = nil
			tc.setup()

			p.postReleaseEvent(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostDiscussionEvent(t *testing.T) {
	mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
	p := getPluginTest(mockAPI, mockKvStore)

	tests := []struct {
		name  string
		event *github.DiscussionEvent
		setup func()
	}{
		{
			name:  "no subscribed channels for repository",
			event: GetMockDiscussionEvent(MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "error creating discussion post",
			event: GetMockDiscussionEvent(MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockrepo/mockorg": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDiscussions, Repository: MockRepo},
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDeletes, Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error creating discussion notification post", "channel_id", mock.Anything, "error", "error creating post")
			},
		},
		{
			name:  "successful discussion notification",
			event: GetMockDiscussionEvent(MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockrepo/mockorg": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDiscussions, Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.ExpectedCalls = nil
			tc.setup()

			p.postDiscussionEvent(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostWorkflowRunEvent(t *testing.T) {
	mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
	p := getPluginTest(mockAPI, mockKvStore)

	tests := []struct {
		name  string
		event *github.WorkflowRunEvent
		setup func()
	}{
		{
			name:  "action is not completed, event ignored",
			event: GetMockWorkflowRunEvent("in_progress", "success", MockRepo, MockOrg, MockSender),
			setup: func() {},
		},
		{
			name:  "unsupported conclusion, event ignored",
			event: GetMockWorkflowRunEvent(actionCompleted, "skipped", MockRepo, MockOrg, MockSender),
			setup: func() {},
		},
		{
			name:  "no subscribed channels for repository",
			event: GetMockWorkflowRunEvent(actionCompleted, "failure", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "subscription does not include workflow_run_failure feature",
			event: GetMockWorkflowRunEvent(actionCompleted, "failure", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureStars, Repository: MockRepo},
					},
				})).Times(1)
			},
		},
		{
			name:  "subscription does not include workflow_run_success feature",
			event: GetMockWorkflowRunEvent(actionCompleted, "success", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: Features(featureWorkflowRunFailure), Repository: MockRepo},
					},
				})).Times(1)
			},
		},
		{
			name:  "excluded org member skips subscription",
			event: GetMockWorkflowRunEvent(actionCompleted, "failure", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{
							ChannelID:  MockChannelID,
							CreatorID:  MockCreatorID,
							Features:   Features(featureWorkflowRunFailure),
							Repository: MockRepo,
							Flags:      SubscriptionFlags{ExcludeOrgMembers: true},
						},
					},
				})).Times(1)
				mockKvStore.EXPECT().Get(MockCreatorID+"_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("LogWarn", "Failed to exclude org member", "error", mock.AnythingOfType("string"))
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "include only org members checks membership",
			event: GetMockWorkflowRunEvent(actionCompleted, "failure", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{
							ChannelID:  MockChannelID,
							CreatorID:  MockCreatorID,
							Features:   Features(featureWorkflowRunFailure),
							Repository: MockRepo,
							Flags:      SubscriptionFlags{IncludeOnlyOrgMembers: true},
						},
					},
				})).Times(1)
				mockKvStore.EXPECT().Get(MockCreatorID+"_githubtoken", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**GitHubUserInfo)
					return ok
				})).Return(nil).Times(1)
				mockAPI.On("LogWarn", "Failed to get user info", "error", mock.AnythingOfType("string"))
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "error creating post",
			event: GetMockWorkflowRunEvent(actionCompleted, "failure", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: Features(featureWorkflowRunFailure), Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error webhook post", "channel_id", mock.Anything, "error", "error creating post")
			},
		},
		{
			name:  "successful workflow run failure notification",
			event: GetMockWorkflowRunEvent(actionCompleted, "failure", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: Features(featureWorkflowRunFailure), Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "successful workflow run success notification",
			event: GetMockWorkflowRunEvent(actionCompleted, "success", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: Features(featureWorkflowRunSuccess), Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "successful workflow run cancelled notification",
			event: GetMockWorkflowRunEvent(actionCompleted, "cancelled", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: Features(featureWorkflowRunFailure), Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
		{
			name:  "successful workflow run timed_out notification",
			event: GetMockWorkflowRunEvent(actionCompleted, "timed_out", MockRepo, MockOrg, MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockorg/mockrepo": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: Features(featureWorkflowRunFailure), Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.ExpectedCalls = nil
			tc.setup()

			p.postWorkflowRunEvent(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func TestPostDiscussionCommentEvent(t *testing.T) {
	mockKvStore, mockAPI, _, _, _ := GetTestSetup(t)
	p := getPluginTest(mockAPI, mockKvStore)

	tests := []struct {
		name  string
		event *github.DiscussionCommentEvent
		setup func()
	}{
		{
			name:  "no subscribed channels for repository",
			event: GetMockDiscussionCommentEvent(MockRepo, MockOrg, "created", MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).Return(nil).Times(1)
			},
		},
		{
			name:  "error creating discussion comment post",
			event: GetMockDiscussionCommentEvent(MockRepo, MockOrg, "created", MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockrepo/mockorg": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDiscussionComments, Repository: MockRepo},
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDeletes, Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(nil, &model.AppError{Message: "error creating post"}).Times(1)
				mockAPI.On("LogWarn", "Error creating discussion comment post", "channel_id", mock.Anything, "error", "error creating post")
			},
		},
		{
			name:  "successful discussion comment notification",
			event: GetMockDiscussionCommentEvent(MockRepo, MockOrg, "created", MockSender),
			setup: func() {
				mockKvStore.EXPECT().Get("subscriptions", mock.MatchedBy(func(val any) bool {
					_, ok := val.(**Subscriptions)
					return ok
				})).DoAndReturn(setupMockSubscriptions(map[string][]*Subscription{
					"mockrepo/mockorg": {
						{ChannelID: MockChannelID, CreatorID: MockCreatorID, Features: featureDiscussionComments, Repository: MockRepo},
					},
				})).Times(1)
				mockAPI.On("CreatePost", mock.Anything).Return(&model.Post{}, nil).Times(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.ExpectedCalls = nil
			tc.setup()

			p.postDiscussionCommentEvent(tc.event)

			mockAPI.AssertExpectations(t)
		})
	}
}

func mockSubscription(mockKVStore *mocks.MockKvStore) {
	mockKVStore.EXPECT().Get(SubscriptionsKey, mock.MatchedBy(func(val any) bool {
		_, ok := val.(**Subscriptions)
		return ok
	})).DoAndReturn(func(key string, value any) error {
		if v, ok := value.(**Subscriptions); ok {
			*v = GetMockSubscriptions()
		}
		return nil
	}).Times(1)
}

func setupMockSubscriptions(subs map[string][]*Subscription) func(string, any) error {
	return func(_ string, value any) error {
		if v, ok := value.(**Subscriptions); ok {
			*v = &Subscriptions{
				Repositories: subs,
			}
		}
		return nil
	}
}

func setByteValue(data string) func(key string, value any) error {
	return func(key string, value any) error {
		if v, ok := value.(*[]byte); ok {
			*v = []byte(data)
		}
		return nil
	}
}

func newPlugin(userID string, gitHubURL string) *Plugin {
	p := NewPlugin()
	p.initializeAPI()
	p.SetDriver(&plugintest.Driver{})
	p.store = &pluginapi.MemoryStore{}
	token, _ := generateSecret()
	encryptionKey, _ := generateSecret()
	encryptedToken, _ := encrypt([]byte(encryptionKey), token)
	_, _ = p.store.Set(userID+githubTokenKey, GitHubUserInfo{
		UserID: userID,
		Token: &oauth2.Token{
			AccessToken: encryptedToken,
		},
	})
	p.setConfiguration(&Configuration{
		EncryptionKey:     encryptionKey,
		GitHubOrg:         gitHubOrginization,
		WebhookSecret:     webhookSecret,
		EnterpriseBaseURL: gitHubURL,
	})

	_ = p.AddSubscription(
		gitHubOrginization+"/test-repo",
		&Subscription{
			ChannelID: "1",
			CreatorID: userID,
			Features:  Features(strings.Join([]string{featureIssues, featureIssueCreation}, ",")),
			Flags:     SubscriptionFlags{IncludeOnlyOrgMembers: true},
		},
	)

	return p
}

func mockGitHubServer(user string) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != fmt.Sprintf("/api/v3/orgs/%v/members/%v", gitHubOrginization, user) {
			http.Error(w, "Not found", http.StatusNotFound)
			return
		}

		switch user {
		case orgMember:
			w.WriteHeader(http.StatusNoContent)
		case orgCollaborator:
			w.WriteHeader(http.StatusFound)
		}
	}))

	return ts
}

func TestPostPullRequestEvent_MergedLinkedIssueLabelMatch(t *testing.T) {
	tests := []struct {
		name          string
		linkedIssues  string
		subscriptions map[string][]*Subscription
		event         *github.PullRequestEvent
		expectPosts   int
		expectLinked  bool
		expectChannel string
		failFirstPost bool
		assertQuery   bool
	}{
		{
			name:         "same-repo linked issue label match posts once with linked issue line",
			linkedIssues: `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":12,"title":"Fix bug","url":"https://github.com/mockOrg/mockRepo/issues/12","repository":{"nameWithOwner":"mockorg/mockrepo"},"labels":{"nodes":[{"name":"bug"}]}}]}}}}}`,
			subscriptions: map[string][]*Subscription{
				"mockorg/mockrepo": {
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged,label:\"bug\""},
				},
			},
			event:        getMockMergedPREvent(nil),
			expectPosts:  1,
			expectLinked: true,
			assertQuery:  true,
		},
		{
			name:         "linked issue in different repo with matching label does not post",
			linkedIssues: `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":12,"title":"Fix bug","url":"https://github.com/other/repo/issues/12","repository":{"nameWithOwner":"other/repo"},"labels":{"nodes":[{"name":"bug"}]}}]}}}}}`,
			subscriptions: map[string][]*Subscription{
				"mockorg/mockrepo": {
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged,label:\"bug\""},
				},
			},
			event:       getMockMergedPREvent(nil),
			expectPosts: 0,
		},
		{
			name:         "linked issue with empty repository is skipped",
			linkedIssues: `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":12,"title":"Fix bug","url":"https://github.com/mockOrg/mockRepo/issues/12","repository":{"nameWithOwner":""},"labels":{"nodes":[{"name":"bug"}]}}]}}}}}`,
			subscriptions: map[string][]*Subscription{
				"mockorg/mockrepo": {
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged,label:\"bug\""},
				},
			},
			event:       getMockMergedPREvent(nil),
			expectPosts: 0,
		},
		{
			name:         "two matching subscriptions in same channel post once",
			linkedIssues: `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":12,"title":"Fix bug","url":"https://github.com/mockOrg/mockRepo/issues/12","repository":{"nameWithOwner":"mockorg/mockrepo"},"labels":{"nodes":[{"name":"bug"}]}}]}}}}}`,
			subscriptions: map[string][]*Subscription{
				"mockorg/mockrepo": {
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged,label:\"bug\""},
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged,label:\"bug\""},
				},
			},
			event:        getMockMergedPREvent(nil),
			expectPosts:  1,
			expectLinked: true,
		},
		{
			name:         "linked-issue lookup failure does not block other subscriptions",
			linkedIssues: `{"errors":[{"message":"boom"}]}`,
			subscriptions: map[string][]*Subscription{
				"mockorg/mockrepo": {
					// label-filtered subscription: lookup fails, so it should not match/post
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged,label:\"bug\""},
					// no label filter => should still post
					{ChannelID: "channel2", CreatorID: "user1", Features: "pulls_merged"},
				},
			},
			event:         getMockMergedPREvent(nil),
			expectPosts:   1,
			expectChannel: "channel2",
		},
		{
			name:         "create post failure falls back to another matching subscription",
			linkedIssues: `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":12,"title":"Fix bug","url":"https://github.com/mockOrg/mockRepo/issues/12","repository":{"nameWithOwner":"mockorg/mockrepo"},"labels":{"nodes":[{"name":"bug"}]}}]}}}}}`,
			subscriptions: map[string][]*Subscription{
				"mockorg/mockrepo": {
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged"},
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged,label:\"bug\""},
				},
			},
			event:         getMockMergedPREvent(nil),
			expectPosts:   1,
			expectChannel: "channel1",
			failFirstPost: true,
		},
		{
			name:         "merged PR label match posts once without linked issue lookup",
			linkedIssues: `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[]}}}}}`,
			subscriptions: map[string][]*Subscription{
				"mockorg/mockrepo": {
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls_merged,label:\"bug\""},
				},
			},
			event:        getMockMergedPREvent([]string{"bug"}),
			expectPosts:  1,
			expectLinked: false,
			assertQuery:  false,
		},
		{
			name:         "pulls subscription matches linked issue label on merged PR",
			linkedIssues: `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":12,"title":"Fix bug","url":"https://github.com/mockOrg/mockRepo/issues/12","repository":{"nameWithOwner":"mockorg/mockrepo"},"labels":{"nodes":[{"name":"bug"}]}}]}}}}}`,
			subscriptions: map[string][]*Subscription{
				"mockorg/mockrepo": {
					{ChannelID: "channel1", CreatorID: "user1", Features: "pulls,label:\"bug\""},
				},
			},
			event:        getMockMergedPREvent(nil),
			expectPosts:  1,
			expectLinked: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var queryVars struct {
				Owner  string `json:"owner"`
				Name   string `json:"name"`
				Number int    `json:"number"`
			}
			querySeen := false
			gql := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Variables struct {
						Owner  string `json:"owner"`
						Name   string `json:"name"`
						Number int    `json:"number"`
					} `json:"variables"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				queryVars = body.Variables
				querySeen = true
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.linkedIssues))
			}))
			defer gql.Close()

			orig := testOAuthServerURL
			testOAuthServerURL = gql.URL
			t.Cleanup(func() { testOAuthServerURL = orig })

			p := newPlugin("user1", "")
			p.setConfiguration(&Configuration{
				EncryptionKey: p.getConfiguration().EncryptionKey,
				GitHubOrg:     "mockOrg",
			})
			token, _ := generateSecret()
			encryptedToken, _ := encrypt([]byte(p.getConfiguration().EncryptionKey), token)
			_, _ = p.store.Set("user1"+githubTokenKey, GitHubUserInfo{UserID: "user1", GitHubUsername: "user1", Token: &oauth2.Token{AccessToken: encryptedToken}})

			mockAPI := &plugintest.API{}
			for _, n := range []string{"LogDebug", "LogWarn", "LogError", "LogInfo"} {
				for i := range 12 {
					args := make([]interface{}, i+1)
					args[0] = mock.Anything
					for j := 1; j < len(args); j++ {
						args[j] = mock.Anything
					}
					mockAPI.On(n, args...).Return(nil).Maybe()
				}
			}
			var posts []*model.Post
			postCalls := 0
			mockAPI.On("CreatePost", mock.AnythingOfType("*model.Post")).Run(func(args mock.Arguments) {
				postCalls++
				post := args.Get(0).(*model.Post)
				posts = append(posts, &model.Post{ChannelId: post.ChannelId, Message: post.Message, Props: post.Props, Type: post.Type})
			}).Return(func(*model.Post) *model.Post { return &model.Post{} }, func(*model.Post) *model.AppError {
				if tc.failFirstPost && postCalls == 1 {
					return &model.AppError{Message: "boom"}
				}
				return nil
			}).Maybe()
			p.SetAPI(mockAPI)
			p.client = pluginapi.NewClient(p.API, p.Driver)

			require.NoError(t, p.StoreSubscriptions(&Subscriptions{Repositories: tc.subscriptions}))

			p.postPullRequestEvent(tc.event)
			if tc.failFirstPost {
				assert.Len(t, posts, 2, "expected attempted post plus fallback post")
			}
			successPosts := make([]*model.Post, 0, len(posts))
			for i, post := range posts {
				if tc.failFirstPost && i == 0 {
					continue
				}
				successPosts = append(successPosts, post)
			}
			require.Len(t, successPosts, tc.expectPosts)
			if tc.assertQuery {
				require.True(t, querySeen)
				assert.Equal(t, "mockOrg", queryVars.Owner)
				assert.Equal(t, "mockRepo", queryVars.Name)
				assert.Equal(t, 42, queryVars.Number)
			}
			if tc.expectLinked && len(successPosts) > 0 {
				assert.Contains(t, successPosts[len(successPosts)-1].Message, "Linked issue: [#12 Fix bug](https://github.com/mockOrg/mockRepo/issues/12) (`bug`)")
			}
			if !tc.expectLinked && tc.name == "merged PR label match posts once without linked issue lookup" && len(successPosts) > 0 {
				assert.NotContains(t, successPosts[0].Message, "Linked issue:")
				assert.False(t, querySeen)
			}
			if tc.expectChannel != "" && len(successPosts) > 0 {
				assert.Equal(t, tc.expectChannel, successPosts[len(successPosts)-1].ChannelId)
			}
			if tc.failFirstPost {
				require.Len(t, posts, 2)
				assert.Contains(t, posts[0].Message, "Linked issue: [#12 Fix bug]")
				assert.Contains(t, posts[1].Message, "Linked issue: [#12 Fix bug]")
			}
			if tc.name == "linked-issue lookup failure does not block other subscriptions" && len(posts) > 0 {
				assert.NotContains(t, posts[0].Message, "Linked issue:")
			}
		})
	}
}

func getMockMergedPREvent(prLabels []string) *github.PullRequestEvent {
	labels := make([]*github.Label, 0, len(prLabels))
	for _, l := range prLabels {
		labels = append(labels, &github.Label{Name: &l})
	}
	return &github.PullRequestEvent{
		Action: new(actionClosed),
		Repo: &github.Repository{
			Name:     new("mockRepo"),
			FullName: new("mockorg/mockrepo"),
			Owner:    &github.User{Login: new("mockOrg")},
			Private:  new(false),
		},
		PullRequest: &github.PullRequest{
			Number:  new(42),
			Title:   new("Test PR"),
			HTMLURL: new("https://github.com/mockOrg/mockRepo/pull/42"),
			State:   new("closed"),
			Merged:  new(true),
			User:    &github.User{Login: new("author")},
			Labels:  labels,
		},
		Sender: &github.User{Login: new("sender")},
	}
}
func TestIncludeOnlyOrgMembers(t *testing.T) {
	tests := []struct {
		name         string
		user         github.User
		subscription Subscription
		expectWarn   bool
		want         bool
	}{
		{
			name: "IncludeOnlyOrgMembers flag is false",
			user: github.User{
				Login: new(orgMember),
			},
			subscription: Subscription{
				Flags: SubscriptionFlags{IncludeOnlyOrgMembers: false},
			},
			expectWarn: false,
			want:       false,
		},
		{
			name: "Failed to get GitHub Client",
			user: github.User{
				Login: new(orgMember),
			},
			subscription: Subscription{
				CreatorID: model.NewId(),
				Flags:     SubscriptionFlags{IncludeOnlyOrgMembers: true},
			},
			expectWarn: true,
			want:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Helper()
			user := *tt.user.Login
			server := mockGitHubServer(user)
			gitHubPlugin := newPlugin(model.NewId(), server.URL)
			api := plugintest.NewAPI(t)
			if tt.expectWarn {
				api.On("LogWarn", mock.AnythingOfType("string"), "error", mock.AnythingOfType("string")).Return(nil)
			}
			gitHubPlugin.SetAPI(api)
			gitHubPlugin.client = pluginapi.NewClient(gitHubPlugin.API, gitHubPlugin.Driver)

			got := gitHubPlugin.shouldDenyEventDueToNotOrgMember(&tt.user, &tt.subscription)
			assert.Equal(t, tt.want, got)
		})
	}
}
