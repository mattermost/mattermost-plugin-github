// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v54/github"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi/actions"
)

const (
	actionGetIssue           = "get_issue"
	actionGetPullRequest     = "get_pull_request"
	actionGetComment         = "get_comment"
	actionGetWorkflowRun     = "get_workflow_run"
	actionSearchIssues       = "search_issues"
	actionGetTodo            = "get_todo"
	actionCreateIssue        = "create_issue"
	actionCreateIssueComment = "create_issue_comment"
	actionAddLabels          = "add_labels"
	actionRemoveLabel        = "remove_label"
	actionSetIssueState      = "set_issue_state"
	actionRequestReviewers   = "request_reviewers"
	actionGetWebhookStatus   = "get_webhook_status"
	actionEnsureWebhook      = "ensure_webhook"

	readActionTimeoutSeconds  = 15
	writeActionTimeoutSeconds = 20
	// actionDeadlineMargin stops the plugin's own work before the server gives up on the call.
	actionDeadlineMargin = 2 * time.Second
)

type busActionHandler func(p *Plugin, ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error)

type busActionDef struct {
	Descriptor model.ActionDescriptor
	// ServiceAccount allows falling back to the configured service user.
	ServiceAccount bool
	Handler        busActionHandler
}

func (d busActionDef) descriptor(trusted []string) model.ActionDescriptor {
	descriptor := d.Descriptor
	descriptor.AllowedCallers = trusted
	return descriptor
}

var (
	inOwner  = textField("owner", "Owner", "Repository owner login.")
	inRepo   = textField("repo", "Repository", "Repository name.")
	inNumber = intField("number", "Number", "Issue or pull request number.")

	outHTMLURL   = textField("html_url", "URL", "Link to the object on GitHub.")
	outCreatedAt = textField("created_at", "Created", "Creation time, RFC 3339.")
	outUpdatedAt = textField("updated_at", "Updated", "Last update time, RFC 3339.")
	outLabels    = textareaField("labels", "Labels", "Label names, one per line.")
)

