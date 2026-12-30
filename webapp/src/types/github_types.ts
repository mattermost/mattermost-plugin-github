// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import * as CSS from 'csstype';

import {Theme} from 'mattermost-redux/selectors/entities/preferences';

export type GithubLabel = {
    id: number;
    name: string;
    color: CSS.Properties;
}

type GitHubUser = {
    login: string;
}

export type Review = {
    state: string;
    user?: GitHubUser;
}

export type GithubItem = PrsDetailsData & {
    id: number;
    title: string;
    created_at: string;

    /** When set, instant used for review SLA (review request time if plugin recorded it). */
    review_sla_start?: string;
    updated_at: string;
    html_url: string;
    repository_url?: string;
    user: GitHubUser;
    owner?: GitHubUser;
    milestone?: {
        title: string;
    }
    repository?: {
        full_name: string;
    }
    labels?: GithubLabel[];

    // Assignments
    pullRequest?: unknown;

    // Notifications
    subject?: {
        title: string;
    }
    reason?: string;
    additions?: number;
    deletions?: number;
    changed_files?: number;
}

export type GithubItemsProps = {
    items: GithubItem[];
    theme: Theme;

    /** When true, render an SLA-status badge (Overdue / Due today / Due in N days) next to each item. */
    showReviewSLA?: boolean;

    /** SLA target in days, used to compute the badge. Falsy disables the badge regardless of showReviewSLA. */
    reviewTargetDays?: number;

    /** calendar (default) or business — how reviewTargetDays advances the due date. */
    reviewTargetDayType?: 'calendar' | 'business';

    canDismiss?: boolean;
    onDismiss?: (id: string) => void | Promise<void | {error?: unknown}>;
}

export type UserSettingsData = {
    sidebar_buttons: string;
    daily_reminder: boolean;
    notifications: boolean;
}

export type ConnectedData = {
    connected: boolean;
    github_username: string;
    github_client_id: string;
    enterprise_base_url: string;
    organizations: string[];
    user_settings: UserSettingsData;
    configuration: Record<string, unknown>;
}

export type ConfigurationData = {
    left_sidebar_enabled: boolean;
    review_target_days?: number;
    review_target_day_type?: 'calendar' | 'business';
}

export type PrsDetailsData = {
    url: string;
    number: number;
    status?: string;
    mergeable?: boolean;
    requestedReviewers?: string[];
    reviews?: Review[];
}

export type GithubIssueData = {
    number: number;
    repository_url: string;
}

export type DefaultRepo = {
    name: string;
    full_name: string;
}

export type YourReposData = {
    defaultRepo?: DefaultRepo;
    repos: ReposData[];
}

export type ReposData = {
    name: string;
    full_name: string;
    permissions: Record<string, boolean>;
}

export type UnreadsData = {
    id?: string | number;
    html_url: string;
}

export type SidebarContentData = {
    prs: GithubIssueData[];
    reviews: GithubIssueData[];
    assignments: GithubIssueData[];
    unreads: UnreadsData[];
    unreads_error?: string;
}

export type MentionsData = {
    id: number;
}

export type GithubUsersData = {
    username?: string;
    last_try: number;
}

export type GitHubPullRequestData = {
    id: number;
}

export type MilestoneData = {
    number: number;
    title: string;
}

export type GitHubIssueCommentData = {
    id: number;
}

export type ShowRhsPluginActionData = {
    type: string;
    state: string;
    pluggableId: string;
}

export type CreateIssueModalData = {
    title: string;
    channelId: string;
    postId: string;
}

export type AttachCommentToIssueModalForPostIdData = {
    postId: string;
}

export type APIError = {
    id?: string;
    message: string;
    status_code: number;
}

export type SidebarData = {
    username: string;
    reviews: GithubIssueData[];
    yourPrs: GithubIssueData[];
    yourAssignments: GithubIssueData[],
    unreads: UnreadsData[]
    orgs: string[],
    rhsState?: string | null,
    reviewTargetDays: number,
    reviewTargetDayType: 'calendar' | 'business',
}

export type Organization = {
    login: string;
}
export type RepositoriesByOrg = {
    name: string;
    fullName: string;
}

export type RepositoryData = {
    name: string;
    full_name: string;
    permissions: Record<string, boolean>;
};

export type ChannelRepositoriesData = {
    channel_id: string;
    repositories: RepositoryData[];
};
