// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {ReactNode} from 'react';
import {render} from '@testing-library/react';
import {OverlayTrigger} from 'react-bootstrap';

import {ReviewState} from '../../constants';
import {GithubItem} from '../../types/github_types';

import GithubItems from './github_items';

jest.mock('react-bootstrap', () => {
    const ReactBootstrapMock = jest.requireActual('react') as typeof React;
    const renderChildren = ({children}: {children?: ReactNode}) => ReactBootstrapMock.createElement(ReactBootstrapMock.Fragment, null, children);

    return {
        Badge: renderChildren,
        OverlayTrigger: jest.fn(renderChildren),
        Tooltip: renderChildren,
    };
});

test('positions item indicator tooltips above their targets', () => {
    const item = {
        id: 1,
        url: 'https://api.github.com/repos/mattermost/mattermost-plugin-github/pulls/42',
        number: 42,
        title: 'Update the sidebar',
        created_at: '2020-02-22T00:00:00Z',
        updated_at: '2020-02-22T00:00:00Z',
        html_url: 'https://github.com/mattermost/mattermost-plugin-github/pull/42',
        repository_url: 'https://api.github.com/repos/mattermost/mattermost-plugin-github',
        user: {login: 'author'},
        status: 'pending',
        mergeable: false,
        requestedReviewers: [],
        reviews: [{
            state: ReviewState.ChangesRequested,
            user: {login: 'reviewer'},
        }],
    } as GithubItem;

    render(
        <GithubItems
            items={[item]}
            theme={{
                centerChannelColor: '#000000',
                centerChannelBg: '#ffffff',
                onlineIndicator: '#008000',
                awayIndicator: '#ffbc42',
                dndIndicator: '#d24b4e',
            } as any}
        />,
    );

    const overlayTrigger = OverlayTrigger as unknown as jest.Mock;
    const placements = new Map<string, string>();
    for (const [props] of overlayTrigger.mock.calls) {
        const overlay = props.overlay as React.ReactElement<{id: string}>;
        placements.set(overlay.props.id, props.placement);
    }

    expect(placements.get('githubRHSPRPendingTooltip')).toBe('top');
    expect(placements.get('githubRHSPRMergeableTooltip')).toBe('top');
    expect(placements.get('changesRequestedTooltip')).toBe('top');
});