// busActionDefs is a function rather than a variable because the handlers can reach the
// registration code, which would make a package-level table an initialization cycle.
func busActionDefs() []busActionDef {
	return []busActionDef{
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetIssue, Group: busGroupIssues, Label: "Get issue",
				Description:    "Fetch an issue, or a pull request as an issue.",
				Fields:         []model.EventField{inOwner, inRepo, inNumber},
				Results:        issueResultFields,
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getIssueAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetPullRequest, Group: busGroupPullRequests, Label: "Get pull request",
				Description:    "Fetch a pull request.",
				Fields:         []model.EventField{inOwner, inRepo, inNumber},
				Results:        pullRequestResultFields,
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getPullRequestAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetComment, Group: busGroupIssues, Label: "Get comment",
				Description: "Fetch an issue or pull request comment, or a pull request review comment.",
				Fields: []model.EventField{
					inOwner, inRepo,
					intField("comment_id", "Comment ID", "GitHub comment ID."),
					textField("kind", "Kind", "issue (default) for issue and pull request comments, or review for review comments."),
				},
				Results: []model.EventField{
					textareaField("body", "Body", "Comment text."),
					textField("author_login", "Author", "GitHub login of the comment author."),
					intField("number", "Number", "Issue or pull request number."),
					textField("path", "Path", "File the review comment is on."),
					outHTMLURL, outCreatedAt,
				},
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getCommentAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetWorkflowRun, Group: busGroupWorkflows, Label: "Get workflow run",
				Description: "Fetch a GitHub Actions workflow run and its failed jobs.",
				Fields:      []model.EventField{inOwner, inRepo, intField("run_id", "Run ID", "Workflow run ID.")},
				Results: []model.EventField{
					textField("name", "Name", "Workflow name."),
					textField("status", "Status", "Run status."),
					textField("conclusion", "Conclusion", "Run conclusion."),
					textField("head_branch", "Branch", "Branch the run ran on."),
					textField("head_sha", "Commit", "Commit SHA the run ran on."),
					intField("run_attempt", "Attempt", "Attempt number."),
					textField("trigger_event", "Trigger", "GitHub event that started the run."),
					textareaField("failed_jobs", "Failed jobs", "Names of failed or timed out jobs in the latest attempt, one per line."),
					outHTMLURL,
				},
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getWorkflowRunAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionSearchIssues, Group: busGroupIssues, Label: "Search issues",
				Description: "Search open issues, within the plugin's organizations when it is locked to any.",
				Fields:      []model.EventField{textField("query", "Query", "Search terms, in GitHub search syntax.")},
				Results: []model.EventField{
					textareaField("results", "Results", "One match per line: owner/repo#number title."),
					intField("count", "Count", "Number of matches returned."),
				},
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).searchIssuesAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetTodo, Group: busGroupAccounts, Label: "Get to-do summary",
				Description:    "The acting user's GitHub to-do summary (unread notifications, review requests, assignments and open pull requests), as Markdown.",
				Fields:         []model.EventField{},
				Results:        []model.EventField{textareaField("text", "Summary", "Markdown summary.")},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			Handler: (*Plugin).getTodoAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionCreateIssue, Group: busGroupIssues, Label: "Create issue",
				Description: "Create an issue. With a post, the issue links it and a reply is posted in its thread.",
				Fields: []model.EventField{
					inOwner, inRepo,
					textField("title", "Title", "Issue title."),
					textareaField("body", "Body", "Issue description, in Markdown."),
					textField("labels", "Labels", "Label names, separated by commas or new lines."),
					textField("assignees", "Assignees", "GitHub logins, separated by commas or new lines."),
					intField("milestone", "Milestone", "Milestone number."),
					idField("post_id", "Post", "Mattermost post the issue is created from."),
					idField("channel_id", "Channel", "Mattermost channel where the acting user gets a confirmation, when no post is given."),
				},
				Results: []model.EventField{
					intField("number", "Number", "Issue number."),
					outHTMLURL,
				},
				Emits:          []string{eventIssueOpened},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).createIssueAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionCreateIssueComment, Group: busGroupIssues, Label: "Comment on issue or pull request",
				Description: "Add a comment. With a post, the comment links it and a reply is posted in its thread.",
				Fields: []model.EventField{
					inOwner, inRepo, inNumber,
					textareaField("body", "Body", "Comment text, in Markdown."),
					idField("post_id", "Post", "Mattermost post to attach."),
				},
				Results: []model.EventField{
					intField("comment_id", "Comment ID", "GitHub comment ID."),
					outHTMLURL,
				},
				Emits:          []string{eventIssueCommentCreated},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).createIssueCommentAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionAddLabels, Group: busGroupIssues, Label: "Add labels",
				Description:    "Add labels to an issue or pull request.",
				Fields:         []model.EventField{inOwner, inRepo, inNumber, textField("labels", "Labels", "Label names, separated by commas or new lines.")},
				Results:        []model.EventField{outLabels},
				Emits:          []string{eventIssueLabeled, eventPullRequestLabeled},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).addLabelsAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionRemoveLabel, Group: busGroupIssues, Label: "Remove label",
				Description:    "Remove a label from an issue or pull request.",
				Fields:         []model.EventField{inOwner, inRepo, inNumber, textField("label", "Label", "Label name.")},
				Results:        []model.EventField{boolField("removed", "Removed", "True once the label is removed.")},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).removeLabelAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionSetIssueState, Group: busGroupIssues, Label: "Close or reopen",
				Description: "Close or reopen an issue or pull request.",
				Fields: []model.EventField{
					inOwner, inRepo, inNumber,
					textField("state", "State", "open or closed."),
					textField("state_reason", "Reason", "For issues: completed or not_planned when closing, reopened when reopening."),
				},
				Results: []model.EventField{
					textField("state", "State", "State after the change."),
					textField("state_reason", "Reason", "State reason after the change."),
				},
				Emits:          []string{eventIssueClosed, eventIssueReopened, eventPullRequestClosed, eventPullRequestReopened},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).setIssueStateAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionRequestReviewers, Group: busGroupPullRequests, Label: "Request reviewers",
				Description: "Request reviews from users or teams on a pull request.",
				Fields: []model.EventField{
					inOwner, inRepo, inNumber,
					textField("reviewers", "Reviewers", "GitHub logins, separated by commas or new lines."),
					textField("team_reviewers", "Team reviewers", "Team slugs, separated by commas or new lines."),
				},
				Results: []model.EventField{
					textareaField("requested_reviewers", "Requested reviewers", "Logins with a pending review request, one per line."),
					textareaField("requested_teams", "Requested teams", "Team slugs with a pending review request, one per line."),
				},
				Emits:          []string{eventPullRequestReviewRequested},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).requestReviewersAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetWebhookStatus, Group: busGroupSetup, Label: "Get webhook status",
				Description: "Report whether GitHub sends this server the webhooks the plugin needs for a repository or organization.",
				Fields:      []model.EventField{inOwner, textField("repo", "Repository", "Repository name; leave empty for the organization.")},
				Results: []model.EventField{
					boolField("configured", "Configured", "True when a plugin webhook exists."),
					intField("hook_id", "Webhook ID", "GitHub webhook ID."),
					boolField("active", "Active", "True when the webhook is active."),
					textField("level", "Level", "repository or organization."),
					textareaField("missing_events", "Missing events", "Events the webhook doesn't deliver, one per line."),
					boolField("verified", "Verified", "False when the organization's webhooks could not be checked."),
				},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getWebhookStatusAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionEnsureWebhook, Group: busGroupSetup, Label: "Ensure webhook",
				Description: "Create the plugin's webhook, or repair an existing one, for a repository or organization. Requires a system admin.",
				Fields:      []model.EventField{inOwner, textField("repo", "Repository", "Repository name; leave empty for the organization.")},
				Results: []model.EventField{
					intField("hook_id", "Webhook ID", "GitHub webhook ID."),
					boolField("created", "Created", "True when a webhook was created."),
					boolField("updated", "Updated", "True when an existing webhook was repaired."),
					textField("level", "Level", "repository or organization."),
					textareaField("missing_events", "Missing events", "Events the webhook still doesn't deliver, one per line."),
				},
				TimeoutSeconds: 30,
			},
			Handler: (*Plugin).ensureWebhookAction,
		},
	}
}

