// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/go-github/v54/github"
)

const (
	webhookLevelRepository   = "repository"
	webhookLevelOrganization = "organization"
)

// pluginWebhookEvents are the GitHub events the plugin's webhook must deliver.
var pluginWebhookEvents = []string{"create", "delete", "issue_comment", "issues", "pull_request", "pull_request_review", "pull_request_review_comment", "push", "star", "workflow_job", "workflow_run", "discussion", "discussion_comment", "release"}

// errWebhookUnverifiable is returned instead of creating a webhook when an organization webhook
// might already deliver the same events.
var errWebhookUnverifiable = errors.New("cannot verify the organization's webhooks, so a repository webhook could duplicate deliveries")

// webhookStatus describes the plugin's webhook for a repository or organization.
type webhookStatus struct {
	Hook  *github.Hook
	Level string
	// Verified is false when the organization's webhooks could not be listed for a repository,
	// so an organization webhook may exist without the plugin seeing it.
	Verified      bool
	MissingEvents []string
}

type webhookEnsureResult struct {
	Hook          *github.Hook
	Level         string
	Created       bool
	Updated       bool
	MissingEvents []string
}

// webhookSetup reads and repairs the plugin's webhooks with one user's GitHub client. It backs
// the webhook setup wizard and the event bus webhook actions.
type webhookSetup struct {
	ctx    context.Context
	client *github.Client
	// call runs one GitHub request, handling authentication failures.
	call    func(run func() error) error
	hookURL string
	secret  string
}

func normalizeHookURL(u string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(u), "/"))
}

func (w *webhookSetup) isPluginHook(hook *github.Hook) bool {
	hookURL, _ := hook.Config["url"].(string)
	return hookURL != "" && normalizeHookURL(hookURL) == normalizeHookURL(w.hookURL)
}

// collectHooks pages through a hook listing.
func collectHooks(call func(run func() error) error, list func(opt *github.ListOptions) ([]*github.Hook, *github.Response, error)) ([]*github.Hook, error) {
	var all []*github.Hook
	opt := &github.ListOptions{PerPage: PerPageValue}
	for {
		var hooks []*github.Hook
		var resp *github.Response
		if err := call(func() error {
			var err error
			hooks, resp, err = list(opt)
			return err
		}); err != nil {
			return nil, err
		}
		all = append(all, hooks...)
		if resp == nil || resp.NextPage == 0 {
			return all, nil
		}
		opt.Page = resp.NextPage
	}
}

func (w *webhookSetup) findHook(owner, repo string) (*github.Hook, error) {
	hooks, err := collectHooks(w.call, func(opt *github.ListOptions) ([]*github.Hook, *github.Response, error) {
		if repo == "" {
			return w.client.Organizations.ListHooks(w.ctx, owner, opt)
		}
		return w.client.Repositories.ListHooks(w.ctx, owner, repo, opt)
	})
	if err != nil {
		return nil, err
	}
	for _, hook := range hooks {
		if w.isPluginHook(hook) {
			return hook, nil
		}
	}
	return nil, nil
}

