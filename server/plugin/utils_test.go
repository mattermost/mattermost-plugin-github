// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/go-github/v54/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

func TestParseGitHubUsernameFromText(t *testing.T) {
	tcs := []struct {
		Text     string
		Expected []string
	}{
		{Text: "@jwilander", Expected: []string{"jwilander"}},
		{Text: "@jwilander.", Expected: []string{"jwilander"}},
		{Text: ".@jwilander", Expected: []string{"jwilander"}},
		{Text: " @jwilander ", Expected: []string{"jwilander"}},
		{Text: "@1jwilander", Expected: []string{"1jwilander"}},
		{Text: "@j", Expected: []string{"j"}},
		{Text: "@", Expected: []string{}},
		{Text: "", Expected: []string{}},
		{Text: "jwilander", Expected: []string{}},
		{Text: "@jwilander-", Expected: []string{}},
		{Text: "@-jwilander", Expected: []string{}},
		{Text: "@jwil--ander", Expected: []string{}},
		{Text: "@jwilander @jwilander2", Expected: []string{"jwilander", "jwilander2"}},
		{Text: "@jwilander2 @jwilander", Expected: []string{"jwilander2", "jwilander"}},
		{Text: "Hey @jwilander and @jwilander2!", Expected: []string{"jwilander", "jwilander2"}},
		{Text: "@jwilander @jwilan--der2", Expected: []string{"jwilander"}},
	}

	for _, tc := range tcs {
		assert.Equal(t, tc.Expected, parseGitHubUsernamesFromText(tc.Text))
	}
}

