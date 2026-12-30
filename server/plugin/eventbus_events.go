// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"maps"
	"strings"

	"github.com/google/go-github/v54/github"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi/events"
)

const (
	busGroupPullRequests = "pull_requests"
	busGroupIssues       = "issues"
	busGroupRepository   = "repository"
	busGroupWorkflows    = "workflows"
	busGroupDiscussions  = "discussions"
	busGroupAccounts     = "accounts"
	busGroupSetup        = "setup"

	eventPullRequestOpened          = "pull_request_opened"
	eventPullRequestClosed          = "pull_request_closed"
	eventPullRequestReopened        = "pull_request_reopened"
	eventPullRequestReadyForReview  = "pull_request_ready_for_review"
	eventPullRequestReviewRequested = "pull_request_review_requested"
	eventPullRequestLabeled         = "pull_request_labeled"
	eventPullRequestReviewSubmitted = "pull_request_review_submitted"
	eventPullRequestReviewComment   = "pull_request_review_comment_created"
	eventIssueOpened                = "issue_opened"
	eventIssueClosed                = "issue_closed"
	eventIssueReopened              = "issue_reopened"
	eventIssueAssigned              = "issue_assigned"
	eventIssueLabeled               = "issue_labeled"
	eventIssueCommentCreated        = "issue_comment_created"
	eventPush                       = "push"
	eventRefCreated                 = "ref_created"
	eventRefDeleted                 = "ref_deleted"
	eventReleasePublished           = "release_published"
	eventWorkflowRunCompleted       = "workflow_run_completed"
	eventDiscussionCreated          = "discussion_created"
	eventDiscussionCommentCreated   = "discussion_comment_created"
	eventAccountConnected           = "account_connected"
	eventAccountDisconnected        = "account_disconnected"
)

var eventBusGroups = []model.EventGroup{
	{Name: busGroupPullRequests, Label: "Pull requests"},
	{Name: busGroupIssues, Label: "Issues"},
	{Name: busGroupRepository, Label: "Repository"},
	{Name: busGroupWorkflows, Label: "Workflows"},
	{Name: busGroupDiscussions, Label: "Discussions"},
	{Name: busGroupAccounts, Label: "Accounts"},
	{Name: busGroupSetup, Label: "Setup"},
}

func textField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeText, Description: description}
}

func textareaField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeTextarea, Description: description}
}

func intField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeInt, Description: description}
}

func boolField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeBool, Description: description}
}

func idField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeText, Format: model.EventFieldFormatID, Description: description}
}

var (
	fieldNumber      = intField("number", "Number", "Issue, pull request or discussion number.")
	fieldAuthorLogin = textField("author_login", "Author", "GitHub login of the issue or pull request author.")
	fieldCommentID   = intField("comment_id", "Comment ID", "GitHub comment ID; fetch it with get_comment.")
	fieldRef         = textField("ref", "Ref", "Git ref name. Case-sensitive.")
)

// webhookFields are added to every event that comes from a GitHub webhook.
var webhookFields = []model.EventField{
	textField("owner", "Owner", "Repository owner login, lowercased."),
	textField("repo", "Repository", "Repository name, lowercased."),
	textField("sender_login", "Sender", "GitHub login of the account that triggered the event."),
	idField("sender_user_id", "Sender (Mattermost)", "Mattermost user connected to the sender's GitHub account, when known."),
	boolField("sender_is_bot", "Sender is a bot", "True when the sender is a GitHub bot account."),
	boolField("from_automation", "From automation", "True when a GitHub plugin action made this change in the last few minutes."),
	textField("delivery_id", "Delivery ID", "GitHub webhook delivery ID, for deduplication."),
}

