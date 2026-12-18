// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {fakeCloudSite} from '../../../support/constants';
import {fakeIssues} from '../../../fake-jira/state';
import {hashKey, instanceKey, readKVJSON, type StoredConnection} from '../../../support/kv';
import {expect, test} from '../../../support/upgrade_fixture';
import {getIssueByKey, journalMark, journalSince, userInfo} from '../../../support/upgrade_flows';

const [issue] = fakeIssues;

/**
 * @objective Verify the Data Center user the base release connected through OAuth 1.0a is still connected and their stored token is used for Jira requests
 *
 * @precondition
 * The upgrade-seed project connected a user to the Data Center instance through the base release's OAuth 1.0a flow
 */
test('keeps the Data Center user connected', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state, dcClient} = upgrade;

    // * Verify the plugin reports the user as connected
    expect(await userInfo(dcClient)).toMatchObject({is_connected: true});

    // # Look up an issue as the user
    const since = await journalMark();
    const found = await getIssueByKey(dcClient, state.dc.instanceId, issue.key);

    // * Verify the issue is returned, fetched from the Data Center instance with the user's OAuth 1.0a token
    expect(found.key).toBe(issue.key);
    const lookups = (await journalSince(since)).filter((r) => r.method === 'GET' && r.path === `/rest/api/2/issue/${issue.key}`);
    expect(lookups.map((r) => r.auth)).toEqual(['oauth1']);
});

/**
 * @objective Verify the Cloud OAuth 2.0 user survives the Connect migration (migrateAwayFromConnect) that runs when the new build activates, and that the new build refreshes the token the base release stored
 *
 * @precondition
 * The upgrade-seed project connected a user to the Cloud instance through the base release's OAuth 2.0 flow, with fake-jira issuing short-lived access tokens
 */
test('keeps the Cloud OAuth 2.0 user connected through the Connect migration', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state, adminClient, cloudClient} = upgrade;

    // * Verify the new build ran the Connect migration for the Cloud instance (it runs in the background after activation)
    await expect.poll(() => readKVJSON(hashKey('connect_users_migrated_', state.cloud.instanceId)), {message: 'connect_users_migrated_ marker'}).toBeDefined();

    // * Verify the plugin still reports the user as connected
    expect(await userInfo(cloudClient)).toMatchObject({is_connected: true});

    // * Verify the user wasn't told their connection was removed
    const bot = await adminClient.getUserByUsername('jira');
    const dm = await cloudClient.createDirectChannel([bot.id, state.cloud.user.id]);
    const {posts} = await cloudClient.getPosts(dm.id);
    expect(Object.values(posts).map((p) => p.message).join('\n')).not.toContain('Atlassian Connect');

    // # Wait until the stored access token has expired (golang.org/x/oauth2 refreshes 10 s before the expiry)
    const connectionKey = instanceKey(state.cloud.instanceId, state.cloud.user.id);
    const before = readKVJSON<StoredConnection>(connectionKey)?.OAuth2Token;
    expect(before, 'stored OAuth 2.0 token').toBeDefined();
    await expect.poll(() => Date.now() > Date.parse(before!.expiry) - 10_000, {timeout: 60_000, message: 'stored token expired'}).toBe(true);

    // # Look up an issue as the user
    const since = await journalMark();
    const found = await getIssueByKey(cloudClient, state.cloud.instanceId, issue.key);

    // * Verify the issue is returned from the Cloud site, after the stored refresh token was redeemed
    expect(found.key).toBe(issue.key);
    const calls = await journalSince(since);
    const refresh = calls.filter((r) => r.method === 'POST' && r.path === '/oauth/token');
    expect(refresh.map((r) => new URLSearchParams(r.body as string).get('grant_type'))).toEqual(['refresh_token']);
    expect(calls.some((r) => r.path === `/ex/jira/${fakeCloudSite.cloudId}/rest/api/2/issue/${issue.key}` && r.auth === 'bearer')).toBe(true);

    // * Verify the refreshed token replaced the stored one
    const after = readKVJSON<StoredConnection>(connectionKey)?.OAuth2Token;
    expect(after?.access_token).not.toBe(before!.access_token);
    expect(Date.parse(after?.expiry ?? '')).toBeGreaterThan(Date.parse(before!.expiry));
});