func TestFixGithubNotificationSubjectURL(t *testing.T) {
	tcs := []struct {
		Text     string
		Expected string
		IssueNum string
	}{
		{Text: "https://api.github.com/repos/jwilander/mattermost-webapp/issues/123", Expected: "https://github.com/jwilander/mattermost-webapp/issues/123"},
		{Text: "https://api.github.com/repos/jwilander/mattermost-webapp/pulls/123", Expected: "https://github.com/jwilander/mattermost-webapp/pull/123"},
		{Text: "https://enterprise.github.com/api/v3/jwilander/mattermost-webapp/issues/123", Expected: "https://enterprise.github.com/jwilander/mattermost-webapp/issues/123"},
		{Text: "https://enterprise.github.com/api/v3/jwilander/mattermost-webapp/pull/123", Expected: "https://enterprise.github.com/jwilander/mattermost-webapp/pull/123"},
		{Text: "https://api.github.com/repos/mattermost/mattermost-server/commits/cc6c385d3e8903546fc6fc856bf468ad09b70913", Expected: "https://github.com/mattermost/mattermost-server/commit/cc6c385d3e8903546fc6fc856bf468ad09b70913"},
		{Text: "https://api.github.com/repos/user/rate_my_cakes/issues/comments/655139214", Expected: "https://github.com/user/rate_my_cakes/issues/4#issuecomment-655139214", IssueNum: "4"},
		{Text: "https://api.github.com/repos/mattermost/mattermost-plugin-incident-response/comments/42623107", Expected: "https://github.com/mattermost/mattermost-plugin-incident-response/commit/0a1b4c94837f9e821080d2918c873c524c792dfd#commitcomment-42623107", IssueNum: "0a1b4c94837f9e821080d2918c873c524c792dfd"},
		{Text: "https://enterprise.github.com/api/v3/repos/mattermost/mattermost-plugin-incident-response/comments/42623107", Expected: "https://enterprise.github.com/mattermost/mattermost-plugin-incident-response/commit/0a1b4c94837f9e821080d2918c873c524c792dfd#commitcomment-42623107", IssueNum: "0a1b4c94837f9e821080d2918c873c524c792dfd"},
		{Text: "https://api.github.com/repos/mattermost/mattermost-plugin-github/pulls/comments/203001043", Expected: "https://github.com/mattermost/mattermost-plugin-github/pull/2#discussion_r203001043", IssueNum: "2"},
		{Text: "https://api.github.com/repos/user/comments/issues/4", Expected: "https://github.com/user/comments/issues/4", IssueNum: "4"},
		{Text: "https://api.github.com/repos/user/issues/comments/42623107", Expected: "https://github.com/user/issues/commit/0a1b4c94837f9e821080d2918c873c524c792dfd#commitcomment-42623107", IssueNum: "0a1b4c94837f9e821080d2918c873c524c792dfd"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/r/issues/comments/9", Expected: "https://ghe.example.com/github/o/r/issues/4#issuecomment-9", IssueNum: "4"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/r/pulls/comments/203001043", Expected: "https://ghe.example.com/github/o/r/pull/2#discussion_r203001043", IssueNum: "2"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/r/comments/42623107", Expected: "https://ghe.example.com/github/o/r/commit/0a1b4c94837f9e821080d2918c873c524c792dfd#commitcomment-42623107", IssueNum: "0a1b4c94837f9e821080d2918c873c524c792dfd"},
		{Text: "https://ghe.example.com/sub/github/api/v3/repos/o/r/comments/42623107", Expected: "https://ghe.example.com/sub/github/o/r/commit/0a1b4c94837f9e821080d2918c873c524c792dfd#commitcomment-42623107", IssueNum: "0a1b4c94837f9e821080d2918c873c524c792dfd"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/issues/comments/9", Expected: "https://ghe.example.com/github/o/issues/commit/abc#commitcomment-9", IssueNum: "abc"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/issues/issues/comments/9", Expected: "https://ghe.example.com/github/o/issues/issues/4#issuecomment-9", IssueNum: "4"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/issues/pulls/comments/9", Expected: "https://ghe.example.com/github/o/issues/pull/2#discussion_r9", IssueNum: "2"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/pull/comments/9", Expected: "https://ghe.example.com/github/o/pull/commit/abc#commitcomment-9", IssueNum: "abc"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/pull/issues/comments/9", Expected: "https://ghe.example.com/github/o/pull/issues/4#issuecomment-9", IssueNum: "4"},
		{Text: "https://ghe.example.com/github/api/v3/repos/o/pull/pulls/comments/9", Expected: "https://ghe.example.com/github/o/pull/pull/2#discussion_r9", IssueNum: "2"},
	}

	for _, tc := range tcs {
		assert.Equal(t, tc.Expected, fixGithubNotificationSubjectURL(tc.Text, tc.IssueNum))
	}
}

func TestParseOwnerAndRepo(t *testing.T) {
	tcs := []struct {
		Full          string
		BaseURL       string
		ExpectedOwner string
		ExpectedRepo  string
	}{
		{Full: "mattermost", BaseURL: "", ExpectedOwner: "mattermost", ExpectedRepo: ""},
		{Full: "mattermost", BaseURL: "https://github.com/", ExpectedOwner: "mattermost", ExpectedRepo: ""},
		{Full: "https://example.org/mattermost", BaseURL: "https://example.org/", ExpectedOwner: "mattermost", ExpectedRepo: ""},
		{Full: "https://github.com/mattermost", BaseURL: "https://github.com/", ExpectedOwner: "mattermost", ExpectedRepo: ""},
		{Full: "mattermost/mattermost-server", BaseURL: "", ExpectedOwner: "mattermost", ExpectedRepo: "mattermost-server"},
		{Full: "mattermost/mattermost-server", BaseURL: "https://github.com/", ExpectedOwner: "mattermost", ExpectedRepo: "mattermost-server"},
		{Full: "https://example.org/mattermost/mattermost-server", BaseURL: "https://example.org/", ExpectedOwner: "mattermost", ExpectedRepo: "mattermost-server"},
		{Full: "https://github.com/mattermost/mattermost-server", BaseURL: "https://github.com/", ExpectedOwner: "mattermost", ExpectedRepo: "mattermost-server"},
		{Full: "", BaseURL: "", ExpectedOwner: "", ExpectedRepo: ""},
		{Full: "mattermost/mattermost/invalid_repo_url", BaseURL: "", ExpectedOwner: "mattermost", ExpectedRepo: "mattermost"},
		{Full: "https://github.com/mattermost/mattermost/invalid_repo_url", BaseURL: "https://github.com/", ExpectedOwner: "mattermost", ExpectedRepo: "mattermost"},
	}

	for i, tc := range tcs {
		t.Run(fmt.Sprintf("%v", i), func(t *testing.T) {
			owner, repo := parseOwnerAndRepo(tc.Full, tc.BaseURL)

			assert.Equal(t, tc.ExpectedOwner, owner)
			assert.Equal(t, tc.ExpectedRepo, repo)
		})
	}
}

func TestIsFlag(t *testing.T) {
	tcs := []struct {
		Text     string
		Expected bool
	}{
		{Text: "--test-flag", Expected: true},
		{Text: "--testFlag", Expected: true},
		{Text: "test-no-flag", Expected: false},
		{Text: "testNoFlag", Expected: false},
		{Text: "test no flag", Expected: false},
	}

	for _, tc := range tcs {
		assert.Equal(t, tc.Expected, isFlag(tc.Text))
	}
}

func TestParseFlag(t *testing.T) {
	tcs := []struct {
		Text     string
		Expected string
	}{
		{Text: "--test-flag", Expected: "test-flag"},
		{Text: "--testFlag", Expected: "testFlag"},
		{Text: "testNoFlag", Expected: "testNoFlag"},
	}

	for _, tc := range tcs {
		assert.Equal(t, tc.Expected, parseFlag(tc.Text))
	}
}

func TestGetLineNumbers(t *testing.T) {
	tcs := []struct {
		input      string
		start, end int
	}{
		{
			input: "L19",
			start: 16,
			end:   22,
		}, {
			input: "L19-L23",
			start: 19,
			end:   23,
		}, {
			input: "L23-L19",
			start: -1,
			end:   -1,
		}, {
			input: "L",
			start: -1,
			end:   -1,
		}, {
			input: "bad",
			start: -1,
			end:   -1,
		}, {
			input: "L99-",
			start: 99,
			end:   -1,
		}, {
			input: "L2",
			start: 0,
			end:   5,
		},
	}
	for _, tc := range tcs {
		start, end := getLineNumbers(tc.input)
		assert.Equalf(t, tc.start, start, "unexpected start index for getLineNumbers(%q)", tc.input)
		assert.Equalf(t, tc.end, end, "unexpected end index for getLineNumbers(%q)", tc.input)
	}
}

func TestInsideLink(t *testing.T) {
	tcs := []struct {
		input    string
		index    int
		expected bool
	}{
		{
			input:    "[text](link)",
			index:    7,
			expected: true,
		}, {
			input:    "[text]( link space)",
			index:    8,
			expected: true,
		}, {
			input:    "text](link",
			index:    6,
			expected: true,
		}, {
			input:    "text] (link)",
			index:    7,
			expected: false,
		}, {
			input:    "text](link)",
			index:    6,
			expected: true,
		}, {
			input:    "link",
			index:    0,
			expected: false,
		}, {
			input:    " (link)",
			index:    2,
			expected: false,
		},
	}

	for _, tc := range tcs {
		assert.Equalf(t, tc.expected, isInsideLink(tc.input, tc.index), "unexpected result for isInsideLink(%q, %d)", tc.input, tc.index)
	}
}

func TestReviewSLAMarkdown(t *testing.T) {
	created := time.Date(2025, 3, 10, 15, 30, 0, 0, time.UTC)
	ts := github.Timestamp{Time: created}

	t.Run("disabled when target is zero", func(t *testing.T) {
		s, overdue := reviewSLAMarkdown(ts, 0, time.Date(2025, 3, 20, 0, 0, 0, 0, time.UTC), slaDayTypeCalendar)
		assert.Empty(t, s)
		assert.False(t, overdue)
	})

	t.Run("overdue", func(t *testing.T) {
		// Due March 15 (10th + 5), today March 19 -> 4 days overdue
		now := time.Date(2025, 3, 19, 12, 0, 0, 0, time.UTC)
		s, overdue := reviewSLAMarkdown(ts, 5, now, slaDayTypeCalendar)
		assert.True(t, overdue)
		assert.Contains(t, s, "4 days overdue")
	})

	t.Run("due in future", func(t *testing.T) {
		// Due March 20 (10th + 10), today March 18 -> 2 days
		now := time.Date(2025, 3, 18, 12, 0, 0, 0, time.UTC)
		s, overdue := reviewSLAMarkdown(ts, 10, now, slaDayTypeCalendar)
		assert.False(t, overdue)
		assert.Contains(t, s, "Due in 2 days")
	})

	t.Run("due today", func(t *testing.T) {
		now := time.Date(2025, 3, 20, 23, 59, 0, 0, time.UTC)
		s, overdue := reviewSLAMarkdown(ts, 10, now, slaDayTypeCalendar)
		assert.False(t, overdue)
		assert.Contains(t, s, "Due today")
	})
}

func TestAddBusinessDays(t *testing.T) {
	// Friday 2025-03-14
	fri := time.Date(2025, 3, 14, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2025, 3, 17, 0, 0, 0, 0, time.UTC), addBusinessDays(fri, 1)) // Mon
	assert.Equal(t, time.Date(2025, 3, 18, 0, 0, 0, 0, time.UTC), addBusinessDays(fri, 2)) // Tue
	assert.Equal(t, time.Date(2025, 3, 21, 0, 0, 0, 0, time.UTC), addBusinessDays(fri, 5)) // next Fri

	sat := time.Date(2025, 3, 15, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2025, 3, 17, 0, 0, 0, 0, time.UTC), addBusinessDays(sat, 1)) // Mon

	sun := time.Date(2025, 3, 16, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2025, 3, 17, 0, 0, 0, 0, time.UTC), addBusinessDays(sun, 1)) // Mon
}