// issueFields describe the issue on every issue event. Event text is capped at 128 characters, so
// automations that need the full body fetch it with get_issue.
var issueFields = []model.EventField{
	fieldNumber,
	fieldAuthorLogin,
	idField("author_user_id", "Author (Mattermost)", "Mattermost user connected to the author's GitHub account, when known."),
	textField("title", "Title", "Issue title, shortened with … past 128 characters."),
	textField("body", "Description", "Start of the issue description, shortened with … past 128 characters. Use get_issue for the full text."),
	textField("html_url", "URL", "Link to the issue on GitHub; omitted when longer than 128 characters."),
	textField("labels", "Labels", "Label names, one per line; omitted when longer than 128 characters."),
	textField("assignees", "Assignees", "GitHub logins of the assignees, one per line; omitted when longer than 128 characters."),
	textField("milestone", "Milestone", "Milestone title, when the issue has one."),
}

func withIssueFields(extra ...model.EventField) []model.EventField {
	return append(append([]model.EventField{}, issueFields...), extra...)
}

var pullRequestFields = []model.EventField{
	fieldNumber,
	fieldAuthorLogin,
	textField("base_ref", "Base branch", "Branch the pull request merges into."),
	textField("head_ref", "Head branch", "Branch the pull request merges from."),
	boolField("draft", "Draft", "True when the pull request is a draft."),
}

type busEventDef struct {
	Name        string
	Group       string
	Label       string
	Description string
	Version     int
	// Webhook events carry webhookFields and may reveal private repositories.
	Webhook bool
	Fields  []model.EventField
}

func (d busEventDef) descriptor(privateReposEnabled bool, trusted []string) model.EventDescriptor {
	fields := append([]model.EventField{}, d.Fields...)
	if d.Webhook {
		fields = append(fields, webhookFields...)
	}
	descriptor := model.EventDescriptor{
		Name:        d.Name,
		Group:       d.Group,
		Label:       d.Label,
		Description: d.Description,
		Version:     d.Version,
		Fields:      fields,
		Visibility:  model.EventVisibilityAny,
	}
	if d.Webhook && privateReposEnabled {
		descriptor.Visibility = model.EventVisibilityAllowlist
		descriptor.AllowedSubscribers = trusted
	}
	return descriptor
}

