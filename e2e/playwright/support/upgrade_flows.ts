// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// Plugin flows the upgrade specs drive on both the base release and the new build: the plugin's HTTP API as the
// webapp calls it, Jira webhooks, and the posts they produce.

import type {Client4} from '@mattermost/client';
import type {Post} from '@mattermost/types/posts';
import type {Page} from '@playwright/test';
import {expect} from '@playwright/test';

import {fakeIssues, fakeProject, fakeTeam, fakeTeamField} from '../fake-jira/state';

import {fakeCloudSiteHost, fakeJiraControlURL, mattermostURL, pluginId} from './constants';
import {fakeJira} from './fake_jira';
import {instancePathSegment, loadWebhookFixture} from './jira';

export const taskType = '10001';
export const bugType = '10002';

export async function pluginAPI<T = unknown>(client: Client4, method: string, path: string, body?: unknown): Promise<T> {
    const res = await fetch(`${mattermostURL}/plugins/${pluginId}${path}`, {
        method,
        headers: {Authorization: `Bearer ${client.getToken()}`},
        body: body === undefined ? undefined : JSON.stringify(body),
    });
    expect(res.status, `${method} ${path}: ${await res.clone().text()}`).toBe(200);
    return res.json() as Promise<T>;
}

export type SubscriptionFilters = {
    events: string[];
    projects: string[];
    issue_types: string[];
    fields: Array<{key: string; inclusion: string; values: string[]}>;
};

export type ChannelSubscription = {id: string; channel_id: string; instance_id: string; name: string; filters: SubscriptionFilters};

export function channelSubscriptions(client: Client4, instanceId: string, channelId: string) {
    return pluginAPI<ChannelSubscription[]>(client, 'GET', `/api/v2/subscriptions/channel/${channelId}?${new URLSearchParams({instance_id: instanceId})}`);
}

export function subscriptionTemplates(client: Client4, instanceId: string, channelId: string) {
    const query = new URLSearchParams({instance_id: instanceId, channel_id: channelId, project_key: fakeProject.key});
    return pluginAPI<ChannelSubscription[]>(client, 'GET', `/api/v2/subscription-templates?${query}`);
}

export const teamFilter = {key: 'teamField', inclusion: 'include_any', values: [fakeTeam.id]};

export async function userInfo(client: Client4) {
    return pluginAPI<{is_connected: boolean; user?: {connected_instances?: Array<{InstanceID?: string; instance_id?: string}>}}>(client, 'GET', '/api/v2/userinfo');
}

// Subscription webhooks are queued and processed asynchronously.
export async function sendWebhook(instanceId: string, secret: string, payload: unknown) {
    const query = new URLSearchParams({secret});
    const res = await fetch(`${mattermostURL}/plugins/${pluginId}/instance/${instancePathSegment(instanceId)}/api/v2/webhook?${query}`, {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify(payload),
    });
    expect(res.status, await res.clone().text()).toBe(200);
}

// The fixtures belong to project TES; the issues are moved into fake-jira's project, and `marker` (in the summary)
// tells the posts of one delivery from another.

/** An assignee change on a Cloud task owned by the fake's Atlassian team. */
export async function teamAssigneeWebhook(marker: string) {
    const payload = JSON.parse(await loadWebhookFixture('webhook-issue-updated-assigned.json'));
    payload.issue.fields.project.key = fakeProject.key;
    payload.issue.fields.issuetype.id = taskType;
    payload.issue.fields.summary = marker;
    payload.issue.fields[fakeTeamField.id] = {id: fakeTeam.id, name: fakeTeam.name};
    return payload;
}

/** An assignee change on a Data Center task. */
export async function dcAssigneeWebhook(marker: string) {
    const payload = JSON.parse(await loadWebhookFixture('webhook-issue-updated-assigned-on-server.json'));
    payload.issue.fields.project.key = fakeProject.key;
    payload.issue.fields.issuetype.id = taskType;
    payload.issue.fields.summary = marker;
    return payload;
}

/**
 * A comment on fake-jira's first issue (a bug) by a Jira user nobody connected, so the plugin fetches the issue with
 * the Admin API Token. The posted comment text is `marker`.
 */
