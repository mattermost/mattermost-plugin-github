// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {connect} from 'react-redux';
import {bindActionCreators} from 'redux';

import manifest from '@/manifest';
import {closeCreateIssueModal, createIssue} from '@/actions';

import CreateIssueModal from './create_issue';

const mapStateToProps = (state) => {
    const {id: pluginId} = manifest;
    const {post, title, channelId} = state[`plugins-${pluginId}`].createIssueModal;

    return {
        visible: state[`plugins-${pluginId}`].isCreateIssueModalVisible,
        post,
        title,
        channelId,
    };
};

const mapDispatchToProps = (dispatch) => bindActionCreators({
    close: closeCreateIssueModal,
    create: createIssue,
}, dispatch);

export default connect(mapStateToProps, mapDispatchToProps)(CreateIssueModal);
