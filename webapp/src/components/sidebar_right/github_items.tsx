// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import * as React from 'react';

import * as CSS from 'csstype';

import {Badge, Tooltip, OverlayTrigger} from 'react-bootstrap';
import {makeStyleFromTheme, changeOpacity} from 'mattermost-redux/utils/theme_utils';

import {GitPullRequestIcon, IssueOpenedIcon, IconProps, CalendarIcon, PersonIcon, FileDiffIcon} from '@primer/octicons-react';

import {GithubItemsProps, GithubLabel, GithubItem, Review} from '../../types/github_types';

import {formatTimeSince} from '../../utils/date_utils';
import {getReviewSLAStatus} from '../../utils/sla';

import CrossIcon from '../../images/icons/cross';
import DotIcon from '../../images/icons/dot';
import TickIcon from '../../images/icons/tick';
import SignIcon from '../../images/icons/sign';
import ChangesRequestedIcon from '../../images/icons/changes_requested';
import {getLabelFontColor} from '../../utils/styles';
import {ReviewState} from '../../constants';

const notificationReasons = {
    assign:	'You were assigned to the issue',
    author:	'You created the thread.',
    comment:	'You commented on the thread.',
    invitation:	'You accepted an invitation to contribute to the repository.',
    manual:	'You subscribed to the thread (via an issue or pull request).',
    mention:	'You were specifically @mentioned in the content.',
    review_requested:	'You were requested to review a pull request.',
    security_alert: 'GitHub discovered a security vulnerability in your repository.',
    state_change: 'You changed the thread state.',
    subscribed:	'You are watching the repository.',
    team_mention:	'You were on a team that was mentioned.',
};

