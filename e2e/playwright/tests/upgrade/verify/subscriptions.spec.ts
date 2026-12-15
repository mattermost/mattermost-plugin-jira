// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {fakeIssues, fakeTeamField} from '../../../fake-jira/state';
import {instanceKey, readKVJSON} from '../../../support/kv';
import {expect, test} from '../../../support/upgrade_fixture';
import {storedPluginSettings} from '../../../support/upgrade';
import {
    channelSubscriptions,
    commentWebhook,
    dcAssigneeWebhook,
    expectNoPostFor,
    expectOnePost,
    postText,
    sendWebhook,
    subscriptionTemplates,
    teamAssigneeWebhook,
} from '../../../support/upgrade_flows';

// Jira sends webhooks with the secret the admin configured it with, the one the base release generated
// (settings.spec.ts checks it is unchanged).
const webhookSecret = () => String(storedPluginSettings().secret);

/**
 * @objective Verify the channel subscriptions and the subscription template the base release stored are still listed with their filters
 *
 * @precondition
 * The upgrade-seed project created a Data Center subscription, three Cloud subscriptions in two channels and a Cloud template on the base release
 */
test('keeps the subscriptions and template', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state, dcClient, cloudClient} = upgrade;

    // * Verify the Data Center channel's subscription
    const dcSubscriptions = await channelSubscriptions(dcClient, state.dc.instanceId, state.dc.channel.id);
    expect(dcSubscriptions.map((s) => s.id)).toEqual([state.dc.subscriptionId]);

    // * Verify the Cloud channel's subscriptions, including the team filter
    const cloudSubscriptions = await channelSubscriptions(cloudClient, state.cloud.instanceId, state.cloud.channel.id);
    expect(cloudSubscriptions.map((s) => s.id).sort()).toEqual([state.cloud.teamSubscriptionId, state.cloud.commentSubscriptionId].sort());
    const team = cloudSubscriptions.find((s) => s.id === state.cloud.teamSubscriptionId);
    expect(team?.filters.fields).toEqual([expect.objectContaining({key: 'teamField'})]);
    const allAssignees = await channelSubscriptions(cloudClient, state.cloud.instanceId, state.cloud.allAssignees.channel.id);
    expect(allAssignees.map((s) => s.id)).toEqual([state.cloud.allAssignees.subscriptionId]);

    // * Verify the Cloud template
    const templates = await subscriptionTemplates(cloudClient, state.cloud.instanceId, state.cloud.channel.id);
    expect(templates.map((t) => t.id)).toContain(state.cloud.templateId);
});

/**
 * @objective Verify an event matching the base release's Data Center subscription is posted, with the subscription name the admin chose to show
 *
 * @precondition
 * The upgrade-seed project subscribed the Data Center channel to task assignee changes on the base release
 */
test('delivers Data Center events to the base release\'s subscription', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state, dcClient} = upgrade;

    // # Deliver a task assignee change from the Data Center instance
    await sendWebhook(state.dc.instanceId, webhookSecret(), await dcAssigneeWebhook('verify-dc-assignee'));

    // * Verify it is posted with the subscription's name (displaysubscriptionnameinnotifications)
    const post = await expectOnePost(dcClient, state.dc.channel.id, 'verify-dc-assignee');
    expect(postText(post)).toContain('Subscription: **Upgrade DC assignees**');
});

/**
 * @objective Verify the team filter of a Cloud subscription still matches after the upgrade, using the team field keys the base release stored (team_field_keys), which the new build loads on first use
 *
 * @precondition
 * The upgrade-seed project subscribed the Cloud channel to assignee changes of one Atlassian team's tasks on the base release
 */
test('filters Cloud events by team with the stored team field keys', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state, cloudClient} = upgrade;

    // # Deliver an assignee change for another team's task, then one for the subscribed team's task
    const otherTeam = await teamAssigneeWebhook('verify-other-team');
    otherTeam.issue.fields[fakeTeamField.id] = {id: 'b0a6e2bc-5f0e-4a8e-9a3e-0d1c2b3a4f5e', name: 'Other team'};
    await sendWebhook(state.cloud.instanceId, webhookSecret(), otherTeam);
    await sendWebhook(state.cloud.instanceId, webhookSecret(), await teamAssigneeWebhook('verify-team-assignee'));

    // * Verify the subscribed team's change is posted
    await expectOnePost(cloudClient, state.cloud.channel.id, 'verify-team-assignee');

    // # Wait for the other team's change in the channel subscribed without a team filter. The worker decides all
    //   matching channels before it posts to any, so by now the team filter has been evaluated for that event
    await expectOnePost(cloudClient, state.cloud.allAssignees.channel.id, 'verify-other-team');

    // * Verify the team-filtered channel doesn't get it, including from the rest of that worker's posting loop
    await expectNoPostFor(cloudClient, state.cloud.channel.id, 'verify-other-team', 2000);

    // * Verify the team field keys are stored
    expect(readKVJSON(instanceKey(state.cloud.instanceId, 'team_field_keys'))).toEqual([fakeTeamField.id]);
});

/**
 * @objective Verify a new comment on an issue is threaded under the post the base release created for that issue (ticket_post_id_ KV)
 *
 * @precondition
 * The upgrade-seed project delivered a comment on the issue to the Cloud channel's subscription on the base release
 */
test('threads new comments under the base release\'s post', {tag: '@upgrade'}, async ({upgrade}) => {
    const {state, cloudClient} = upgrade;
    const rootKey = `ticket_post_id_${fakeIssues[0].id}_channel_id_${state.cloud.channel.id}`;
    test.skip(!state.kv[rootKey], `${state.baseTag} didn't post the seeded comment (see seed.spec.ts), so there is no thread to continue`);
    const rootPostId = JSON.parse(state.kv[rootKey]) as string;

    // # Deliver another comment on the same issue
    await sendWebhook(state.cloud.instanceId, webhookSecret(), await commentWebhook('verify-thread-comment', '90003'));

    // * Verify it is posted as a reply to the base release's post
    const post = await expectOnePost(cloudClient, state.cloud.channel.id, 'verify-thread-comment');
    expect(post.root_id).toBe(rootPostId);
});
