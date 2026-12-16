// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import type {Client4} from '@mattermost/client';

import {expect, test as base} from './fixture';
import {fakeJira} from './fake_jira';
import {readUpgradeState, type UpgradeState} from './upgrade';

export {expect};

export type UpgradeFixture = {
    state: UpgradeState;
    adminClient: Client4;
    dcClient: Client4;
    cloudClient: Client4;
};

// For the upgrade-verify specs. Unlike the `jira` fixture it doesn't reset fake-jira, whose tokens the seeded
// connections still hold, and it logs in the users the seed created.
export const test = base.extend<{upgrade: UpgradeFixture}>({
    upgrade: async ({pw}, use) => {
        const state = readUpgradeState();
        const {adminClient} = await pw.getAdminClient();
        const login = async ({username, password}: {username: string; password: string}) => {
            const {client} = await pw.makeClient({username, password});
            if (!client) {
                throw new Error(`Failed to log in ${username}`);
            }
            return client;
        };

        await use({state, adminClient, dcClient: await login(state.dc.user), cloudClient: await login(state.cloud.user)});

        expect(await fakeJira.contractViolations(), 'fake-jira Cloud traffic must match Atlassian\'s OpenAPI spec').toEqual([]);
    },
});