func TestIsWeekend(t *testing.T) {
	// 2025-03-14 is a Friday.
	fri := time.Date(2025, 3, 14, 23, 59, 0, 0, time.UTC)
	assert.False(t, isWeekend(fri))
	assert.True(t, isWeekend(fri.AddDate(0, 0, 1)))  // Sat
	assert.True(t, isWeekend(fri.AddDate(0, 0, 2)))  // Sun
	assert.False(t, isWeekend(fri.AddDate(0, 0, 3))) // Mon
}

func TestSLADigestPausedAt(t *testing.T) {
	// 2025-03-15 is a Saturday.
	sat := time.Date(2025, 3, 15, 0, 1, 0, 0, time.UTC)
	mon := sat.AddDate(0, 0, 2)

	paused := &Configuration{PauseSLADigestOnWeekends: true}
	assert.True(t, paused.slaDigestPausedAt(sat))
	assert.False(t, paused.slaDigestPausedAt(mon))

	unpaused := &Configuration{}
	assert.False(t, unpaused.slaDigestPausedAt(sat))
}

func TestSLADiffDaysBusiness(t *testing.T) {
	// Friday evening request, 2 business-day target → due Tuesday.
	fri := github.Timestamp{Time: time.Date(2025, 3, 14, 18, 0, 0, 0, time.UTC)}
	mon := time.Date(2025, 3, 17, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, 1, slaDiffDays(fri, 2, mon, slaDayTypeBusiness), "Mon should be due in 1 calendar day")

	tue := time.Date(2025, 3, 18, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, 0, slaDiffDays(fri, 2, tue, slaDayTypeBusiness), "Tue should be due today")

	wed := time.Date(2025, 3, 19, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, -1, slaDiffDays(fri, 2, wed, slaDayTypeBusiness), "Wed should be 1 calendar day overdue")

	// Same start/target in calendar mode: Fri+2 = Sun → Mon is already overdue.
	assert.Equal(t, -1, slaDiffDays(fri, 2, mon, slaDayTypeCalendar))
}

