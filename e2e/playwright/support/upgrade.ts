// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

/* eslint-disable no-process-env, no-console */

// Helpers for the upgrade run (E2E_UPGRADE_FROM, see the README's "Upgrade tests"). The seed, apply and verify
// projects run in separate worker processes, so they hand data over through a state file in results/upgrade/.

import {execFileSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';

import type {Client4} from '@mattermost/client';
import {expect} from '@playwright/test';

import {pluginId} from './constants';

const repo = 'mattermost/mattermost-plugin-jira';
const e2eDir = path.join(__dirname, '..');
const upgradeDir = path.join(e2eDir, 'results', 'upgrade');
const stateFile = path.join(upgradeDir, 'upgrade-state.json');

export function upgradeFrom(): string | undefined {
    return process.env.E2E_UPGRADE_FROM?.trim() || undefined;
}

export type PluginManifest = {id: string; version: string; min_server_version?: string};
export type BaseRelease = {tag: string; bundlePath: string; manifest: PluginManifest};

type SeededUser = {id: string; username: string; password: string};
type SeededChannel = {id: string; name: string};

/** What the seed created on the base release. */
export type UpgradeState = {
    baseTag: string;
    baseVersion: string;
    team: {id: string; name: string};

    /** Plugin settings the seed changed from their defaults, as the admin entered them. */
    settings: Record<string, unknown>;

    /** Whether the base release saved settings under Go field names (EncryptionKey), as releases before v5.0.0 do. */
    legacyConfigKeys: boolean;

    /** SHA-256 of the Secret and EncryptionKey the base release generated, read unmasked through mmctl. */
    secretHash: string;
    encryptionKeyHash: string;

    /** Jira Data Center instance (OAuth 1.0a) and the user connected to it. */
    dc: {instanceId: string; user: SeededUser; channel: SeededChannel; subscriptionId: string};

    /** Jira Cloud OAuth 2.0 instance and the user connected to it. */
    cloud: {
        instanceId: string;
        user: SeededUser;
        channel: SeededChannel;

        /** Assignee changes for tasks of one Atlassian team: needs team_field_keys. */
        teamSubscriptionId: string;

        /** The same assignee changes without the team filter, in a channel of its own. */
        allAssignees: {channel: SeededChannel; subscriptionId: string};

        /** New comments on bugs: their webhooks are expanded with the Admin API Token. */
        commentSubscriptionId: string;
        templateId: string;
    };

    /** Plugin KV values as the base release stored them, by key, for values the upgrade must not change. */
    kv: Record<string, string>;

};

type Semver = {major: number; minor: number; patch: number; prerelease: string[]};

/** Parses `[v]X.Y.Z[-pre][+build]`; build metadata is dropped, as semver precedence ignores it. */
export function parseVersion(version: string): Semver {
    const match = version.trim().match(/^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/);
    if (!match) {
        throw new Error(`"${version}" is not a semantic version`);
    }
    return {major: Number(match[1]), minor: Number(match[2]), patch: Number(match[3]), prerelease: match[4] ? match[4].split('.') : []};
}

/** Orders by semver precedence: 5.1.0-rc1 < 5.1.0 = 5.1.0+abc123 < 5.1.1. */
export function compareVersions(a: string, b: string): number {
    const [x, y] = [parseVersion(a), parseVersion(b)];
    for (const key of ['major', 'minor', 'patch'] as const) {
        if (x[key] !== y[key]) {
            return Math.sign(x[key] - y[key]);
        }
    }
    if (!x.prerelease.length || !y.prerelease.length) {
        return Math.sign(y.prerelease.length - x.prerelease.length);
    }
    for (let i = 0; i < Math.max(x.prerelease.length, y.prerelease.length); i++) {
        const [p, q] = [x.prerelease[i], y.prerelease[i]];
        if (p === undefined || q === undefined) {
            return p === undefined ? -1 : 1;
        }
        const [pn, qn] = [(/^\d+$/).test(p), (/^\d+$/).test(q)];
        if (pn && qn && Number(p) !== Number(q)) {
            return Math.sign(Number(p) - Number(q));
        }
        if (pn !== qn) {
            return pn ? -1 : 1;
        }
        if (p !== q) {
            return p < q ? -1 : 1;
        }
    }
    return 0;
}

/** Reads plugin.json from a bundle. Release bundles prefix their entries with "./", make dist does not. */
export function bundleManifest(bundlePath: string): PluginManifest {
    const entries = execFileSync('tar', ['-tzf', bundlePath], {encoding: 'utf8'}).split('\n');
    const entry = entries.map((e) => e.trim()).find((name) => (/^(\.\/)?[^/]+\/plugin\.json$/).test(name));
    if (!entry) {
        throw new Error(`No plugin.json in ${bundlePath}`);
    }
    return JSON.parse(execFileSync('tar', ['-xzOf', bundlePath, entry], {encoding: 'utf8'}));
}

function githubToken(): string {
    const token = process.env.GH_TOKEN || process.env.GITHUB_TOKEN;
    if (token) {
        return token;
    }
    try {
        return execFileSync('gh', ['auth', 'token'], {encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore']}).trim();
    } catch {
        // The repository is public: unauthenticated requests work, with a lower rate limit.
        return '';
    }
}

type GithubAsset = {name: string; browser_download_url: string};
type GithubRelease = {tag_name: string; draft: boolean; prerelease: boolean; assets: GithubAsset[]};

async function githubGet<T>(apiPath: string, token: string): Promise<T> {
    const res = await fetch(`https://api.github.com${apiPath}`, {
        headers: {Accept: 'application/vnd.github+json', ...(token ? {Authorization: `Bearer ${token}`} : {})},
    });
    if (!res.ok) {
        throw new Error(`GitHub GET ${apiPath} failed (${res.status}): ${await res.text()}`);
    }
    return res.json() as Promise<T>;
}

async function listReleases(token: string): Promise<GithubRelease[]> {
    const releases: GithubRelease[] = [];
    for (let page = 1; page <= 10; page++) {
        const batch = await githubGet<GithubRelease[]>(`/repos/${repo}/releases?per_page=100&page=${page}`, token);
        releases.push(...batch);
        if (batch.length < 100) {
            break;
        }
    }
    return releases;
}

/**
 * `latest` is the newest published, non-prerelease release with the build's major version that is not newer than the
 * build: the release a customer on this line upgrades from. Not GitHub's "Latest" flag, which can point at a patch
 * release on a maintenance branch (v5.1.1 while master builds 5.1.0+hash) or at another major. An explicit tag may be
 * any published release not newer than the build, including an older major: Mattermost 12.0 ships Jira v4.8.0
 * prepackaged, so v4.8.0 → 5.x is a real upgrade path.
 */
async function resolveRelease(spec: string, buildVersion: string, token: string): Promise<GithubRelease> {
    const build = parseVersion(buildVersion);
    const notNewer = (tag: string) => {
        try {
            return compareVersions(tag, buildVersion) <= 0;
        } catch {
            return false;
        }
    };
    const fits = (tag: string) => notNewer(tag) && parseVersion(tag).major === build.major;

    if (spec === 'latest') {
        const candidates = (await listReleases(token)).
            filter((r) => !r.draft && !r.prerelease && fits(r.tag_name) && parseVersion(r.tag_name).prerelease.length === 0).
            sort((a, b) => compareVersions(b.tag_name, a.tag_name));
        if (!candidates.length) {
            throw new Error(`No published ${build.major}.x release at or below build ${buildVersion}. Set E2E_UPGRADE_FROM to a release tag.`);
        }
        return candidates[0];
    }

    const tag = spec.startsWith('v') ? spec : `v${spec}`;
    parseVersion(tag);
    if (!notNewer(tag)) {
        throw new Error(`E2E_UPGRADE_FROM=${spec} must be a release at or below build ${buildVersion}.`);
    }
    return githubGet<GithubRelease>(`/repos/${repo}/releases/tags/${tag}`, token);
}

/** The test server runs linux/amd64; releases also ship darwin, windows, arm64 and a universal bundle. */
function pickAsset(release: GithubRelease): GithubAsset {
    const asset = release.assets.find((a) => a.name.endsWith('-linux-amd64.tar.gz')) ??
        release.assets.find((a) => a.name === `mattermost-plugin-jira-${release.tag_name}.tar.gz`);
    if (!asset) {
        throw new Error(`Release ${release.tag_name} has no linux-amd64 or universal plugin bundle`);
    }
    return asset;
}

/** Downloads into the ignored results/upgrade/, reusing an earlier download. */
async function download(asset: GithubAsset): Promise<string> {
    const target = path.join(upgradeDir, asset.name);
    if (fs.existsSync(target) && fs.statSync(target).size > 0) {
        return target;
    }
    const res = await fetch(asset.browser_download_url);
    if (!res.ok) {
        throw new Error(`Downloading ${asset.name} failed (${res.status})`);
    }
    fs.mkdirSync(upgradeDir, {recursive: true});
    fs.writeFileSync(target, Buffer.from(await res.arrayBuffer()));
    return target;
}

function versionParts(version: string): number[] {
    return (version.match(/\d+/g) ?? []).slice(0, 3).map(Number);
}

/**
 * Resolves E2E_UPGRADE_FROM against the build under test, downloads that release's bundle and checks it can run on
 * the test server (fails instead of picking another release).
 */
export async function fetchBaseRelease(adminClient: Client4, spec: string, buildVersion: string): Promise<BaseRelease> {
    const release = await resolveRelease(spec, buildVersion, githubToken());
    const bundlePath = await download(pickAsset(release));
    const manifest = bundleManifest(bundlePath);
    if (manifest.id !== pluginId) {
        throw new Error(`${bundlePath} is plugin ${manifest.id}, not ${pluginId}`);
    }

    const server = versionParts((await adminClient.getClientConfig()).Version ?? '');
    const min = versionParts(manifest.min_server_version ?? '0.0.0');
    const differs = min.findIndex((part, i) => part !== (server[i] ?? 0));
    if (differs !== -1 && (server[differs] ?? 0) < min[differs]) {
        throw new Error(`${release.tag_name} needs Mattermost ${manifest.min_server_version}, but the test server runs ${server.join('.')}. ` +
            'Pin E2E_UPGRADE_FROM to a release that supports it, or set MM_IMAGE to a newer server.');
    }
    return {tag: release.tag_name, bundlePath, manifest};
}

export async function runningPluginVersion(adminClient: Client4): Promise<string | undefined> {
    const statuses = await adminClient.getPluginStatuses();
    return statuses.find((s) => s.plugin_id === pluginId && s.state === 2)?.version;
}

/**
 * Uploads a bundle over whatever version is installed (as an admin upgrading in the System Console), enables it and
 * waits until that version is the one running. Leaves the plugin settings alone.
 */
export async function installPluginBundle(adminClient: Client4, bundlePath: string, expectedVersion: string) {
    const data = fs.readFileSync(bundlePath);
    const file = new File([data], path.basename(bundlePath), {type: 'application/gzip'});
    await adminClient.uploadPlugin(file as unknown as globalThis.File, true);
    await adminClient.enablePlugin(pluginId);
    await expect.poll(() => runningPluginVersion(adminClient), {
        message: `plugin ${pluginId} ${expectedVersion} should be running`,
        timeout: 60_000,
    }).toBe(expectedVersion);
}

// COMPOSE_PROJECT_NAME and COMPOSE_FILE come from the environment, as for `docker compose up`.
function compose(args: string[]): string {
    return execFileSync('docker', ['compose', ...args], {
        cwd: e2eDir,
        encoding: 'utf8',
        maxBuffer: 64 * 1024 * 1024,
        stdio: ['ignore', 'pipe', 'pipe'],
    });
}

/** The plugin's settings as stored, with secrets unmasked (the REST API masks them), read through mmctl local mode. */
export function storedPluginSettings(): Record<string, unknown> {
    const out = compose(['exec', '-T', 'mattermost', '/mattermost/bin/mmctl', '--local', '--json', 'config', 'get', 'PluginSettings.Plugins']);
    return (JSON.parse(out) as Record<string, Record<string, unknown>>)[pluginId] ?? {};
}

/**
 * Error-level server log lines about the plugin since `since` (an ISO time): its own errors (e.g. a failed migration)
 * and the server's about it (e.g. a failed activation). Read from the compose stack's container logs (JSON lines).
 * With `installedVersion`, only from the server's "Installing extracted plugin" line for that version on.
 */
export function pluginErrorsSince(since: string, installedVersion?: string): string[] {
    const logs = pluginLogsSince(since);

    // Errors the replaced version logged while shutting down aren't the new version's.
    const installed = logs.findIndex((entry) => entry.msg === 'Installing extracted plugin' && entry.version === installedVersion);
    return logs.slice(Math.max(installed, 0)).
        filter((entry) => ['error', 'critical', 'fatal'].includes(String(entry.level))).
        map((entry) => JSON.stringify(entry));
}

/** The server's JSON log entries about the plugin since `since` (an ISO time). */
export function pluginLogsSince(since: string): Array<Record<string, unknown>> {
    const logs = compose(['logs', '--no-color', '--no-log-prefix', '--since', since, 'mattermost']);
    return logs.split('\n').flatMap((line) => {
        if (!line.startsWith('{') || !line.includes(pluginId)) {
            return [];
        }
        try {
            const entry = JSON.parse(line) as Record<string, unknown>;
            return entry.plugin_id === pluginId ? [entry] : [];
        } catch {
            return [];
        }
    });
}

/**
 * A stored plugin setting by its name in any casing, preferring the lowercase key as the plugin does. Releases before
 * v5.0.0 save their settings under Go field names (EncryptionKey), the System Console under lowercase ones.
 */
export function storedSetting(settings: Record<string, unknown>, key: string): unknown {
    const lower = key.toLowerCase();
    if (lower in settings) {
        return settings[lower];
    }
    return Object.entries(settings).find(([name]) => name.toLowerCase() === lower)?.[1];
}

/** Identifies a secret in the state file without writing the secret itself. */
export function secretHash(value: unknown): string {
    return createHash('sha256').update(String(value)).digest('hex');
}

export function writeUpgradeState(state: UpgradeState) {
    fs.mkdirSync(upgradeDir, {recursive: true});
    fs.writeFileSync(stateFile, `${JSON.stringify(state, null, 2)}\n`);
}

export function readUpgradeState(): UpgradeState {
    if (!fs.existsSync(stateFile)) {
        throw new Error(`${stateFile} is missing. The upgrade-seed project writes it, so run with E2E_UPGRADE_FROM set.`);
    }
    return JSON.parse(fs.readFileSync(stateFile, 'utf8'));
}

export function readUpgradeStateIfAny(): UpgradeState | undefined {
    return fs.existsSync(stateFile) ? readUpgradeState() : undefined;
}

export function removeUpgradeState() {
    fs.rmSync(stateFile, {force: true});
}
