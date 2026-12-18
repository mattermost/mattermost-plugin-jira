// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {installedInstances} from '../../../support/jira';
import {readKV} from '../../../support/kv';
import {expect, test} from '../../../support/upgrade_fixture';

/**
 * @objective Verify activation of the new build (MigrateV2Instances, EnsureRSAKey, the Connect migration) leaves the records the base release stored as they were: instances/v3 and each instance, the RSA key Jira's application link trusts, users, the Data Center connection, subscriptions, templates, team field keys and the comment thread root
 *
 * @precondition
 * The upgrade-seed project read these KV values back after creating them through the base release
 */
test('keeps the base release\'s stored records', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state} = upgrade;

    // * Verify each record is unchanged, apart from what a newer build may update in an instance record
    for (const [key, value] of Object.entries(state.kv)) {
        const current = JSON.parse(readKV(key) ?? 'null');
        const seeded = JSON.parse(value);
        const expected = key.startsWith('jira_instance_') ? instanceAfterUpgrade(seeded, current) : seeded;
        expect(current, `KV ${key}`).toEqual(expected);
    }
});

type InstanceRecord = Record<string, unknown> & {PluginVersion?: string; JiraResourceID?: string; JWTInstance?: unknown};

// A newer build stamps its version on an instance record it stores, fills in the Cloud ID if the base release
// didn't store one (releases before v5.0.0 resolve it on first use), and drops an empty JWTInstance (Connect,
// removed in v5.1.0). Anything else must be as the base release stored it.
function instanceAfterUpgrade(seeded: InstanceRecord, current: InstanceRecord | null): InstanceRecord {
    const {JWTInstance, ...rest} = seeded;
    const expected: InstanceRecord = JWTInstance === null && current && !('JWTInstance' in current) ? rest : seeded;
    return {
        ...expected,
        ...(seeded.PluginVersion === undefined ? {} : {PluginVersion: current?.PluginVersion}),
        ...(seeded.JiraResourceID === '' ? {JiraResourceID: current?.JiraResourceID || ''} : {}),
    };
}

/**
 * @objective Verify both Jira instances the base release installed are still installed
 *
 * @precondition
 * The upgrade-seed project installed a Data Center and a Cloud OAuth 2.0 instance on the base release
 */
test('keeps both Jira instances installed', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state, adminClient} = upgrade;

    // * Verify the instances are offered by the slash command's autocomplete
    const installed = await installedInstances(adminClient);
    expect(installed).toContain(state.dc.instanceId);
    expect(installed).toContain(state.cloud.instanceId);
});