func TestGetToDoDisplayText(t *testing.T) {
	type input struct {
		title      string
		url        string
		notifType  string
		repository *github.Repository
	}
	tcs := []struct {
		name string
		in   input
		want string
	}{
		{
			name: "title shorter than threshold, single-word repo name & empty notification type",
			in: input{
				"Issue title with less than 80 characters",
				"https://github.com/mattermost/repo/issues/42",
				"",
				nil,
			},
			want: "* [mattermost/repo](https://github.com/mattermost/repo) : [Issue title with less than 80 characters](https://github.com/mattermost/repo/issues/42)\n",
		},
		{
			name: "title longer than threshold, multi-word repo name & Issue notification type",
			in: input{
				"This is an issue title which has with more than 80 characters and is completely random",
				"https://github.com/mattermost/mattermost-plugin-github/issues/42",
				"Issue",
				nil,
			},
			want: "* [mattermost/...github](https://github.com/mattermost/mattermost-plugin-github) Issue : [This is an issue title which has with more than 80 characters and is completely...](https://github.com/mattermost/mattermost-plugin-github/issues/42)\n",
		},
		{
			name: "title longer than threshold, multi-word repo name & Issue notification type",
			in: input{
				"Test discussion title!",
				"",
				"Discussion",
				&github.Repository{
					HTMLURL: model.NewPointer("https://github.com/mattermost/mattermost-plugin-github"),
					Owner: &github.User{
						Login: model.NewPointer("mattermost"),
					},
					Name: model.NewPointer("mattermost-plugin-github"),
				},
			},
			want: "* [mattermost/...github](https://github.com/mattermost/mattermost-plugin-github) Discussion : Test discussion title!\n",
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			got := getToDoDisplayText("https://github.com/", tc.in.title, tc.in.url, tc.in.notifType, tc.in.repository)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestLastN(t *testing.T) {
	tcs := []struct {
		Text     string
		N        int
		Expected string
	}{
		{Text: "", N: -99, Expected: ""},
		{Text: "", N: -1, Expected: ""},
		{Text: "", N: 0, Expected: ""},
		{Text: "", N: 1, Expected: ""},
		{Text: "", N: 99, Expected: ""},
		{Text: "abcdef", N: 4, Expected: "**cdef"},
		{Text: "abcdefghi", N: 2, Expected: "***hi"},
		{Text: "abcdefghi", N: 0, Expected: "***"},
		{Text: "abcdefghi", N: 99, Expected: "abcdefghi"},
	}

	for _, tc := range tcs {
		assert.Equal(t, tc.Expected, lastN(tc.Text, tc.N))
	}
}

func TestParseScopes(t *testing.T) {
	tests := []struct {
		name     string
		header   string
		expected []string
	}{
		{name: "empty header", header: "", expected: nil},
		{name: "single scope", header: "repo", expected: []string{"repo"}},
		{name: "multiple scopes", header: "repo, notifications, read:org", expected: []string{"repo", "notifications", "read:org"}},
		{name: "public_repo only", header: "public_repo, notifications", expected: []string{"public_repo", "notifications"}},
		{name: "extra whitespace", header: "  repo ,  notifications , read:org  ", expected: []string{"repo", "notifications", "read:org"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := parseScopes(tc.header)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestValidateOAuthScopes(t *testing.T) {
	makeResponse := func(scopes string) *github.Response {
		h := make(http.Header)
		h.Set(oauthScopesHeader, scopes)
		return &github.Response{
			Response: &http.Response{
				Header: h,
			},
		}
	}

	tests := []struct {
		name              string
		resp              *github.Response
		privateAllowed    bool
		enablePrivateRepo bool
		expectError       bool
	}{
		{
			name:              "private allowed and enabled — skip validation",
			resp:              makeResponse("repo, notifications, read:org"),
			privateAllowed:    true,
			enablePrivateRepo: true,
			expectError:       false,
		},
		{
			name:              "private not allowed — public_repo is fine",
			resp:              makeResponse("public_repo, notifications, read:org"),
			privateAllowed:    false,
			enablePrivateRepo: false,
			expectError:       false,
		},
		{
			name:              "private not allowed — repo scope is rejected",
			resp:              makeResponse("repo, notifications, read:org"),
			privateAllowed:    false,
			enablePrivateRepo: false,
			expectError:       true,
		},
		{
			name:              "private allowed but admin disabled — repo scope is rejected",
			resp:              makeResponse("repo, notifications, read:org"),
			privateAllowed:    true,
			enablePrivateRepo: false,
			expectError:       true,
		},
		{
			name:              "nil response — returns error",
			resp:              nil,
			privateAllowed:    false,
			enablePrivateRepo: false,
			expectError:       true,
		},
		{
			name: "nil inner response — returns error",
			resp: &github.Response{
				Response: nil,
			},
			privateAllowed:    false,
			enablePrivateRepo: false,
			expectError:       true,
		},
		{
			name:              "empty scope header — no error",
			resp:              makeResponse(""),
			privateAllowed:    false,
			enablePrivateRepo: false,
			expectError:       false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPlugin()
			p.setConfiguration(&Configuration{
				EnablePrivateRepo: tc.enablePrivateRepo,
			})

			err := p.validateOAuthScopes(tc.resp, tc.privateAllowed)
			if tc.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestGetSiteURL(t *testing.T) {
	for name, tc := range map[string]struct {
		siteURL     *string
		expectedURL string
		expectErr   bool
	}{
		"nil SiteURL":        {siteURL: nil, expectErr: true},
		"empty SiteURL":      {siteURL: model.NewPointer(""), expectErr: true},
		"valid SiteURL":      {siteURL: model.NewPointer("https://example.com"), expectedURL: "https://example.com"},
		"trailing slash cut": {siteURL: model.NewPointer("https://example.com/"), expectedURL: "https://example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			api := &plugintest.API{}
			api.On("GetConfig").Return(&model.Config{
				ServiceSettings: model.ServiceSettings{SiteURL: tc.siteURL},
			})
			client := pluginapi.NewClient(api, nil)

			siteURL, err := getSiteURL(client)
			if tc.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedURL, siteURL)
		})
	}
}