var issueResultFields = []model.EventField{
	textField("title", "Title", "Title."),
	textareaField("body", "Body", "Description, with HTML comments removed."),
	textField("state", "State", "open or closed."),
	textField("state_reason", "Reason", "State reason, for issues."),
	textField("author_login", "Author", "GitHub login of the author."),
	outLabels,
	textareaField("assignees", "Assignees", "Assignee logins, one per line."),
	boolField("is_pull_request", "Pull request", "True when the number belongs to a pull request."),
	intField("comments", "Comments", "Number of comments."),
	outHTMLURL, outCreatedAt, outUpdatedAt,
}

var pullRequestResultFields = []model.EventField{
	textField("title", "Title", "Title."),
	textareaField("body", "Body", "Description, with HTML comments removed."),
	textField("state", "State", "open or closed."),
	boolField("merged", "Merged", "True when merged."),
	boolField("draft", "Draft", "True for a draft."),
	textField("base_ref", "Base branch", "Branch the pull request merges into."),
	textField("head_ref", "Head branch", "Branch the pull request merges from."),
	textField("head_sha", "Head commit", "Head commit SHA."),
	textField("author_login", "Author", "GitHub login of the author."),
	outLabels,
	textareaField("requested_reviewers", "Requested reviewers", "Logins with a pending review request, one per line."),
	textareaField("requested_teams", "Requested teams", "Team slugs with a pending review request, one per line."),
	intField("additions", "Additions", "Added lines."),
	intField("deletions", "Deletions", "Deleted lines."),
	intField("changed_files", "Changed files", "Number of changed files."),
	intField("commits", "Commits", "Number of commits."),
	textField("mergeable_state", "Mergeable state", "GitHub's mergeable state, such as clean, blocked or dirty."),
	outHTMLURL, outCreatedAt, outUpdatedAt,
}

func busActionByType(actionType string) (busActionDef, bool) {
	for _, def := range busActionDefs() {
		if def.Descriptor.Type == actionType {
			return def, true
		}
	}
	return busActionDef{}, false
}

// OnActionCall is invoked when another plugin calls one of this plugin's actions.
func (p *Plugin) OnActionCall(c *plugin.Context, call *model.ActionCall) (*model.ActionResult, error) {
	if _, ok := busActionByType(call.Action); !ok {
		return nil, busError("OnActionCall", "unknown_action", http.StatusNotFound, call.Action)
	}
	if !p.getConfiguration().isEventBusTrustedPlugin(call.CallerPluginID) {
		return nil, busError("OnActionCall", "caller_not_trusted", http.StatusForbidden, call.CallerPluginID)
	}
	if p.client == nil {
		return nil, busError("OnActionCall", "not_ready", http.StatusServiceUnavailable, "")
	}
	return p.client.Actions.ServeActionCall(c, call)
}

func (p *Plugin) actionHandler(def busActionDef) actions.Handler {
	return func(actx *actions.Context, in actions.Fields) (actions.Fields, error) {
		where := def.Descriptor.Type
		if !p.getConfiguration().isEventBusTrustedPlugin(actx.CallerPluginID) {
			return nil, busError(where, "caller_not_trusted", http.StatusForbidden, actx.CallerPluginID)
		}
		identity, appErr := p.resolveActionIdentity(actx, def.ServiceAccount)
		if appErr != nil {
			return nil, appErr
		}

		ctx, cancel := context.WithTimeout(context.Background(), actionDeadline(def.Descriptor.TimeoutSeconds))
		defer cancel()

		out, err := def.Handler(p, ctx, identity, in)
		if err != nil {
			if _, ok := errors.AsType[*model.AppError](err); ok {
				return nil, err
			}
			return nil, githubAppError(where, err)
		}
		return out, nil
	}
}

// actionDeadline is the handler's own deadline, slightly under the declared timeout, because the
// server stops waiting at the timeout but can't cancel the handler.
func actionDeadline(timeoutSeconds int) time.Duration {
	timeout := time.Duration(timeoutSeconds) * time.Second
	if timeoutSeconds <= 0 {
		timeout = 20 * time.Second
	}
	return max(timeout-actionDeadlineMargin, time.Second)
}

func busError(where, reason string, status int, details string) *model.AppError {
	return model.NewAppError(where, "github.event_bus."+reason, nil, details, status)
}

