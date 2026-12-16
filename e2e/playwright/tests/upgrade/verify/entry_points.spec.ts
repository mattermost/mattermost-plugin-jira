// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {fakeIssues} from '../../../fake-jira/state';
import {pluginId} from '../../../support/constants';
import {submitMessage} from '../../../support/ui';
import {expect, test} from '../../../support/upgrade_fixture';

const [issue] = fakeIssues;

for (const flavor of ['dc', 'cloud'] as const) {
    /**
     * @objective Verify a user the base release connected can use the /jira slash command from the new build's webapp
     *
     * @precondition
     * The upgrade-seed project connected a user to each Jira instance on the base release
     */
    test(`shows an issue with /jira view for the ${flavor === 'dc' ? 'Data Center' : 'Cloud'} user`, {tag: '@upgrade'}, async ({pw, upgrade}) => {
        const {state} = upgrade;
        const seeded = state[flavor];

        // # Open the user's channel and wait for the webapp to load the user's Jira connection
        const user = await upgrade.adminClient.getUser(seeded.user.id);
        const {page, channelsPage} = await pw.testBrowser.login({...user, password: seeded.user.password});
        const userInfo = page.waitForResponse((res) => res.url().includes(`/plugins/${pluginId}/api/v2/userinfo`));
        await channelsPage.goto(state.team.name, seeded.channel.name);
        expect(await (await userInfo).json()).toMatchObject({is_connected: true});

        // # View an issue with the slash command
        await submitMessage(channelsPage, `/jira view ${issue.key}`);

        // * Verify the issue is shown
        const reply = (await channelsPage.centerView.getLastPost()).body;
        await expect(reply.getByRole('link', {name: `${issue.key}: ${issue.summary}`})).toBeVisible();
    });
}
