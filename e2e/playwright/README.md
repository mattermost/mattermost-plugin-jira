# Jira plugin Playwright tests

Hermetic E2E suite: Mattermost runs in Docker, Jira is replaced by `fake-jira/` (started by `global_setup.ts`).
No Jira account or secrets are needed.

```sh
make e2e-env-up     # Postgres + Mattermost on :8065
make e2e            # builds the E2E bundle (make e2e-dist), installs the plugin, runs the suite
make e2e-env-down
```

`make e2e-dist` compiles the Jira Cloud OAuth endpoints to point at fake-jira (the plugin logs a warning on activation)
and writes `dist/e2e/jira-<version>-e2e.tar.gz`, apart from release bundles. Never ship that bundle.

Useful overrides, set in the shell or in `e2e/playwright/.env` (copy `.env.example`; docker compose reads it too):

| Variable | Default | Purpose |
|---|---|---|
| `MM_IMAGE` | `mattermostdevelopment/mattermost-enterprise-edition:master` | Server image (runs as amd64, emulated on Apple Silicon) |
| `MM_PORT` | `8065` | Host port; must be the same for `e2e-env-up` and `e2e` |
| `JIRA_FLAVOR` | `cloud` | `cloud` (OAuth 2.0 3LO) or `server` (Data Center, OAuth 1.0a) |
| `FAKE_JIRA_PORT` | `8090` | Port fake-jira listens on |
| `PW_HEADLESS` | `true` | `false` to watch the browser |

## How Jira is faked

- The `setup` project installs one instance per run. Cloud goes through the real admin wizard against
  `http://e2e.atlassian.net:8090` with fake-jira acting as `auth.atlassian.com`/`api.atlassian.com`; server uses
  `/jira instance install server http://fake-jira:8090`. Mattermost resolves both hosts via `extra_hosts`, Chromium via
  `--host-resolver-rules`, so the OAuth redirects work.
- `fake-jira/server.ts` implements the endpoints the plugin calls. Unhandled routes return 404 and are logged as
  `[fake-jira] unhandled …` — add a route there when a new flow needs one.
- Tests drive it through `support/fake_jira.ts`: `reset()`, `requests()` (journal of every call the plugin made), and
  `fault(method, path, status)` for error paths.
- Inbound Jira webhooks replay the real payloads in `server/testdata/`; those tests are tagged `@synthetic-inbound`.
- Only `connect.spec.ts` drives the OAuth flow. Other specs connect users with `connectUserViaKV()`
  (`support/kv.ts`), which writes the plugin's connection records into Postgres — keep it in sync with `server/kv.go`.

## Keeping the fake honest

- Every Cloud REST request and response fake-jira handles is validated against Atlassian's published OpenAPI spec;
  the `jira` fixture fails the test on any violation, including Cloud routes not listed in
  `fake-jira/contract/operations.json`.
- New Cloud route: add it to `operations.json`, run `npm run contract:update`, commit `fake-jira/contract/specs/`.
- Nightly, `npm run contract:check` fails if Atlassian changed those operations upstream.
- Nightly (opt-in via repo variable `JIRA_REAL_CLOUD_ENABLED=true` and the secrets listed in `.env.example`, one admin
  and one regular user), `npm run test:real-cloud` checks fake-jira's payloads against a real Cloud site. Locally, copy
  `.env.example` to `.env`. Add a case
  to `real-cloud/parity.spec.ts` for each new fake GET route.

## Visual tests

`tests/visual.spec.ts` (`@visual`) screenshots the plugin's modals and posts and compares them with the PNGs in
`tests/__screenshots__/`. `npm run test:visual` starts a separate pinned stack plus a dockerized browser, so baselines
match on any machine and in CI (a non-blocking job). After an intended UI change, run
`npm run test:visual-update-snapshots`, look at the new PNGs, and commit them.

## Upgrade tests

With `E2E_UPGRADE_FROM` set, `npm test` runs only the upgrade projects: it installs a released bundle, seeds data
through that release's own flows, upgrades to `dist/e2e/`, and checks the data still works. Without it, nothing changes.

```sh
export COMPOSE_FILE=docker-compose.yml:docker-compose.upgrade.yml MM_IMAGE=mattermost/mattermost-enterprise-edition:release-12.0
docker compose up -d --wait
make -C ../.. e2e-dist
npm ci && npx playwright install --with-deps chromium   # --with-deps installs the system libraries on Linux
E2E_UPGRADE_FROM=latest npm test   # or v5.0.0
```

| Project | What it does |
|---|---|
| `upgrade-seed` | Wipes the plugin's KV and config, installs the base release, sets an Admin API Token, installs a Data Center and a Cloud OAuth 2.0 instance through the wizard, connects a user to each through the OAuth flows, creates subscriptions (one with a team filter) and a template, delivers webhooks, and snapshots the KV records into `results/upgrade/state.json` |
| `upgrade-apply` | Installs `dist/e2e/` over it and fails on any plugin error logged after the new version installs |
| `upgrade-verify` | `tests/upgrade/verify/`: secrets not regenerated, settings and the Admin API Token kept, KV records unchanged, users still connected (the Cloud user's token refreshes; the Connect migration marker is written and the user is not disconnected), subscriptions and team filters still deliver, comments still thread, `/jira view` works |
| `upgrade-cleanup` | Teardown of the seed: disables the plugin and wipes its KV and config. `E2E_UPGRADE_KEEP_DATA=1` keeps them for debugging |

- `latest` is the newest release of the build's major that is not newer than the build (a master build reports the
  last tag, so a newer maintenance tag is skipped). Any older tag, including an older major, can be named. CI runs
  `latest` and `v5.0.0`, the last release with Atlassian Connect, from `.github/workflows/e2e-upgrade.yml`: daily,
  on PRs touching stored data, and on demand. It is non-blocking. Bundles are downloaded from GitHub releases;
  set `GH_TOKEN` to avoid rate limits.
- Released bundles call `https://auth.atlassian.com` and `https://api.atlassian.com` directly. The compose override
  adds a TLS gateway with those names as network aliases, forwarding to fake-jira, and a throwaway CA that Mattermost
  trusts through `SSL_CERT_FILE`. The browser leg is handled by rewriting the plugin's `/user/connect` redirect to
  fake-jira, since Playwright cannot route redirect hops; a guard fails the test if the browser reaches a real
  Atlassian host.
- `make e2e-dist` compiles fake-jira's URL into the new build. If you change `FAKE_JIRA_PORT`, build with
  `E2E_FAKE_ATLASSIAN_URL=http://fake-jira:<port>`; `upgrade-apply` fails with a hint if they differ.
- The seed wipes the plugin's data. Run it against a stack of its own: set `COMPOSE_PROJECT_NAME`, `MM_PORT`,
  `FAKE_JIRA_PORT` and `PW_BROWSER_PORT` to values no other stack uses.
- Releases before v5.0.0 store most settings with PascalCase keys and keep the team field in memory; the specs allow
  for that. Upgrades from v4.8.x run only when named explicitly and are not part of CI.

## Gotchas

- The plugin rejects a `localhost` SiteURL, so everything uses `127.0.0.1`.
- The plugin blocks requests to private IPs unless the host is in `ServiceSettings.AllowedUntrustedInternalConnections`;
  `docker-compose.yml` sets it to `fake-jira e2e.atlassian.net`, so add any new fake hostname there too.
- Don't use `pw.initSetup()`: it resets server config and disables the plugin. Use the `jira` fixture instead.