var busEvents = []busEventDef{
	{Name: eventPullRequestOpened, Group: busGroupPullRequests, Label: "Pull request opened", Version: 1, Webhook: true, Fields: pullRequestFields},
	{
		Name: eventPullRequestClosed, Group: busGroupPullRequests, Label: "Pull request closed", Version: 1, Webhook: true,
		Fields: append(append([]model.EventField{}, pullRequestFields...), boolField("merged", "Merged", "True when the pull request was merged.")),
	},
	{Name: eventPullRequestReopened, Group: busGroupPullRequests, Label: "Pull request reopened", Version: 1, Webhook: true, Fields: pullRequestFields},
	{Name: eventPullRequestReadyForReview, Group: busGroupPullRequests, Label: "Pull request ready for review", Version: 1, Webhook: true, Fields: pullRequestFields},
	{
		Name: eventPullRequestReviewRequested, Group: busGroupPullRequests, Label: "Pull request review requested", Version: 1, Webhook: true,
		Fields: append(append([]model.EventField{}, pullRequestFields...),
			textField("reviewer_login", "Reviewer", "GitHub login of the requested reviewer, unless a team was requested."),
			idField("reviewer_user_id", "Reviewer (Mattermost)", "Mattermost user connected to the reviewer's GitHub account, when known."),
			textField("team_slug", "Team", "Slug of the requested team, when a team was requested."),
		),
	},
	{
		Name: eventPullRequestLabeled, Group: busGroupPullRequests, Label: "Pull request labeled", Version: 1, Webhook: true,
		Fields: append(append([]model.EventField{}, pullRequestFields...), textField("label", "Label", "Name of the added label.")),
	},
	{
		Name: eventPullRequestReviewSubmitted, Group: busGroupPullRequests, Label: "Pull request review submitted", Version: 1, Webhook: true,
		Fields: []model.EventField{
			fieldNumber,
			fieldAuthorLogin,
			intField("review_id", "Review ID", "GitHub review ID."),
			textField("state", "State", "approved, changes_requested or commented."),
		},
	},
	{
		Name: eventPullRequestReviewComment, Group: busGroupPullRequests, Label: "Pull request review comment created", Version: 1, Webhook: true,
		Fields: []model.EventField{
			fieldNumber,
			fieldCommentID,
			intField("in_reply_to_id", "In reply to", "ID of the review comment this replies to, or 0."),
		},
	},
	{Name: eventIssueOpened, Group: busGroupIssues, Label: "Issue opened", Version: 1, Webhook: true, Fields: withIssueFields()},
	{
		Name: eventIssueClosed, Group: busGroupIssues, Label: "Issue closed", Version: 1, Webhook: true,
		Fields: withIssueFields(textField("state_reason", "Reason", "completed or not_planned.")),
	},
	{Name: eventIssueReopened, Group: busGroupIssues, Label: "Issue reopened", Version: 1, Webhook: true, Fields: withIssueFields()},
	{
		Name: eventIssueAssigned, Group: busGroupIssues, Label: "Issue assigned", Version: 1, Webhook: true,
		Fields: withIssueFields(
			textField("assignee_login", "Assignee", "GitHub login of the added assignee."),
			idField("assignee_user_id", "Assignee (Mattermost)", "Mattermost user connected to the assignee's GitHub account, when known."),
		),
	},
	{
		Name: eventIssueLabeled, Group: busGroupIssues, Label: "Issue labeled", Version: 1, Webhook: true,
		Fields: withIssueFields(textField("label", "Label", "Name of the added label.")),
	},
	{
		Name: eventIssueCommentCreated, Group: busGroupIssues, Label: "Issue or pull request comment created", Version: 1, Webhook: true,
		Fields: []model.EventField{fieldNumber, fieldCommentID, boolField("is_pull_request", "On a pull request", "True when the comment is on a pull request.")},
	},
	{
		Name: eventPush, Group: busGroupRepository, Label: "Push", Version: 1, Webhook: true,
		Fields: []model.EventField{
			fieldRef,
			textField("before", "Before", "Commit SHA the ref pointed to before the push."),
			textField("after", "After", "Commit SHA the ref points to after the push."),
			intField("commit_count", "Commits", "Number of commits pushed."),
			boolField("forced", "Forced", "True for a force push."),
			boolField("created", "Created", "True when the push created the ref."),
			boolField("deleted", "Deleted", "True when the push deleted the ref."),
		},
	},
	{
		Name: eventRefCreated, Group: busGroupRepository, Label: "Branch or tag created", Version: 1, Webhook: true,
		Fields: []model.EventField{textField("ref_type", "Ref type", "branch or tag."), fieldRef},
	},
	{
		Name: eventRefDeleted, Group: busGroupRepository, Label: "Branch or tag deleted", Version: 1, Webhook: true,
		Fields: []model.EventField{textField("ref_type", "Ref type", "branch or tag."), fieldRef},
	},
	{
		Name: eventReleasePublished, Group: busGroupRepository, Label: "Release published", Version: 1, Webhook: true,
		Fields: []model.EventField{
			intField("release_id", "Release ID", "GitHub release ID."),
			textField("tag", "Tag", "Tag name of the release."),
			boolField("prerelease", "Prerelease", "True for a prerelease."),
		},
	},
	{
		Name: eventWorkflowRunCompleted, Group: busGroupWorkflows, Label: "Workflow run completed", Version: 1, Webhook: true,
		Fields: []model.EventField{
			intField("run_id", "Run ID", "Workflow run ID; fetch it with get_workflow_run."),
			intField("workflow_id", "Workflow ID", "Workflow ID."),
			textField("conclusion", "Conclusion", "success, failure, cancelled, timed_out, skipped and so on."),
			textField("head_branch", "Branch", "Branch the run ran on."),
			textField("head_sha", "Commit", "Commit SHA the run ran on."),
			intField("run_attempt", "Attempt", "Attempt number of the run."),
			textField("trigger_event", "Trigger", "GitHub event that started the run, such as push or pull_request."),
		},
	},
	{Name: eventDiscussionCreated, Group: busGroupDiscussions, Label: "Discussion created", Version: 1, Webhook: true, Fields: []model.EventField{fieldNumber}},
	{
		Name: eventDiscussionCommentCreated, Group: busGroupDiscussions, Label: "Discussion comment created", Version: 1, Webhook: true,
		Fields: []model.EventField{fieldNumber, fieldCommentID},
	},
	{
		Name: eventAccountConnected, Group: busGroupAccounts, Label: "GitHub account connected", Version: 1,
		Fields: []model.EventField{
			idField("user_id", "User", "Mattermost user who connected a GitHub account."),
			textField("github_login", "GitHub login", "Login of the connected GitHub account."),
		},
	},
	{
		Name: eventAccountDisconnected, Group: busGroupAccounts, Label: "GitHub account disconnected", Version: 1,
		Fields: []model.EventField{
			idField("user_id", "User", "Mattermost user whose GitHub account was disconnected."),
			textField("github_login", "GitHub login", "Login of the disconnected GitHub account, when known."),
		},
	},
}