// githubAppError maps a GitHub failure to an AppError that keeps GitHub's status where callers can
// act on it.
func githubAppError(where string, err error) *model.AppError {
	if appErr, ok := errors.AsType[*model.AppError](err); ok {
		return appErr
	}
	if setupErr, ok := errors.AsType[*webhookSetupError](err); ok {
		return busError(where, "invalid_input", setupErr.status, setupErr.message)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return busError(where, "timeout", http.StatusGatewayTimeout, err.Error())
	case errors.Is(err, errWebhookUnverifiable):
		return busError(where, "webhook_unverifiable", http.StatusConflict, err.Error())
	}
	if _, ok := errors.AsType[*github.RateLimitError](err); ok {
		return busError(where, "rate_limited", http.StatusTooManyRequests, err.Error())
	}
	if _, ok := errors.AsType[*github.AbuseRateLimitError](err); ok {
		return busError(where, "rate_limited", http.StatusTooManyRequests, err.Error())
	}
	if errResp, ok := errors.AsType[*github.ErrorResponse](err); ok && errResp.Response != nil {
		return busError(where, reasonForStatus(errResp.Response.StatusCode), statusForGitHub(errResp.Response.StatusCode), err.Error())
	}
	return busError(where, "github_error", http.StatusInternalServerError, err.Error())
}

func statusForGitHub(status int) int {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity:
		return status
	default:
		return http.StatusBadGateway
	}
}

func reasonForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_input"
	case http.StatusUnauthorized:
		return "github_unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed, http.StatusGone:
		return "disabled"
	case http.StatusUnprocessableEntity:
		return "invalid_request"
	default:
		return "github_error"
	}
}

func apiErrorToAppError(where string, apiErr *APIErrorResponse) *model.AppError {
	status := apiErr.StatusCode
	if status < http.StatusBadRequest {
		status = http.StatusInternalServerError
	}
	return busError(where, reasonForStatus(status), status, apiErr.Message)
}

func invalidInput(where, details string) *model.AppError {
	return busError(where, "invalid_input", http.StatusBadRequest, details)
}

// actionRepoInputs reads and checks owner and repo. The repository is optional only when
// repoOptional is set.
func actionRepoInputs(where string, in actions.Fields, repoOptional bool) (owner, repo string, appErr *model.AppError) {
	owner = strings.TrimSpace(in.Text("owner"))
	repo = strings.TrimSpace(in.Text("repo"))
	if owner == "" || strings.Contains(owner, "/") {
		return "", "", invalidInput(where, "owner is required")
	}
	if (repo == "" && !repoOptional) || strings.Contains(repo, "/") {
		return "", "", invalidInput(where, "repo is required")
	}
	return owner, repo, nil
}

func positiveInt(where string, in actions.Fields, key string) (int64, *model.AppError) {
	value := in.Int(key)
	if value <= 0 {
		return 0, invalidInput(where, key+" must be a positive number")
	}
	return value, nil
}

// parseListInput splits on new lines, or on commas when there are none, and drops blanks and duplicates.
func parseListInput(value string) []string {
	separator := ","
	if strings.Contains(value, "\n") {
		separator = "\n"
	}
	var items []string
	for item := range strings.SplitSeq(value, separator) {
		item = strings.TrimSpace(item)
		if item != "" && !slices.Contains(items, item) {
			items = append(items, item)
		}
	}
	return items
}

func formatTimestamp(t github.Timestamp) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func labelNames(labels []*github.Label) string {
	names := make([]string, 0, len(labels))
	for _, label := range labels {
		names = append(names, label.GetName())
	}
	return strings.Join(names, "\n")
}

func userLogins(users []*github.User) string {
	logins := make([]string, 0, len(users))
	for _, user := range users {
		logins = append(logins, user.GetLogin())
	}
	return strings.Join(logins, "\n")
}

func teamSlugs(teams []*github.Team) string {
	slugs := make([]string, 0, len(teams))
	for _, team := range teams {
		slugs = append(slugs, team.GetSlug())
	}
	return strings.Join(slugs, "\n")
}

func (p *Plugin) actionGitHubClient(ctx context.Context, where string, identity *actionIdentity) (*github.Client, *model.AppError) {
	client := p.githubConnectUser(ctx, identity.info)
	if client == nil {
		return nil, busError(where, "github_error", http.StatusInternalServerError, "failed to create GitHub client")
	}
	return client, nil
}

func (p *Plugin) callGitHub(identity *actionIdentity, run func() error) error {
	return p.useGitHubClient(identity.info, func(_ *GitHubUserInfo, _ *oauth2.Token) error { return run() })
}

