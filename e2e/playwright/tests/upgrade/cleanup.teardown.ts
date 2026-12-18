// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {pluginId} from '../../support/constants';
import {test as teardown} from '../../support/fixture';
import {deleteAllKV} from '../../support/kv';
import {removeUpgradeState} from '../../support/upgrade';

// Runs after upgrade-verify, also when a project failed. Leaves the stack as a normal run expects it: no plugin data and
// no plugin settings; the normal run's global setup reinstalls and configures the plugin.
teardown('removes the upgrade run\'s plugin data and settings', async ({pw}) => {
    // eslint-disable-next-line no-process-env
    teardown.skip(Boolean(process.env.E2E_UPGRADE_KEEP_DATA), 'E2E_UPGRADE_KEEP_DATA is set: keeping the data for debugging');
    const {adminClient} = await pw.getAdminClient();
    await adminClient.disablePlugin(pluginId).catch(() => undefined);
    deleteAllKV();

    const config = await adminClient.getConfig();
    config.PluginSettings.Plugins[pluginId] = {};
    await adminClient.updateConfig(config);
    removeUpgradeState();
});