function GithubItems(props: GithubItemsProps) {
    const style = getStyle(props.theme);
    const showReviewSLA = Boolean(props.showReviewSLA && props.reviewTargetDays && props.reviewTargetDays > 0);
    const [dismissingId, setDismissingId] = React.useState<string | null>(null);
    const [dismissError, setDismissError] = React.useState<{id: string; message: string} | null>(null);

    const handleDismiss = async (id?: string | number) => {
        if (!props.onDismiss || id == null || dismissingId !== null) {
            return;
        }
        const idStr = String(id);
        setDismissingId(idStr);
        setDismissError(null);
        try {
            const result = await props.onDismiss(idStr);
            if (result && (result as {error?: unknown}).error) {
                setDismissError({id: idStr, message: 'Could not mark notification as read. Try again.'});
            } else if (result && (result as {refreshError?: unknown}).refreshError) {
                setDismissError({id: idStr, message: 'Notification marked as read, but refresh failed. Click Refresh.'});
            }
        } catch {
            setDismissError({id: idStr, message: 'Could not mark notification as read. Try again.'});
        } finally {
            setDismissingId(null);
        }
    };

    return props.items.length > 0 ? props.items.map((item) => {
        let repoName = '';
        if (item.repository_url) {
            repoName = item.repository_url.replace(/.+\/repos\//, '');
        } else if (item.repository?.full_name) {
            repoName = item.repository?.full_name;
        }

        let userName = '';
        if (item.user) {
            userName = item.user.login;
        } else if (item.owner) {
            userName = item.owner.login;
        }

        let number: JSX.Element | null = null;
        if (item.number) {
            const iconProps: IconProps = {
                size: 'small',
                verticalAlign: 'text-bottom',
            };

            let icon;
            let title;

            // A search node can come back without a url, in which case the server sends an
            // empty html_url. Parsing that throws, which would take the whole list down.
            const segments = item.html_url ? new URL(item.html_url).pathname.split('/').filter(Boolean) : [];
            const typeSegment = segments[2];

            if (typeSegment === 'pull') {
                icon = <GitPullRequestIcon {...iconProps}/>;
                title = 'Pull Request';
            } else {
                icon = <IssueOpenedIcon {...iconProps}/>;
                title = 'Issue';
            }
            number = (
                <strong title={title} >
                    <span style={{...style.icon}}>
                        {icon}
                    </span>
                    {'#' + item.number}
                </strong>);
        }

        let titleText = '';
        if (item.title) {
            titleText = item.title;
        } else if (item.subject?.title) {
            titleText = item.subject.title;
        }

        let title: JSX.Element = <>{titleText}</>;
        if (item.html_url) {
            title = (
                <a
                    href={item.html_url}
                    target='_blank'
                    aria-label={titleText}
                    rel='noopener noreferrer'
                    style={style.itemTitle}
                >
                    {titleText}
                </a>);
            if (item.number) {
                number = (
                    <strong>
                        <a
                            href={item.html_url}
                            target='_blank'
                            rel='noopener noreferrer'
                        >
                            {number}
                        </a>
                    </strong>);
            }
        }

        let milestone: JSX.Element | null = null;
        if (item.milestone?.title) {
            milestone = (
                <span
                    title={item.milestone.title}
                    aria-label={item.milestone.title}
                    role={'note'}
                    style={
                        {
                            ...style.milestoneIcon,
                            ...style.icon,
                            ...((item.created_at || userName) && {paddingLeft: 10}),
                        }
                    }
                >
                    <SignIcon/>
                    {item.milestone.title}
                </span>);
        }

        const reviews = getReviewText(item, style, (item.created_at != null || userName != null || milestone != null));

        let slaBadge: JSX.Element | null = null;
        if (showReviewSLA) {
            slaBadge = renderReviewSLABadge(item, props.reviewTargetDays || 0, props.reviewTargetDayType || 'calendar', style);
        }

        // Status images pasted directly from GitHub. Change to our own version when styles are decided.
        let status: JSX.Element | null = null;
        if (item.status) {
            switch (item.status) {
            case 'success':
                status = (
                    <span
                        title={'Success'}
                        aria-label={'Success'}
                        role={'note'}
                        style={{...style.icon, ...style.iconSucess}}
                    >
                        <TickIcon/>
                    </span>
                );
                break;
            case 'pending':
                status = (
                    <OverlayTrigger
                        key='githubRHSPRPending'
                        placement='top'
                        overlay={
                            <Tooltip
                                id='githubRHSPRPendingTooltip'
                                aria-label={'Pending'}
                                role={'note'}
                            >
                                {'Pending'}
                            </Tooltip>
                        }
                    >
                        <span
                            style={{...style.icon, ...style.iconPending}}
                        >
                            <DotIcon/>
                        </span>
                    </OverlayTrigger>
                );
                break;
            default:
                status = (
                    <OverlayTrigger
                        key='githubRHSPRFailed'
                        placement='top'
                        overlay={
                            <Tooltip
                                id='githubRHSPRFailedTooltip'
                                aria-label={'Failed'}
                                role={'note'}
                            >
                                {'Failed'}
                            </Tooltip>
                        }
                    >
                        <span
                            style={{...style.icon, ...style.iconFailed}}
                        >
                            <CrossIcon/>
                        </span>
                    </OverlayTrigger>
                );
            }
        }

        let hasConflict: JSX.Element | null = null;
        if (item.mergeable != null && !item.mergeable) {
            const conflictText = 'This pull request has conflicts that must be resolved';
            hasConflict = (
                <OverlayTrigger
                    key='githubRHSPRMergeableIndicator'
                    placement='top'
                    overlay={
                        <Tooltip
                            id='githubRHSPRMergeableTooltip'
                            aria-label={conflictText}
                        >
                            {conflictText}
                        </Tooltip>
                    }
                >
                    <i
                        style={style.conflictIcon}
                        className='icon icon-alert-outline'
                    />
                </OverlayTrigger>
            );
        }

        let labels: JSX.Element[] | null = null;
        if (item.labels) {
            labels = getGithubLabels(item.labels);
        }

        let pullRequestDetails: JSX.Element | null = null;
        if (item.additions || item.deletions) {
            const additions = item?.additions;
            const deletions = item?.deletions;
            const changedFiles = item?.changed_files;

            pullRequestDetails = (
                <div
                    className='light'
                    style={style.pullRequestDetails}
                >
                    <FileDiffIcon size={16}/>
                    {changedFiles && (
                        <span>
                            {' '}{changedFiles} {changedFiles === 1 ? 'File' : 'Files'} {' Changed'}
                        </span>
                    )}
                    {additions != null && (
                        <span style={style.additionNumber}>
                            {'  +'}{additions}
                        </span>
                    )}
                    {deletions != null && (
                        <span style={style.deletionNumber}>
                            {'  -'}{deletions}
                        </span>
                    )}
                </div>
            );
        }

        const canDismiss = Boolean(props.canDismiss && props.onDismiss && item.id != null);
        const isDismissing = canDismiss && dismissingId === String(item.id);
        return (
            <div
                key={item.id}
                style={style.container}
            >
                <div style={style.titleRow}>
                    <strong style={style.titleContent}>
                        {title}{hasConflict}{status}
                    </strong>
                    {canDismiss && (
                        <OverlayTrigger
                            key={'githubRHSNotificationDismiss' + item.id}
                            placement='top'
                            overlay={(
                                <Tooltip id={'githubRHSNotificationDismissTooltip' + item.id}>
                                    {'Mark as read'}
                                </Tooltip>
                            )}
                        >
                            <button
                                type='button'
                                aria-label='Mark notification as read'
                                className='btn btn-link'
                                style={style.dismissButton}
                                disabled={dismissingId !== null}
                                onClick={() => handleDismiss(item.id)}
                            >
                                <i className={'fa ' + (isDismissing ? 'fa-spinner fa-spin' : 'fa-check')}/>
                            </button>
                        </OverlayTrigger>
                    )}
                </div>
                {props.canDismiss && dismissError && dismissError.id === String(item.id) && dismissingId === null && (
                    <div
                        role='alert'
                        style={style.dismissError}
                    >{dismissError.message}</div>
                )}
                <div>
                    {number} <span className='light'>{'(' + repoName + ')'}</span>
                </div>
                {labels}
                <div
                    className='light'
                    style={style.subtitle}
                >
                    {item.created_at && (
                        <>
                            <CalendarIcon size={16}/> {'Opened '} {formatTimeSince(item.created_at)} {' ago'}
                        </>
                    )}
                    {userName && (
                        <>
                            {' by '}
                            <a
                                href={`https://github.com/${userName}`}
                                target='_blank'
                                rel='noopener noreferrer'
                            >
                                {userName}
                            </a>
                        </>
                    )}
                    {(item.created_at || userName) && '.'}
                    {milestone}
                    {item.reason ? (<>
                        {(item.created_at || userName || milestone) && (<br/>)}
                        {item.updated_at && (formatTimeSince(item.updated_at) + ' ago')}{<br/>}
                        {notificationReasons[item.reason as keyof typeof notificationReasons]}
                    </>) : null }
                </div>
                {slaBadge}
                {reviews}
                {pullRequestDetails}
            </div>
        );
    }) : <div style={style.container}>{'You have no active items'}</div>;
}

const getStyle = makeStyleFromTheme((theme) => {
    return {
        container: {
            padding: '15px',
            borderTop: `1px solid ${changeOpacity(theme.centerChannelColor, 0.2)}`,
        },
        titleRow: {
            display: 'flex',
            alignItems: 'flex-start',
            justifyContent: 'space-between',
            gap: '8px',
        },
        titleContent: {
            minWidth: 0,
        },
        dismissButton: {
            color: changeOpacity(theme.centerChannelColor, 0.65),
            padding: '0 0 0 8px',
            lineHeight: 1,
            fontSize: '14px',
            textDecoration: 'none',
        },
        dismissError: {
            marginTop: '6px',
            color: theme.dndIndicator,
            fontSize: '12px',
        },
        itemTitle: {
            color: theme.centerChannelColor,
            lineHeight: 1.7,
            fontWeight: 'bold',
        },
        subtitle: {
            margin: '5px 0 0 0',
            fontSize: '13px',
        },
        subtitleSecondLine: {
            fontSize: '13px',
        },
        icon: {
            top: 3,
            position: 'relative',
            left: 3,
            height: 18,
            display: 'inline-flex',
            alignItems: 'center',
            marginRight: '6px',
        },
        iconSucess: {
            color: theme.onlineIndicator,
        },
        iconPending: {
            color: theme.awayIndicator,
        },
        iconFailed: {
            color: theme.dndIndicator,
        },
        iconChangesRequested: {
            color: theme.dndIndicator,
        },
        conflictIcon: {
            color: theme.dndIndicator,
        },
        milestoneIcon: {
            top: 3,
            position: 'relative',
            height: 18,
            display: 'inline-flex',
            alignItems: 'center',
            color: theme.centerChannelColor,
        },
        additionNumber: {
            color: 'green',
        },
        deletionNumber: {
            color: 'red',
        },
        pullRequestDetails: {
            margin: '5px 0 0 0',
            fontSize: '13px',
            fontWeight: 'normal',
        },
        prOpenSince: {
            margin: '5px 0 0 0',
        },
        slaBadgeRow: {
            margin: '6px 0 0 0',
        },
        slaBadgeBase: {
            display: 'inline-block',
            padding: '2px 8px',
            borderRadius: '4px',
            fontSize: '12px',
            fontWeight: 600,
            lineHeight: 1.4,
        },
        slaBadgeOverdue: {
            backgroundColor: changeOpacity(theme.dndIndicator, 0.15),
            color: theme.dndIndicator,
        },
        slaBadgeDueToday: {
            backgroundColor: changeOpacity(theme.awayIndicator, 0.2),
            color: theme.awayIndicator,
        },
        slaBadgeDueLater: {
            backgroundColor: changeOpacity(theme.centerChannelColor, 0.08),
            color: changeOpacity(theme.centerChannelColor, 0.75),
        },
    };
});

function renderReviewSLABadge(item: GithubItem, targetDays: number, dayType: 'calendar' | 'business', style: any): JSX.Element | null {
    const status = getReviewSLAStatus(item, targetDays, dayType);
    if (!status) {
        return null;
    }

    let label: string;
    let badgeStyle: CSS.Properties;
    if (status.daysFromDue < 0) {
        const overdueDays = -status.daysFromDue;
        label = `Overdue by ${overdueDays} ${overdueDays === 1 ? 'day' : 'days'}`;
        badgeStyle = style.slaBadgeOverdue;
    } else if (status.daysFromDue === 0) {
        label = 'Due today';
        badgeStyle = style.slaBadgeDueToday;
    } else {
        label = `Due in ${status.daysFromDue} ${status.daysFromDue === 1 ? 'day' : 'days'}`;
        badgeStyle = style.slaBadgeDueLater;
    }

    return (
        <div style={style.slaBadgeRow}>
            <span style={{...style.slaBadgeBase, ...badgeStyle}}>
                {label}
            </span>
        </div>
    );
}

function getGithubLabels(labels: GithubLabel[]) {
    return labels.map((label) => {
        return (
            <Badge
                key={label.name}
                aria-label={label.name}
                role={'note'}
                style={{...itemStyle, ...{backgroundColor: `#${label.color}`, color: getLabelFontColor(label.color)}}}
            >{label.name}</Badge>
        );
    });
}

function getReviewText(item: GithubItem, style: any, secondLine: boolean) {
    if (!item.reviews || !item.requestedReviewers) {
        return null;
    }

    let reviews: JSX.Element | null = null;
    let changes: JSX.Element | null = null;

    const finishedReviewers: string[] = [];

    const reverse = (accum: Review[], cur: Review) => {
        accum.unshift(cur);
        return accum;
    };

    const lastReviews = item.reviews.reduce(reverse, []).filter((v) => {
        if (!v.user) {
            return false;
        }

        if (item.user && v.user.login === item.user.login) {
            return false;
        }

        if (item.requestedReviewers?.includes(v.user.login)) {
            return false;
        }

        if (v.state === ReviewState.Commented || v.state === ReviewState.Dismissed) {
            return false;
        }

        if (finishedReviewers.includes(v.user.login)) {
            return false;
        }

        finishedReviewers.push(v.user.login);
        return true;
    });

    const approved = lastReviews.reduce((accum: number, cur: Review) => {
        if (cur.state === ReviewState.Approved) {
            return accum + 1;
        }
        return accum;
    }, 0);

    const changesRequested = lastReviews.reduce((accum: number, cur: Review) => {
        if (cur.state === ReviewState.ChangesRequested) {
            return accum + 1;
        }
        return accum;
    }, 0);

    const totalReviewers = finishedReviewers.length + item.requestedReviewers.length;
    if (totalReviewers > 0) {
        let reviewName;
        if (totalReviewers === 1) {
            reviewName = 'review';
        } else {
            reviewName = 'reviews';
        }
        reviews = (
            <div
                className='light'
                style={style.prOpenSince}
            >
                <PersonIcon size={16}/> {(totalReviewers - approved) + ' pending reviewer'}
            </div>
        );
    }

    if (changesRequested > 0) {
        const changedRequestedText = 'Changes Requested';
        changes = (
            <OverlayTrigger
                key='changesRequestedDot'
                placement='bottom'
                overlay={
                    <Tooltip
                        id='changesRequestedTooltip'
                        aria-label={changedRequestedText}
                    >
                        {'Changes Requested'}
                    </Tooltip>
                }
            >
                <span style={{...style.icon, ...style.iconChangesRequested}}><ChangesRequestedIcon/></span>
            </OverlayTrigger>
        );
    }

    return (
        <div
            style={secondLine ? style.subtitleSecondLine : style.subtitle}
        >
            {reviews} {changes}
        </div>);
}

const itemStyle: CSS.Properties = {
    margin: '4px 5px 0 0',
    padding: '3px 8px',
    display: 'inline-flex',
    borderRadius: '3px',
    position: 'relative',
};

export default GithubItems;