// mappedEvent is a webhook translated into a bus event, before the plugin adds the shared fields.
type mappedEvent struct {
	name   string
	owner  string
	repo   string
	sender *github.User
	// originID identifies the changed object for the automation marker; empty when no action can
	// cause the event.
	originID string
	fields   events.Fields
	// userFields maps payload keys to the GitHub logins whose Mattermost user they hold.
	userFields map[string]string
}

func splitRepoFullName(fullName string) (owner, repo string) {
	owner, repo, _ = strings.Cut(strings.ToLower(fullName), "/")
	return owner, repo
}

func newMappedEvent(name, fullName string, sender *github.User, fields events.Fields) *mappedEvent {
	owner, repo := splitRepoFullName(fullName)
	return &mappedEvent{name: name, owner: owner, repo: repo, sender: sender, fields: fields}
}

// mapWebhookEvent translates a parsed GitHub webhook into a bus event, or returns nil when the
// webhook has no bus event.
func mapWebhookEvent(event any) *mappedEvent {
	switch e := event.(type) {
	case *github.PullRequestEvent:
		return mapPullRequestEvent(e)
	case *github.IssuesEvent:
		return mapIssuesEvent(e)
	case *github.IssueCommentEvent:
		if e.GetAction() != actionCreated {
			return nil
		}
		m := newMappedEvent(eventIssueCommentCreated, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"number":          events.Int(int64(e.GetIssue().GetNumber())),
			"comment_id":      events.Int(e.GetComment().GetID()),
			"is_pull_request": events.Bool(e.GetIssue().IsPullRequest()),
		})
		m.originID = commentOrigin(e.GetComment().GetID())
		return m
	case *github.PullRequestReviewEvent:
		if e.GetAction() != actionSubmitted {
			return nil
		}
		return newMappedEvent(eventPullRequestReviewSubmitted, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"number":       events.Int(int64(e.GetPullRequest().GetNumber())),
			"author_login": events.Text(e.GetPullRequest().GetUser().GetLogin()),
			"review_id":    events.Int(e.GetReview().GetID()),
			"state":        events.Text(strings.ToLower(e.GetReview().GetState())),
		})
	case *github.PullRequestReviewCommentEvent:
		if e.GetAction() != actionCreated {
			return nil
		}
		return newMappedEvent(eventPullRequestReviewComment, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"number":         events.Int(int64(e.GetPullRequest().GetNumber())),
			"comment_id":     events.Int(e.GetComment().GetID()),
			"in_reply_to_id": events.Int(e.GetComment().GetInReplyTo()),
		})
	case *github.PushEvent:
		commitCount := e.GetSize()
		if commitCount == 0 {
			commitCount = len(e.Commits)
		}
		return newMappedEvent(eventPush, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"ref":          events.Text(e.GetRef()),
			"before":       events.Text(e.GetBefore()),
			"after":        events.Text(e.GetAfter()),
			"commit_count": events.Int(int64(commitCount)),
			"forced":       events.Bool(e.GetForced()),
			"created":      events.Bool(e.GetCreated()),
			"deleted":      events.Bool(e.GetDeleted()),
		})
	case *github.CreateEvent:
		return newMappedEvent(eventRefCreated, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"ref_type": events.Text(e.GetRefType()),
			"ref":      events.Text(e.GetRef()),
		})
	case *github.DeleteEvent:
		return newMappedEvent(eventRefDeleted, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"ref_type": events.Text(e.GetRefType()),
			"ref":      events.Text(e.GetRef()),
		})
	case *github.ReleaseEvent:
		if e.GetAction() != "published" {
			return nil
		}
		return newMappedEvent(eventReleasePublished, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"release_id": events.Int(e.GetRelease().GetID()),
			"tag":        events.Text(e.GetRelease().GetTagName()),
			"prerelease": events.Bool(e.GetRelease().GetPrerelease()),
		})
	case *github.WorkflowRunEvent:
		if e.GetAction() != actionCompleted {
			return nil
		}
		run := e.GetWorkflowRun()
		return newMappedEvent(eventWorkflowRunCompleted, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"run_id":        events.Int(run.GetID()),
			"workflow_id":   events.Int(run.GetWorkflowID()),
			"conclusion":    events.Text(run.GetConclusion()),
			"head_branch":   events.Text(run.GetHeadBranch()),
			"head_sha":      events.Text(run.GetHeadSHA()),
			"run_attempt":   events.Int(int64(run.GetRunAttempt())),
			"trigger_event": events.Text(run.GetEvent()),
		})
	case *github.DiscussionEvent:
		if e.GetAction() != actionCreated {
			return nil
		}
		return newMappedEvent(eventDiscussionCreated, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"number": events.Int(int64(e.GetDiscussion().GetNumber())),
		})
	case *github.DiscussionCommentEvent:
		if e.GetAction() != actionCreated {
			return nil
		}
		return newMappedEvent(eventDiscussionCommentCreated, e.GetRepo().GetFullName(), e.GetSender(), events.Fields{
			"number":     events.Int(int64(e.GetDiscussion().GetNumber())),
			"comment_id": events.Int(e.GetComment().GetID()),
		})
	}
	return nil
}

