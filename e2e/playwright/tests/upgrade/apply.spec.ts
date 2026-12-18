// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {fakeJiraURL} from '../../support/constants';
import {expect, test} from '../../support/fixture';
import {findPluginBundle} from '../../support/plugin';
import {
    bundleManifest,
    compareVersions,
    installPluginBundle,
    parseVersion,
    pluginErrorsSince,
    pluginLogsSince,
    readUpgradeState,
    runningPluginVersion,
} from '../../support/upgrade';

/**
 * @objective Upgrade the plugin from the base release to the build under test, keeping the settings and data the base release had
 *
 * @precondition
 * The upgrade-seed project installed the base release and seeded data through it
 */
test('upgrades the base release to the local build', {tag: '@upgrade'}, async ({pw}) => {
    const state = readUpgradeState();
    const {adminClient} = await pw.getAdminClient();
    const bundle = await findPluginBundle('e2e');
    const buildVersion = bundleManifest(bundle).version;

    // Margin for clock skew between the host and the server container.
    const since = new Date(Date.now() - 5_000).toISOString();

    // # Upload the local build over the base release, without touching the plugin settings
    await installPluginBundle(adminClient, bundle, buildVersion);

    // * Verify the local build is the one running
    const running = await runningPluginVersion(adminClient);
    expect(running).toBe(buildVersion);

    // * Verify it is not older than the base release
    const order = compareVersions(running!, state.baseVersion);
    expect(order).toBeGreaterThanOrEqual(0);

    // A build past a newer tag is a version upgrade (strict); from an older major (only with an explicit
    // E2E_UPGRADE_FROM) it is a major upgrade. A master or PR build reports the last tag's version with a +hash, so it
    // equals the base (relaxed): the code still differs.
    const majorUpgrade = parseVersion(running!).major > parseVersion(state.baseVersion).major;
    const regime = majorUpgrade ? 'major' : order > 0 ? 'strict' : 'relaxed';
    test.info().annotations.push({type: 'upgrade', description: `${regime}: ${state.baseTag} (${state.baseVersion}) → ${running}`});

    // * Verify the build sends Jira Cloud OAuth to this run's fake-jira (make e2e-dist E2E_FAKE_ATLASSIAN_URL=...)
    const overridden = pluginLogsSince(since).find((entry) => String(entry.msg).startsWith('Jira Cloud OAuth endpoints are overridden'));
    expect(overridden?.auth_base_url, 'Atlassian URL compiled into the build; rebuild with make e2e-dist E2E_FAKE_ATLASSIAN_URL=' + fakeJiraURL).toBe(fakeJiraURL);

    // * Verify the server logged no plugin errors during the upgrade. The Connect migration runs in the background
    //   after activation, so give it a moment.
    await new Promise((resolve) => setTimeout(resolve, 3_000));
    expect(pluginErrorsSince(since, buildVersion)).toEqual([]);
});