// checkActionRepo enforces the plugin's organization lock and private repository setting, which
// the plugin's own UI and webhooks honor too.
func (p *Plugin) checkActionRepo(ctx context.Context, where string, identity *actionIdentity, owner, repo string) *model.AppError {
	if err := p.checkOrg(owner); err != nil {
		return busError(where, "org_not_allowed", http.StatusForbidden, err.Error())
	}
	if repo == "" || p.getConfiguration().EnablePrivateRepo {
		return nil
	}

	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return appErr
	}
	var repository *github.Repository
	if err := p.callGitHub(identity, func() error {
		var err error
		repository, err = getRepository(ctx, owner, repo, client)
		return err
	}); err != nil {
		return githubAppError(where, err)
	}
	if repository.GetPrivate() {
		return busError(where, "private_repos_disabled", http.StatusForbidden, "private repositories are disabled")
	}
	return nil
}

// checkActingUserCanPost also requires the user the caller acts for to be allowed to post where the
// action posts, when the service user runs the action for them.
func (p *Plugin) checkActingUserCanPost(where string, identity *actionIdentity, postID, channelID string) *model.AppError {
	if identity.actingAs != model.ActingAsOriginUser || identity.actingUserID == identity.userID {
		return nil
	}
	if postID != "" {
		post, err := p.client.Post.GetPost(postID)
		if err != nil || post == nil {
			return busError(where, "not_found", http.StatusNotFound, "post not found")
		}
		channelID = post.ChannelId
	}
	if channelID != "" && !p.client.User.HasPermissionToChannel(identity.actingUserID, channelID, model.PermissionCreatePost) {
		return busError(where, "forbidden", http.StatusForbidden, "not authorized to post in this channel")
	}
	return nil
}

func (p *Plugin) getIssueAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionGetIssue
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	number, appErr := positiveInt(where, in, "number")
	if appErr != nil {
		return nil, appErr
	}
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}

	issue, err := p.fetchIssue(ctx, identity.info, owner, repo, int(number))
	if err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{
		"title":           actions.Text(issue.GetTitle()),
		"body":            actions.Textarea(issue.GetBody()),
		"state":           actions.Text(issue.GetState()),
		"state_reason":    actions.Text(issue.GetStateReason()),
		"author_login":    actions.Text(issue.GetUser().GetLogin()),
		"labels":          actions.Textarea(labelNames(issue.Labels)),
		"assignees":       actions.Textarea(userLogins(issue.Assignees)),
		"is_pull_request": actions.Bool(issue.IsPullRequest()),
		"comments":        actions.Int(int64(issue.GetComments())),
		"html_url":        actions.Text(issue.GetHTMLURL()),
		"created_at":      actions.Text(formatTimestamp(issue.GetCreatedAt())),
		"updated_at":      actions.Text(formatTimestamp(issue.GetUpdatedAt())),
	}, nil
}

func (p *Plugin) getPullRequestAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionGetPullRequest
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	number, appErr := positiveInt(where, in, "number")
	if appErr != nil {
		return nil, appErr
	}
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}

	pr, err := p.fetchPullRequest(ctx, identity.info, owner, repo, int(number))
	if err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{
		"title":               actions.Text(pr.GetTitle()),
		"body":                actions.Textarea(pr.GetBody()),
		"state":               actions.Text(pr.GetState()),
		"merged":              actions.Bool(pr.GetMerged()),
		"draft":               actions.Bool(pr.GetDraft()),
		"base_ref":            actions.Text(pr.GetBase().GetRef()),
		"head_ref":            actions.Text(pr.GetHead().GetRef()),
		"head_sha":            actions.Text(pr.GetHead().GetSHA()),
		"author_login":        actions.Text(pr.GetUser().GetLogin()),
		"labels":              actions.Textarea(labelNames(pr.Labels)),
		"requested_reviewers": actions.Textarea(userLogins(pr.RequestedReviewers)),
		"requested_teams":     actions.Textarea(teamSlugs(pr.RequestedTeams)),
		"additions":           actions.Int(int64(pr.GetAdditions())),
		"deletions":           actions.Int(int64(pr.GetDeletions())),
		"changed_files":       actions.Int(int64(pr.GetChangedFiles())),
		"commits":             actions.Int(int64(pr.GetCommits())),
		"mergeable_state":     actions.Text(pr.GetMergeableState()),
		"html_url":            actions.Text(pr.GetHTMLURL()),
		"created_at":          actions.Text(formatTimestamp(pr.GetCreatedAt())),
		"updated_at":          actions.Text(formatTimestamp(pr.GetUpdatedAt())),
	}, nil
}

// numberFromAPIURL returns the trailing issue or pull request number of a GitHub API URL.
func numberFromAPIURL(apiURL string) int64 {
	number, _ := strconv.ParseInt(apiURL[strings.LastIndex(apiURL, "/")+1:], 10, 64)
	return number
}

