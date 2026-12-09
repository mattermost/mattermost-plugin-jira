// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {fakeAdminAPIToken, fakeIssues} from '../../../fake-jira/state';
import {expect, test} from '../../../support/upgrade_fixture';
import {secretHash, storedPluginSettings} from '../../../support/upgrade';
import {commentWebhook, expectOnePost, journalMark, journalSince, sendWebhook} from '../../../support/upgrade_flows';

/**
 * @objective Verify the upgrade keeps the plugin settings: the webhook secret and encryption key the base release generated (normalizeStoredPluginConfig must not rotate them) and the settings the admin changed
 *
 * @precondition
 * The upgrade-seed project left Secret and EncryptionKey empty for the base release to generate, and changed several settings from their defaults
 */
test('keeps the generated secrets and the admin\'s settings', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state} = upgrade;

    // # Read the stored settings, unmasked
    const stored = storedPluginSettings();

    // * Verify the webhook secret and the encryption key are the ones the base release generated
    expect(secretHash(stored.secret), 'Secret').toBe(state.secretHash);
    expect(secretHash(stored.encryptionkey), 'EncryptionKey').toBe(state.encryptionKeyHash);

    // * Verify each setting is stored once, under its lowercase key
    expect(Object.keys(stored).filter((key) => key !== key.toLowerCase())).toEqual([]);

    // * Verify the settings the admin changed carried over
    for (const [key, value] of Object.entries(state.settings)) {
        if (key !== 'secret' && key !== 'encryptionkey') {
            expect(stored[key], key).toEqual(value);
        }
    }
    expect(stored.adminapitoken, 'Admin API Token as the admin entered it').toBe(fakeAdminAPIToken.token);
});

/**
 * @objective Verify the Admin API Token still decrypts with the stored encryption key after the upgrade: a comment by a Jira user nobody connected is fetched with it and posted
 *
 * @precondition
 * The upgrade-seed project entered the Admin API Token and email on the base release and subscribed the Cloud channel to bug comments
 */
test('fetches Cloud issues with the Admin API Token', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state, cloudClient} = upgrade;
    const [issue] = fakeIssues;
    const since = await journalMark();

    // # Deliver a comment by a Jira user who never connected to Mattermost
    await sendWebhook(state.cloud.instanceId, String(storedPluginSettings().secret), await commentWebhook('verify-admin-token-comment', '90002'));

    // * Verify the comment is posted to the subscribed channel
    await expectOnePost(cloudClient, state.cloud.channel.id, 'verify-admin-token-comment');

    // * Verify the plugin fetched the issue from the Jira site with the admin's API token (Basic auth with their email)
    const lookups = (await journalSince(since)).filter((r) => r.method === 'GET' && r.path === `/rest/api/2/issue/${issue.key}`);
    expect(lookups.map((r) => r.auth)).toContain(`basic ${fakeAdminAPIToken.email}`);
});
