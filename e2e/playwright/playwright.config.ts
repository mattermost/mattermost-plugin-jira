// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

/* eslint-disable no-process-env */

import {defineConfig, devices} from '@playwright/test';

import {fakeCloudSiteHost, fakeJiraHost, mattermostURL} from './support/constants';
import type {FailureScreenshotOptions} from './support/fixture';
import {upgradeFrom} from './support/upgrade';

const isCI = Boolean(process.env.CI);
const visualBrowser = process.env.PW_VISUAL_BROWSER_WS;
const chrome = {...devices['Desktop Chrome'], viewport: {width: 1280, height: 1024}};

export default defineConfig<FailureScreenshotOptions>({
    testDir: './tests',
    outputDir: './test-results',

    // No platform suffix: baselines always come from the dockerized browser.
    snapshotPathTemplate: '{testDir}/__screenshots__/{testFilePath}/{arg}{ext}',
    globalSetup: require.resolve('./global_setup'),
    fullyParallel: false,
    workers: 1,
    forbidOnly: isCI,
    retries: isCI ? 1 : 0,
    timeout: 60_000,
    expect: {timeout: 15_000, toHaveScreenshot: {stylePath: './support/visual.css'}},
    reporter: isCI ? [['github'], ['html', {open: 'never', outputFolder: 'playwright-report'}]] : [['list'], ['html', {open: 'never'}]],
    use: {
        baseURL: mattermostURL,
        headless: process.env.PW_HEADLESS !== 'false',

        // Only fake-Jira tokens and a throwaway server's sessions end up in these, so CI keeps them too.
        trace: 'retain-on-failure',
        screenshot: 'off',
        failureScreenshots: true,
        launchOptions: {
            args: [`--host-resolver-rules=MAP ${fakeJiraHost} 127.0.0.1, MAP ${fakeCloudSiteHost} 127.0.0.1`],
        },
        connectOptions: visualBrowser ? {wsEndpoint: visualBrowser} : undefined,
    },
    projects: upgradeFrom() ? [
        // Upgrade run (README, "Upgrade tests"): install the base release and seed data through it, upload this build
        // over it, then verify the seeded data. Each project depends on the one before; upgrade-cleanup is the seed's
        // teardown, so it runs after the others even when one fails. No retries: a retried seed would seed twice.
        {name: 'upgrade-seed', testMatch: /upgrade\/seed\.spec\.ts/, retries: 0, use: chrome, teardown: 'upgrade-cleanup'},
        {name: 'upgrade-apply', testMatch: /upgrade\/apply\.spec\.ts/, retries: 0, use: chrome, dependencies: ['upgrade-seed']},
        {name: 'upgrade-verify', testMatch: /upgrade\/verify\/.*\.spec\.ts/, retries: 0, use: chrome, dependencies: ['upgrade-apply']},
        {name: 'upgrade-cleanup', testMatch: /upgrade\/cleanup\.teardown\.ts/, retries: 0, use: chrome},
    ] : [
        {
            name: 'setup',
            testMatch: /setup\/.*\.setup\.ts/,
            use: {...devices['Desktop Chrome']},
        },
        {
            name: 'chrome',
            testIgnore: [/setup\//, /upgrade\//],
            dependencies: ['setup'],
            use: chrome,
        },
    ],
});
