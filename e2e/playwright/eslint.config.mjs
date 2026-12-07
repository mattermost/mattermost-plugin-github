// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import js from '@eslint/js';
import {defineConfig} from 'eslint/config';
import importX from 'eslint-plugin-import-x';
import globals from 'globals';
import tseslint from 'typescript-eslint';

export default defineConfig(
    {ignores: ['node_modules/', 'dist/', 'playwright-report/', 'test-results/', 'results/']},
    js.configs.recommended,
    tseslint.configs.recommended,
    {
        files: ['**/*.{js,ts}'],
        plugins: {'import-x': importX},
        languageOptions: {globals: globals.node},
        rules: {
            'import-x/order': ['error', {'newlines-between': 'always-and-inside-groups', groups: ['builtin', 'external', ['internal', 'parent'], 'sibling', 'index']}],
            'no-shadow': 'off',
            '@typescript-eslint/no-shadow': 'error',
            '@typescript-eslint/no-explicit-any': 'off',
        },
    },
);
