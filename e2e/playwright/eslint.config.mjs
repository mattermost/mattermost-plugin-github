// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import js from '@eslint/js';
import {defineConfig} from 'eslint/config';
import importX from 'eslint-plugin-import-x';
import globals from 'globals';
import tseslint from 'typescript-eslint';

import webappConfig from '../../webapp/.eslintrc.json' with {type: 'json'};

// The React, header and import plugins don't support ESLint 10; import/order is carried over as import-x/order.
const webappRules = Object.fromEntries(
    Object.entries(webappConfig.rules).filter(([name]) => !(/^(react|header|import)\//).test(name)),
);

export default defineConfig(
    {ignores: ['node_modules/', 'dist/', 'playwright-report/', 'test-results/', 'results/']},
    js.configs.recommended,
    {
        files: ['**/*.{js,mjs,ts}'],
        plugins: {'import-x': importX},
        languageOptions: {globals: globals.node},
        rules: {
            ...webappRules,
            'import-x/order': webappConfig.rules['import/order'],
            'max-nested-callbacks': 'off',
        },
    },
    {
        files: ['**/*.ts'],
        extends: [tseslint.configs.recommended],
        rules: {
            'no-shadow': 'off',
            '@typescript-eslint/no-shadow': 'error',
            'no-unused-vars': 'off',
            '@typescript-eslint/no-unused-vars': webappConfig.rules['no-unused-vars'],
            '@typescript-eslint/ban-ts-comment': 'off',
            '@typescript-eslint/no-require-imports': 'off',
            '@typescript-eslint/no-explicit-any': 'off',
            '@typescript-eslint/no-use-before-define': ['error', {classes: false, functions: false, variables: false}],
        },
    },
);