func (p *Plugin) getCommentAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionGetComment
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	commentID, appErr := positiveInt(where, in, "comment_id")
	if appErr != nil {
		return nil, appErr
	}
	kind := strings.TrimSpace(in.Text("kind"))
	if kind != "" && kind != "issue" && kind != "review" {
		return nil, invalidInput(where, "kind must be issue or review")
	}
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}
	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}

	if kind == "review" {
		var comment *github.PullRequestComment
		if err := p.callGitHub(identity, func() error {
			var err error
			comment, _, err = client.PullRequests.GetComment(ctx, owner, repo, commentID)
			return err
		}); err != nil {
			return nil, githubAppError(where, err)
		}
		return actions.Fields{
			"body":         actions.Textarea(mdCommentRegex.ReplaceAllString(comment.GetBody(), "")),
			"author_login": actions.Text(comment.GetUser().GetLogin()),
			"number":       actions.Int(numberFromAPIURL(comment.GetPullRequestURL())),
			"path":         actions.Text(comment.GetPath()),
			"html_url":     actions.Text(comment.GetHTMLURL()),
			"created_at":   actions.Text(formatTimestamp(comment.GetCreatedAt())),
		}, nil
	}

	var comment *github.IssueComment
	if err := p.callGitHub(identity, func() error {
		var err error
		comment, _, err = client.Issues.GetComment(ctx, owner, repo, commentID)
		return err
	}); err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{
		"body":         actions.Textarea(mdCommentRegex.ReplaceAllString(comment.GetBody(), "")),
		"author_login": actions.Text(comment.GetUser().GetLogin()),
		"number":       actions.Int(numberFromAPIURL(comment.GetIssueURL())),
		"html_url":     actions.Text(comment.GetHTMLURL()),
		"created_at":   actions.Text(formatTimestamp(comment.GetCreatedAt())),
	}, nil
}

func (p *Plugin) getWorkflowRunAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionGetWorkflowRun
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	runID, appErr := positiveInt(where, in, "run_id")
	if appErr != nil {
		return nil, appErr
	}
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}
	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}

	var run *github.WorkflowRun
	if err := p.callGitHub(identity, func() error {
		var err error
		run, _, err = client.Actions.GetWorkflowRunByID(ctx, owner, repo, runID)
		return err
	}); err != nil {
		return nil, githubAppError(where, err)
	}

	var failedJobs []string
	var jobs *github.Jobs
	if err := p.callGitHub(identity, func() error {
		var err error
		jobs, _, err = client.Actions.ListWorkflowJobs(ctx, owner, repo, runID, &github.ListWorkflowJobsOptions{
			Filter:      "latest",
			ListOptions: github.ListOptions{PerPage: 100},
		})
		return err
	}); err != nil {
		p.client.Log.Debug("Failed to list workflow jobs", "owner", owner, "repo", repo, "run_id", runID, "error", err.Error())
	} else {
		for _, job := range jobs.Jobs {
			if job.GetConclusion() == workflowConclusionFailure || job.GetConclusion() == workflowConclusionTimedOut {
				failedJobs = append(failedJobs, job.GetName())
			}
		}
	}

	return actions.Fields{
		"name":          actions.Text(run.GetName()),
		"status":        actions.Text(run.GetStatus()),
		"conclusion":    actions.Text(run.GetConclusion()),
		"head_branch":   actions.Text(run.GetHeadBranch()),
		"head_sha":      actions.Text(run.GetHeadSHA()),
		"run_attempt":   actions.Int(int64(run.GetRunAttempt())),
		"trigger_event": actions.Text(run.GetEvent()),
		"failed_jobs":   actions.Textarea(strings.Join(failedJobs, "\n")),
		"html_url":      actions.Text(run.GetHTMLURL()),
	}, nil
}

// repoFromAPIURL returns the lowercased owner and name of a GitHub API repository URL.
func repoFromAPIURL(apiURL string) (owner, repo string) {
	_, fullName, found := strings.Cut(apiURL, "/repos/")
	if !found {
		return "", ""
	}
	return splitRepoFullName(fullName)
}

func (p *Plugin) searchIssuesAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionSearchIssues
	query := strings.TrimSpace(in.Text("query"))
	if query == "" {
		return nil, invalidInput(where, "query is required")
	}

	privateAllowed := p.getConfiguration().EnablePrivateRepo
	var lines []string
	for _, issue := range p.searchIssuesForUser(ctx, identity.info, query) {
		owner, repo := repoFromAPIURL(issue.GetRepositoryURL())
		if owner == "" || p.checkOrg(owner) != nil || (!privateAllowed && issue.GetRepository().GetPrivate()) {
			continue
		}
		lines = append(lines, owner+"/"+repo+"#"+strconv.Itoa(issue.GetNumber())+" "+issue.GetTitle())
	}
	if ctx.Err() != nil {
		return nil, githubAppError(where, ctx.Err())
	}
	return actions.Fields{
		"results": actions.Textarea(strings.Join(lines, "\n")),
		"count":   actions.Int(int64(len(lines))),
	}, nil
}