func mapPullRequestEvent(e *github.PullRequestEvent) *mappedEvent {
	pr := e.GetPullRequest()
	number := pr.GetNumber()
	fields := events.Fields{
		"number":       events.Int(int64(number)),
		"author_login": events.Text(pr.GetUser().GetLogin()),
		"base_ref":     events.Text(pr.GetBase().GetRef()),
		"head_ref":     events.Text(pr.GetHead().GetRef()),
		"draft":        events.Bool(pr.GetDraft()),
	}
	m := newMappedEvent("", e.GetRepo().GetFullName(), e.GetSender(), fields)
	m.originID = numberOrigin(number)

	switch e.GetAction() {
	case actionOpened:
		m.name = eventPullRequestOpened
	case actionClosed:
		m.name = eventPullRequestClosed
		fields["merged"] = events.Bool(pr.GetMerged())
	case actionReopened:
		m.name = eventPullRequestReopened
	case actionMarkedReadyForReview:
		m.name = eventPullRequestReadyForReview
	case "review_requested":
		m.name = eventPullRequestReviewRequested
		switch {
		case e.GetRequestedReviewer() != nil:
			login := e.GetRequestedReviewer().GetLogin()
			fields["reviewer_login"] = events.Text(login)
			m.userFields = map[string]string{"reviewer_user_id": login}
			m.originID = reviewerOrigin(number, login)
		case e.GetRequestedTeam() != nil:
			slug := e.GetRequestedTeam().GetSlug()
			fields["team_slug"] = events.Text(slug)
			m.originID = teamReviewerOrigin(number, slug)
		}
	case actionLabeled:
		m.name = eventPullRequestLabeled
		label := e.GetLabel().GetName()
		fields["label"] = events.Text(label)
		m.originID = labelOrigin(number, label)
	default:
		return nil
	}
	return m
}