export async function commentWebhook(marker: string, commentId: string) {
    const payload = JSON.parse(await loadWebhookFixture('webhook-cloud-comment-created.json'));
    const [issue] = fakeIssues;
    payload.issue.id = issue.id;
    payload.issue.key = issue.key;
    payload.issue.fields.project.key = fakeProject.key;
    payload.comment.id = commentId;
    payload.comment.body = marker;
    return payload;
}

export async function channelPosts(client: Client4, channelId: string): Promise<Post[]> {
    const {posts} = await client.getPosts(channelId);
    return Object.values(posts).sort((a, b) => a.create_at - b.create_at);
}

export function postText(post: Post) {
    return JSON.stringify([post.message, post.props?.attachments]);
}

/** Waits for exactly one post containing `marker` in the channel and returns it. */
export async function expectOnePost(client: Client4, channelId: string, marker: string): Promise<Post> {
    await expect.poll(async () => (await channelPosts(client, channelId)).filter((p) => postText(p).includes(marker)).length, {
        message: `one post containing "${marker}"`,
    }).toBe(1);
    return (await channelPosts(client, channelId)).find((p) => postText(p).includes(marker))!;
}

/**
 * Asserts no post containing marker appears in the channel for settleMs. The plugin's webhook workers report no
 * completion per event, so a filtered-out event can only be shown absent by watching long enough for it to have been
 * processed; call this after a post from an event sent with it has appeared.
 */
export async function expectNoPostFor(client: Client4, channelId: string, marker: string, settleMs = 5000) {
    const deadline = Date.now() + settleMs;
    do {
        const posts = await channelPosts(client, channelId);
        expect(posts.filter((p) => postText(p).includes(marker)), `no post containing "${marker}"`).toEqual([]);
        await new Promise((resolve) => setTimeout(resolve, 500));
    } while (Date.now() < deadline);
}

/**
 * Released bundles send the browser to https://auth.atlassian.com/authorize (compiled in), which Chromium would load
 * from the real Atlassian. Playwright doesn't route redirect hops, so the plugin's own redirect (the connect request,
 * on Mattermost's origin) is answered with the same redirect pointed at fake-jira's /authorize, which sends the browser
 * back to Mattermost with an authorization code. The plugin then redeems the code server-side, at the compiled-in
 * https://auth.atlassian.com, which docker-compose.upgrade.yml resolves to its TLS gateway in front of fake-jira.
 */
export async function routeAtlassianAuthToFake(page: Page) {
    await page.route(`${mattermostURL}/plugins/${pluginId}/instance/*/user/connect`, async (route) => {
        const res = await route.fetch({maxRedirects: 0});
        const location = res.headers().location ?? '';
        const atlassianAuth = 'https://auth.atlassian.com/';
        if (!location.startsWith(atlassianAuth)) {
            await route.fulfill({response: res});
            return;
        }
        await route.fulfill({response: res, headers: {...res.headers(), location: `${fakeJiraControlURL}/${location.slice(atlassianAuth.length)}`}});
    });
}

/** Fails the test if the page requests anything from Atlassian's real hosts (fake-jira's site is e2e.atlassian.net). */
export function forbidRealAtlassian(page: Page) {
    const requested: string[] = [];
    page.on('request', (req) => {
        const {hostname} = new URL(req.url());
        if ((/(^|\.)atlassian\.(com|net)$/).test(hostname) && hostname !== fakeCloudSiteHost) {
            requested.push(req.url());
        }
    });
    return () => expect(requested, 'requests to real Atlassian hosts').toEqual([]);
}

export async function connectToInstance(page: Page, instanceId: string) {
    await page.goto(`${mattermostURL}/plugins/${pluginId}/instance/${instancePathSegment(instanceId)}/user/connect`);
    await expect(page.getByText(/connected to Jira/i).first()).toBeVisible();
}

/** The fake-jira journal from `since` (an earlier journal length) on. */
export async function journalSince(since: number) {
    return (await fakeJira.requests()).slice(since);
}

export async function journalMark() {
    return (await fakeJira.requests()).length;
}

/** Looks up an issue with the user's stored Jira connection, as the webapp's issue previews do. */
export function getIssueByKey(client: Client4, instanceId: string, issueKey: string) {
    return pluginAPI<{key: string; fields: {summary: string}}>(client, 'GET', `/api/v2/get-issue-by-key?${new URLSearchParams({instance_id: instanceId, issue_key: issueKey})}`);
}