func (p *Plugin) getTodoAction(ctx context.Context, identity *actionIdentity, _ actions.Fields) (actions.Fields, error) {
	const where = actionGetTodo
	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}
	text, err := p.GetToDo(ctx, identity.info, client)
	if err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{"text": actions.Textarea(text)}, nil
}

func (p *Plugin) createIssueAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionCreateIssue
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	title := strings.TrimSpace(in.Text("title"))
	if title == "" {
		return nil, invalidInput(where, "title is required")
	}
	if in.Int("milestone") < 0 {
		return nil, invalidInput(where, "milestone must be a positive number")
	}
	postID, channelID := in.Text("post_id"), in.Text("channel_id")
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}
	if appErr = p.checkActingUserCanPost(where, identity, postID, channelID); appErr != nil {
		return nil, appErr
	}

	issue, apiErr := p.createIssueAs(ctx, identity.userID, identity.info, &createIssueRequest{
		Title:     title,
		Body:      in.Textarea("body"),
		Repo:      owner + "/" + repo,
		PostID:    postID,
		ChannelID: channelID,
		Labels:    parseListInput(in.Text("labels")),
		Assignees: parseListInput(in.Text("assignees")),
		Milestone: int(in.Int("milestone")),
	})
	if apiErr != nil {
		return nil, apiErrorToAppError(where, apiErr)
	}
	// GitHub assigns the number, so the marker can only follow the response; a fast webhook may
	// arrive first.
	p.markAutomation(owner, repo, numberOrigin(issue.GetNumber()), eventIssueOpened)

	return actions.Fields{
		"number":   actions.Int(int64(issue.GetNumber())),
		"html_url": actions.Text(issue.GetHTMLURL()),
	}, nil
}

func (p *Plugin) createIssueCommentAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionCreateIssueComment
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	number, appErr := positiveInt(where, in, "number")
	if appErr != nil {
		return nil, appErr
	}
	body := in.Textarea("body")
	if strings.TrimSpace(body) == "" {
		return nil, invalidInput(where, "body is required")
	}
	postID := in.Text("post_id")
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}
	if appErr = p.checkActingUserCanPost(where, identity, postID, ""); appErr != nil {
		return nil, appErr
	}

	comment, apiErr := p.createIssueCommentAs(ctx, identity.userID, identity.info, &createIssueCommentRequest{
		PostID:  postID,
		Owner:   owner,
		Repo:    repo,
		Number:  int(number),
		Comment: body,
	})
	if apiErr != nil {
		return nil, apiErrorToAppError(where, apiErr)
	}
	p.markAutomation(owner, repo, commentOrigin(comment.GetID()), eventIssueCommentCreated)

	return actions.Fields{
		"comment_id": actions.Int(comment.GetID()),
		"html_url":   actions.Text(comment.GetHTMLURL()),
	}, nil
}

func (p *Plugin) addLabelsAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionAddLabels
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	number, appErr := positiveInt(where, in, "number")
	if appErr != nil {
		return nil, appErr
	}
	labels := parseListInput(in.Text("labels"))
	if len(labels) == 0 {
		return nil, invalidInput(where, "labels is required")
	}
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}
	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}

	for _, label := range labels {
		p.markAutomation(owner, repo, labelOrigin(int(number), label), eventIssueLabeled, eventPullRequestLabeled)
	}
	var result []*github.Label
	if err := p.callGitHub(identity, func() error {
		var err error
		result, _, err = client.Issues.AddLabelsToIssue(ctx, owner, repo, int(number), labels)
		return err
	}); err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{"labels": actions.Textarea(labelNames(result))}, nil
}

func (p *Plugin) removeLabelAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionRemoveLabel
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	number, appErr := positiveInt(where, in, "number")
	if appErr != nil {
		return nil, appErr
	}
	label := strings.TrimSpace(in.Text("label"))
	if label == "" {
		return nil, invalidInput(where, "label is required")
	}
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}
	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}

	if err := p.callGitHub(identity, func() error {
		_, err := client.Issues.RemoveLabelForIssue(ctx, owner, repo, int(number), label)
		return err
	}); err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{"removed": actions.Bool(true)}, nil
}

func (p *Plugin) setIssueStateAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionSetIssueState
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	number, appErr := positiveInt(where, in, "number")
	if appErr != nil {
		return nil, appErr
	}
	state := strings.TrimSpace(in.Text("state"))
	reason := strings.TrimSpace(in.Text("state_reason"))
	var eventNames []string
	switch state {
	case "closed":
		if reason != "" && reason != "completed" && reason != "not_planned" {
			return nil, invalidInput(where, "state_reason must be completed or not_planned when closing")
		}
		eventNames = []string{eventIssueClosed, eventPullRequestClosed}
	case "open":
		if reason != "" && reason != "reopened" {
			return nil, invalidInput(where, "state_reason must be reopened when reopening")
		}
		eventNames = []string{eventIssueReopened, eventPullRequestReopened}
	default:
		return nil, invalidInput(where, "state must be open or closed")
	}
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}
	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}

	request := &github.IssueRequest{State: &state}
	if reason != "" {
		request.StateReason = &reason
	}
	p.markAutomation(owner, repo, numberOrigin(int(number)), eventNames...)
	var issue *github.Issue
	if err := p.callGitHub(identity, func() error {
		var err error
		issue, _, err = client.Issues.Edit(ctx, owner, repo, int(number), request)
		return err
	}); err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{
		"state":        actions.Text(issue.GetState()),
		"state_reason": actions.Text(issue.GetStateReason()),
	}, nil
}