func mapIssuesEvent(e *github.IssuesEvent) *mappedEvent {
	issue := e.GetIssue()
	if issue == nil {
		return nil
	}
	number := issue.GetNumber()
	authorLogin := issue.GetUser().GetLogin()
	fields := events.Fields{
		"number":       events.Int(int64(number)),
		"author_login": events.Text(authorLogin),
		"title":        events.Text(truncateMessageAtRunes(issue.GetTitle(), model.EventTextMaxRunes, "…")),
		"body":         events.Text(truncateMessageAtRunes(strings.TrimSpace(issue.GetBody()), model.EventTextMaxRunes, "…")),
		"html_url":     events.Text(issue.GetHTMLURL()),
		"labels":       events.Text(labelNames(issue.Labels)),
		"assignees":    events.Text(userLogins(issue.Assignees)),
	}
	if milestone := issue.GetMilestone().GetTitle(); milestone != "" {
		fields["milestone"] = events.Text(milestone)
	}
	m := newMappedEvent("", e.GetRepo().GetFullName(), e.GetSender(), fields)
	m.originID = numberOrigin(number)
	m.userFields = map[string]string{"author_user_id": authorLogin}

	switch e.GetAction() {
	case actionOpened:
		m.name = eventIssueOpened
	case actionClosed:
		m.name = eventIssueClosed
		fields["state_reason"] = events.Text(issue.GetStateReason())
	case actionReopened:
		m.name = eventIssueReopened
	case actionAssigned:
		m.name = eventIssueAssigned
		login := e.GetAssignee().GetLogin()
		fields["assignee_login"] = events.Text(login)
		m.userFields["assignee_user_id"] = login
		m.originID = assigneeOrigin(number, login)
	case actionLabeled:
		m.name = eventIssueLabeled
		label := e.GetLabel().GetName()
		fields["label"] = events.Text(label)
		m.originID = labelOrigin(number, label)
	default:
		return nil
	}
	return m
}

// emitWebhookEvent emits the bus event for a webhook that passed the plugin's own checks. It must
// stay cheap when the bus isn't registered: nothing is mapped or looked up then.
func (p *Plugin) emitWebhookEvent(event any, deliveryID string) {
	if !p.eventBusReady() {
		return
	}
	m := mapWebhookEvent(event)
	if m == nil || m.owner == "" || m.repo == "" {
		return
	}
	if p.checkOrg(m.owner) != nil {
		return
	}

	payload := m.fields
	senderLogin := m.sender.GetLogin()
	payload["owner"] = events.Text(m.owner)
	payload["repo"] = events.Text(m.repo)
	payload["sender_login"] = events.Text(senderLogin)
	payload["sender_is_bot"] = events.Bool(m.sender.GetType() == "Bot")
	payload["from_automation"] = events.Bool(m.originID != "" && p.isAutomationEcho(m.name, m.owner, m.repo, m.originID))
	if deliveryID != "" {
		payload["delivery_id"] = events.Text(deliveryID)
	}

	userFields := map[string]string{"sender_user_id": senderLogin}
	maps.Copy(userFields, m.userFields)
	for key, login := range userFields {
		if login == "" {
			continue
		}
		if userID := p.getGitHubToUserIDMapping(login); model.IsValidId(userID) {
			payload[key] = events.Text(userID)
		}
	}

	p.emitRootEvent(m.name, payload, "")
}

// emitAccountEvent emits account_connected or account_disconnected for a change made in Mattermost.
func (p *Plugin) emitAccountEvent(name, userID, githubLogin string) {
	if !model.IsValidId(userID) || !p.eventBusReady() {
		return
	}
	payload := events.Fields{"user_id": events.Text(userID)}
	if githubLogin != "" {
		payload["github_login"] = events.Text(githubLogin)
	}
	p.emitRootEvent(name, payload, userID)
}
