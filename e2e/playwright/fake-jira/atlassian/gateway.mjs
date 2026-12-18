// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// TLS front for fake-jira as auth.atlassian.com and api.atlassian.com. Released plugin bundles have
// those URLs compiled in (only `make e2e-dist` builds can point them elsewhere), so the upgrade tests
// give the hosts to this container as network aliases and Mattermost trusts its throwaway CA.
// Every request is forwarded unchanged to fake-jira, which validates the gateway traffic against the
// contract like any other.

/* eslint-disable no-console */

import fs from 'node:fs';
import http from 'node:http';
import https from 'node:https';

const target = new URL(process.env.FAKE_JIRA_URL ?? 'http://fake-jira:8090');

const server = https.createServer({
    key: fs.readFileSync('/certs/gateway.key'),
    cert: fs.readFileSync('/certs/gateway.crt'),
}, (req, res) => {
    const upstream = http.request({
        hostname: target.hostname,
        port: target.port,
        method: req.method,
        path: req.url,
        headers: req.headers,
    }, (upstreamRes) => {
        res.writeHead(upstreamRes.statusCode ?? 502, upstreamRes.headers);
        upstreamRes.pipe(res);
    });
    upstream.on('error', (err) => {
        console.error(`[atlassian-gateway] ${req.method} ${req.url} failed: ${err.message}`);
        if (!res.headersSent) {
            res.writeHead(502, {'Content-Type': 'application/json'});
        }
        res.end(JSON.stringify({error: `fake-jira unreachable at ${target.origin}`}));
    });
    req.pipe(upstream);
});

// Health check for compose; plain HTTP so it needs no CA.
http.createServer((req, res) => res.writeHead(req.url === '/health' ? 200 : 404).end()).listen(8080);

server.listen(443, () => console.log(`[atlassian-gateway] forwarding :443 to ${target.origin}`));