func (p *Plugin) requestReviewersAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionRequestReviewers
	owner, repo, appErr := actionRepoInputs(where, in, false)
	if appErr != nil {
		return nil, appErr
	}
	number, appErr := positiveInt(where, in, "number")
	if appErr != nil {
		return nil, appErr
	}
	reviewers := parseListInput(in.Text("reviewers"))
	teams := parseListInput(in.Text("team_reviewers"))
	if len(reviewers) == 0 && len(teams) == 0 {
		return nil, invalidInput(where, "reviewers or team_reviewers is required")
	}
	if appErr = p.checkActionRepo(ctx, where, identity, owner, repo); appErr != nil {
		return nil, appErr
	}
	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}

	for _, login := range reviewers {
		p.markAutomation(owner, repo, reviewerOrigin(int(number), login), eventPullRequestReviewRequested)
	}
	for _, slug := range teams {
		p.markAutomation(owner, repo, teamReviewerOrigin(int(number), slug), eventPullRequestReviewRequested)
	}
	var pr *github.PullRequest
	if err := p.callGitHub(identity, func() error {
		var err error
		pr, _, err = client.PullRequests.RequestReviewers(ctx, owner, repo, int(number), github.ReviewersRequest{
			Reviewers:     reviewers,
			TeamReviewers: teams,
		})
		return err
	}); err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{
		"requested_reviewers": actions.Textarea(userLogins(pr.RequestedReviewers)),
		"requested_teams":     actions.Textarea(teamSlugs(pr.RequestedTeams)),
	}, nil
}

func (p *Plugin) actionWebhookSetup(ctx context.Context, where string, identity *actionIdentity) (*webhookSetup, *model.AppError) {
	client, appErr := p.actionGitHubClient(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}
	hookURL, err := buildPluginURL(p.client, "webhook")
	if err != nil {
		return nil, busError(where, "site_url_missing", http.StatusInternalServerError, err.Error())
	}
	return &webhookSetup{
		ctx:     ctx,
		client:  client,
		call:    func(run func() error) error { return p.callGitHub(identity, run) },
		hookURL: hookURL,
		secret:  p.getConfiguration().WebhookSecret,
	}, nil
}

func (p *Plugin) getWebhookStatusAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionGetWebhookStatus
	owner, repo, appErr := actionRepoInputs(where, in, true)
	if appErr != nil {
		return nil, appErr
	}
	if err := p.checkOrg(owner); err != nil {
		return nil, busError(where, "org_not_allowed", http.StatusForbidden, err.Error())
	}
	setup, appErr := p.actionWebhookSetup(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}

	st, err := setup.status(owner, repo)
	if err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{
		"configured":     actions.Bool(st.Hook != nil),
		"hook_id":        actions.Int(st.Hook.GetID()),
		"active":         actions.Bool(st.Hook.GetActive()),
		"level":          actions.Text(st.Level),
		"missing_events": actions.Textarea(strings.Join(st.MissingEvents, "\n")),
		"verified":       actions.Bool(st.Verified),
	}, nil
}

func (p *Plugin) ensureWebhookAction(ctx context.Context, identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionEnsureWebhook
	owner, repo, appErr := actionRepoInputs(where, in, true)
	if appErr != nil {
		return nil, appErr
	}
	if err := p.checkOrg(owner); err != nil {
		return nil, busError(where, "org_not_allowed", http.StatusForbidden, err.Error())
	}
	isAdmin, err := p.isAuthorizedSysAdmin(identity.userID)
	if err != nil {
		return nil, busError(where, "user_lookup_failed", http.StatusInternalServerError, err.Error())
	}
	if !isAdmin {
		return nil, busError(where, "sysadmin_required", http.StatusForbidden, "only system admins can set up webhooks")
	}
	setup, appErr := p.actionWebhookSetup(ctx, where, identity)
	if appErr != nil {
		return nil, appErr
	}

	result, err := setup.ensure(owner, repo, false)
	if err != nil {
		return nil, githubAppError(where, err)
	}
	return actions.Fields{
		"hook_id":        actions.Int(result.Hook.GetID()),
		"created":        actions.Bool(result.Created),
		"updated":        actions.Bool(result.Updated),
		"level":          actions.Text(result.Level),
		"missing_events": actions.Textarea(strings.Join(result.MissingEvents, "\n")),
	}, nil
}