func (w *webhookSetup) isOrganization(owner string) (bool, error) {
	var resp *github.Response
	err := w.call(func() error {
		var err error
		_, resp, err = w.client.Organizations.Get(w.ctx, owner)
		return err
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func missingWebhookEvents(hook *github.Hook) []string {
	if hook == nil {
		return append([]string{}, pluginWebhookEvents...)
	}
	if slices.Contains(hook.Events, "*") {
		return nil
	}
	var missing []string
	for _, event := range pluginWebhookEvents {
		if !slices.Contains(hook.Events, event) {
			missing = append(missing, event)
		}
	}
	return missing
}

// status finds the plugin's webhook. For a repository, a repository webhook is preferred, then an
// organization webhook. An error listing the repository's own webhooks is returned.
func (w *webhookSetup) status(owner, repo string) (*webhookStatus, error) {
	if repo != "" {
		hook, err := w.findHook(owner, repo)
		if err != nil {
			return nil, err
		}
		if hook != nil {
			return &webhookStatus{Hook: hook, Level: webhookLevelRepository, Verified: true, MissingEvents: missingWebhookEvents(hook)}, nil
		}
	}

	isOrg, err := w.isOrganization(owner)
	if err != nil {
		return nil, err
	}
	if !isOrg {
		if repo == "" {
			return nil, newWebhookSetupError(http.StatusBadRequest, owner+" is not an organization")
		}
		return &webhookStatus{Level: webhookLevelRepository, Verified: true, MissingEvents: missingWebhookEvents(nil)}, nil
	}

	hook, err := w.findHook(owner, "")
	if err != nil {
		if repo == "" {
			return nil, err
		}
		return &webhookStatus{Level: webhookLevelRepository, MissingEvents: missingWebhookEvents(nil)}, nil
	}
	if hook != nil {
		return &webhookStatus{Hook: hook, Level: webhookLevelOrganization, Verified: true, MissingEvents: missingWebhookEvents(hook)}, nil
	}

	level := webhookLevelOrganization
	if repo != "" {
		level = webhookLevelRepository
	}
	return &webhookStatus{Level: level, Verified: true, MissingEvents: missingWebhookEvents(nil)}, nil
}

// ensure makes sure the plugin's webhook exists, is active and delivers every event the plugin
// handles. An existing webhook is repaired instead of adding another one. allowUnverified permits
// creating a repository webhook when the organization's webhooks can't be listed.
func (w *webhookSetup) ensure(owner, repo string, allowUnverified bool) (*webhookEnsureResult, error) {
	st, err := w.status(owner, repo)
	if err != nil {
		return nil, err
	}

	if st.Hook != nil {
		result := &webhookEnsureResult{Hook: st.Hook, Level: st.Level}
		if len(st.MissingEvents) == 0 && st.Hook.GetActive() {
			return result, nil
		}
		edit := &github.Hook{
			Events: append(slices.Clone(st.Hook.Events), st.MissingEvents...),
			Active: github.Bool(true),
		}
		var updated *github.Hook
		if err := w.call(func() error {
			var err error
			if st.Level == webhookLevelOrganization {
				updated, _, err = w.client.Organizations.EditHook(w.ctx, owner, st.Hook.GetID(), edit)
			} else {
				updated, _, err = w.client.Repositories.EditHook(w.ctx, owner, repo, st.Hook.GetID(), edit)
			}
			return err
		}); err != nil {
			return nil, err
		}
		result.Hook = updated
		result.Updated = true
		result.MissingEvents = missingWebhookEvents(updated)
		return result, nil
	}

	if !st.Verified && !allowUnverified {
		return nil, errWebhookUnverifiable
	}

	hook := &github.Hook{
		Events: append([]string{}, pluginWebhookEvents...),
		Config: map[string]any{
			"content_type": "json",
			"insecure_ssl": "0",
			"secret":       w.secret,
			"url":          w.hookURL,
		},
		Active: github.Bool(true),
	}
	var created *github.Hook
	if err := w.call(func() error {
		var err error
		if st.Level == webhookLevelOrganization {
			created, _, err = w.client.Organizations.CreateHook(w.ctx, owner, hook)
		} else {
			created, _, err = w.client.Repositories.CreateHook(w.ctx, owner, repo, hook)
		}
		return err
	}); err != nil {
		return nil, err
	}
	return &webhookEnsureResult{Hook: created, Level: st.Level, Created: true, MissingEvents: missingWebhookEvents(created)}, nil
}

// webhookSetupError is a failure not reported by GitHub, with the HTTP status that describes it.
type webhookSetupError struct {
	status  int
	message string
}

func newWebhookSetupError(status int, message string) *webhookSetupError {
	return &webhookSetupError{status: status, message: message}
}

func (e *webhookSetupError) Error() string {
	return e.message
}
