// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package graphql

import (
	"context"
	"math"

	"github.com/pkg/errors"
	"github.com/shurcooL/githubv4"
)

type PRLinkedIssue struct {
	Number     int
	Title      string
	URL        string
	Repository string
	Labels     []string
}

type prClosingIssuesQuery struct {
	Repository struct {
		PullRequest struct {
			ClosingIssuesReferences struct {
				Nodes []struct {
					Number     githubv4.Int
					Title      githubv4.String
					URL        githubv4.URI
					Repository struct {
						NameWithOwner githubv4.String
					}
					Labels struct {
						Nodes []struct {
							Name githubv4.String
						}
					} `graphql:"labels(first:100)"`
				}
			} `graphql:"closingIssuesReferences(first:20)"`
		} `graphql:"pullRequest(number:$number)"`
	} `graphql:"repository(owner:$owner,name:$name)"`
}

func (c *Client) GetPRClosingIssues(ctx context.Context, owner, repo string, number int) ([]*PRLinkedIssue, error) {
	if number < 0 || number > math.MaxInt32 {
		return nil, errors.Errorf("invalid pull request number: %d", number)
	}

	var q prClosingIssuesQuery
	params := map[string]any{
		"owner":  githubv4.String(owner),
		"name":   githubv4.String(repo),
		"number": githubv4.Int(number), //nolint:gosec // bounds checked above
	}
	if err := c.executeQuery(ctx, &q, params); err != nil {
		return nil, errors.Wrap(err, "failed to fetch PR closing issues")
	}

	nodes := q.Repository.PullRequest.ClosingIssuesReferences.Nodes
	issues := make([]*PRLinkedIssue, 0, len(nodes))
	for _, n := range nodes {
		labels := make([]string, 0, len(n.Labels.Nodes))
		for _, l := range n.Labels.Nodes {
			labels = append(labels, string(l.Name))
		}
		issues = append(issues, &PRLinkedIssue{
			Number:     int(n.Number),
			Title:      string(n.Title),
			URL:        n.URL.String(),
			Repository: string(n.Repository.NameWithOwner),
			Labels:     labels,
		})
	}
	return issues, nil
}
