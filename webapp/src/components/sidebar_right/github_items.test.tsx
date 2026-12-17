// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen} from '@testing-library/react';

import {ReviewState} from '../../constants';
import {GithubItem} from '../../types/github_types';

import GithubItems from './github_items';

test('positions the Changes Requested tooltip above its target', async () => {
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

    const {container} = render(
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

    const changesRequestedIndicator = container.querySelector('span[style*="color: rgb(210, 75, 78)"]');
    expect(changesRequestedIndicator).not.toBeNull();

    fireEvent.mouseOver(changesRequestedIndicator!);

    const tooltipText = await screen.findByText('Changes Requested');
    expect(tooltipText.closest('.tooltip')).toHaveAttribute('x-placement', 'top');
});
