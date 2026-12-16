// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import fs from 'node:fs/promises';
import path from 'node:path';

import type {Client4} from '@mattermost/client';

import {encryptionKey, pluginDistDir, pluginId, webhookSecret} from './constants';

// The fake suite needs the bundle from `make e2e-dist`; the real-Jira lane needs a release build from `make dist`.
export type BundleKind = 'e2e' | 'release';

export async function findPluginBundle(kind: BundleKind): Promise<string> {
    const dir = kind === 'e2e' ? path.join(pluginDistDir, 'e2e') : pluginDistDir;
    const suffix = kind === 'e2e' ? '-e2e.tar.gz' : '.tar.gz';
    const files = await fs.readdir(dir).catch(() => [] as string[]);
    const bundles = await Promise.all(
        files.
            filter((name) => name.startsWith(`${pluginId}-`) && name.endsWith(suffix)).
            map(async (name) => {
                const fullPath = path.join(dir, name);
                return {fullPath, mtime: (await fs.stat(fullPath)).mtimeMs};
            }),
    );
    if (!bundles.length) {
        throw new Error(`No ${pluginId} bundle found in ${dir}; run \`make ${kind === 'e2e' ? 'e2e-dist' : 'dist'}\` first`);
    }
    return bundles.sort((a, b) => b.mtime - a.mtime)[0].fullPath;
}

export async function installPlugin(adminClient: Client4, kind: BundleKind, pluginSettings: Record<string, unknown> = {}) {
    const bundlePath = await findPluginBundle(kind);
    const data = await fs.readFile(bundlePath);
    const file = new File([data], path.basename(bundlePath), {type: 'application/gzip'});

    await adminClient.uploadPlugin(file as unknown as globalThis.File, true);
    await configureServer(adminClient, pluginSettings);
    await adminClient.enablePlugin(pluginId);
    await waitForPluginRunning(adminClient);
}

async function configureServer(adminClient: Client4, pluginSettings: Record<string, unknown>) {
    await configureServerForTests(adminClient);
    await patchPluginSettings(adminClient, {
        enablejiraui: true,
        enableautocomplete: true,
        secret: webhookSecret,
        encryptionkey: encryptionKey,
        ...pluginSettings,
    });
}

// Server settings the suite needs, apart from the plugin's.
export async function configureServerForTests(adminClient: Client4) {
    await adminClient.patchConfig({
        ServiceSettings: {EnableTutorial: false, EnableOnboardingFlow: false},

        // playwright-lib's random users use a short password that only passes these relaxed rules.
        PasswordSettings: {MinimumLength: 5, Lowercase: false, Number: false, Uppercase: false, Symbol: false},
    });
}

// Returns the plugin's settings from before the patch. Masked secrets in them are restored by the server when patched back.
export async function patchPluginSettings(adminClient: Client4, pluginSettings: Record<string, unknown>) {
    const config = await adminClient.getConfig();
    const previous = config.PluginSettings.Plugins[pluginId] ?? {};
    await adminClient.patchConfig({
        PluginSettings: {
            Plugins: {
                ...config.PluginSettings.Plugins,
                [pluginId]: {...previous, ...pluginSettings},
            },
        },
    });
    return previous;
}

export async function waitForPluginRunning(adminClient: Client4, timeoutMs = 60_000) {
    const deadline = Date.now() + timeoutMs;
    let lastState = 'unknown';
    while (Date.now() < deadline) {
        const statuses = await adminClient.getPluginStatuses();
        const status = statuses.find((s) => s.plugin_id === pluginId);
        if (status?.state === 2) {
            return;
        }
        lastState = status ? `state=${status.state}` : 'not installed';
        await new Promise((r) => setTimeout(r, 500));
    }
    throw new Error(`Plugin ${pluginId} did not reach Running: ${lastState}`);
}
