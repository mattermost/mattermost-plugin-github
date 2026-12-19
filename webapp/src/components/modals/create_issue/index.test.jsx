// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {Provider} from 'react-redux';
import {createStore} from 'redux';
import {render} from '@testing-library/react';

import {openCreateIssueModal} from '@/actions';
import Reducer from '@/reducers';
import manifest from '@/manifest';

import CreateIssueModal from './create_issue';

import CreateIssueModalContainer from './index';

jest.mock('./create_issue', () => jest.fn(() => null));

const mockGetPost = jest.fn();
jest.mock('mattermost-redux/selectors/entities/posts', () => ({
    getPost: (...args) => mockGetPost(...args),
}));

const pluginReducer = Reducer;

function createTestStore() {
    return createStore((state = {}, action) => ({
        ...state,
        [`plugins-${manifest.id}`]: pluginReducer(state[`plugins-${manifest.id}`], action),
    }));
}

describe('CreateIssueModal container', () => {
    beforeEach(() => {
        jest.clearAllMocks();
    });

    it('passes the stored post to the modal without selecting it again', () => {
        const post = {
            id: 'post-id',
            message: 'post message',
        };
        const store = createTestStore();
        store.dispatch(openCreateIssueModal(post));

        render(
            <Provider store={store}>
                <CreateIssueModalContainer/>
            </Provider>,
        );

        expect(CreateIssueModal).toHaveBeenCalledWith(
            expect.objectContaining({
                post,
                visible: true,
            }),
            expect.anything(),
        );
        expect(mockGetPost).not.toHaveBeenCalled();
    });
});
