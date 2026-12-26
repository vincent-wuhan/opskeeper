# OpsKeeper ↔ Paperclip integration runbook

Operator runbook for the self-hosted Paperclip instance that mirrors OpsKeeper
incidents through the read-only `plugin-opskeeper-sync` plugin, and for the
OpsKeeper-side endpoint that feeds it.

This complements `deploy/opskeeper-rollback-runbook.md` (which covers a failed
OpsKeeper release). Read this when you need to configure, recover, disable, or
upgrade the Paperclip integration.

## 0. Topology

```
browser ──TLS──▶ nginx (agentteams-https)
                  │  business.yueming.xin  → 127.0.0.1:3100
                  ▼
             paperclip-server (ghcr.io/paperclipai/paperclip:latest, 127.0.0.1:3100)
               │  plugin worker: paperclip.opskeeper-sync, poll */1 * * * *
               │  http.fetch → https://opskeeper.yueming.xin/api/v1/paperclip/incidents
               ▼
             opskeeper (opskeeper:vYYYY.MM.DD, :28080)   ← read-only mirror endpoints
             paperclip-db (postgres:17-alpine)             ← paperclip state only
```

The mirror is one-way and read-only by design: Paperclip is the collaboration
surface, OpsKeeper is the source of truth for incidents, approvals, remediation,
and audit.

### Files on the host (paths used by the reference deployment)

| Path | What |
|---|---|
| `/opt/paperclip/docker-compose.yml` | paperclip-db + paperclip-server, ports/mounts/limits, `opnet` external network |
| `/opt/paperclip/.env` | `BETTER_AUTH_SECRET` (chmod 600) |
| `/opt/paperclip/plugins/plugin-opskeeper-sync/` | the plugin bundle (dist + dereferenced SDK), mounted at `/opt/paperclip-plugins:ro` |
| `/opt/opskeeper/agentteams-https-persistent-fixed/nginx.conf` | the nginx vhost (`server_name business.yueming.xin` → `127.0.0.1:3100`) |
| `/opt/opskeeper/agentteams-https-persistent/business.yueming.xin.{crt,key}` | LE certificate, bind-mounted into `agentteams-https` |
| `/opt/opskeeper/docker-compose.json` | OpsKeeper compose — carries `OPSKEEPER_PUBLIC_URL` and `OPSKEEPER_PAPERCLIP_TOKEN` |
| `~/.acme.sh/deploy-paperclip.sh` | acme.sh renewal hook (copies certs + reloads nginx) |

The OpsKeeper image (`deploy/Dockerfile.opskeeper`) does NOT contain any Paperclip
code: the Paperclip integration is an admin API consumer plus one GET-only adapter
in the manager (`core/manager/server/alert/paperclip/`).

## 1. Configuration

### 1.1 OpsKeeper side (required)

Both environment variables must be set on the OpsKeeper manager container:

| Variable | Purpose | Notes |
|---|---|---|
| `OPSKEEPER_PUBLIC_URL` | Console origin used to build `opskeeperUrl` links in the mirror payload | If missing or empty, `paperclip.NewHandler` **fails closed and returns nil — the route is never registered (404)**. |
| `OPSKEEPER_PAPERCLIP_TOKEN` | Static bearer token for the read-only mirror endpoints (`pcp_…`) | Path-exact matching: only `GET /api/v1/paperclip/incidents` and `/api/v1/paperclip/incidents/<digits>`. Empty token closes the route. |

Auth rules the adapter enforces (do not "fix" these):

- The token is compared in constant time; any other `Bearer` is verified as a
  normal JWT and must be an admin — a viewer JWT is rejected 403.
- Only `GET` is accepted; annotate the token as read-only and rotate it on the
  same schedule as other service credentials.
- JSON body of a rejection is `{"code":"forbidden","error":"forbidden"}` (403) or
  `{"code":"unauthorized",...}` (401).

### 1.2 Paperclip side

`/opt/paperclip/docker-compose.yml` (excerpt):

```yaml
services:
  db:
    image: postgres:17-alpine
    # no host port: reachable only on the compose network
  server:
    image: ghcr.io/paperclipai/paperclip:latest
    ports: ["127.0.0.1:3100:3100"]        # nginx is the only public entry
    environment:
      PAPERCLIP_DEPLOYMENT_MODE: "authenticated"
      PAPERCLIP_DEPLOYMENT_EXPOSURE: "private"
      PAPERCLIP_PUBLIC_URL: "https://business.yueming.xin"
      BETTER_AUTH_SECRET: "${BETTER_AUTH_SECRET:?...}"
    volumes:
      - paperclip-data:/paperclip
      - /opt/paperclip/plugins:/opt/paperclip-plugins:ro
    networks: [default, opnet]            # opnet = opskeeper_opnet (external)
```

`opnet` (external name `opskeeper_opnet`) is what lets the worker resolve
`opskeeper:8080`; it is optional if you configure the public URL instead — but
see §4.3: the Paperclip host **blocks private IPs** in `http.fetch`, so the
plugin base URL must be a hostname that resolves to a public address.

### 1.3 Plugin instance configuration

One config row per Paperclip company. Create the company first (`POST
/api/companies`), then push the plugin config:

`POST /api/plugins/<pluginId>/config`

```json
{
  "companyId": "<companyId>",
  "configJson": {
    "opskeeperBaseUrl": "https://opskeeper.yueming.xin/api/v1/paperclip",
    "opskeeperTokenRef": { "type": "secret_ref", "secretId": "<secretId>" },
    "requestTimeoutMs": 10000
  }
}
```

- `opskeeperBaseUrl` **must include the `/api/v1/paperclip` suffix** — the plugin
  client appends `/incidents` (so the full path is `/api/v1/paperclip/incidents`).
- `opskeeperTokenRef` is a `secret_ref` to a company secret holding the same
  `pcp_…` value as `OPSKEEPER_PAPERCLIP_TOKEN` (create with `POST
  /api/companies/<companyId>/secrets` — body field is `name`, not `key`; rotate
  with `POST /api/secrets/<secretId>/rotate`).
- `allowInsecureHttp` exists but keep it `false` (it only exists for local dev).
- `POST /api/plugins/<pluginId>/config/test` with the same body checks validity
  without saving.

All mutating calls need a browser session cookie **and** an `Origin` header that
matches the Host or `PAPERCLIP_PUBLIC_URL` (CSRF guard) — an API call without it
gets `403 Board mutation requires trusted browser origin`.

### 1.4 First admin and token rotation

- Paperclip's **first admin** is claimed by a signed-in browser session:
  `POST /api/bootstrap/claim` (enabled only when mode=authenticated and
  exposure=private). Do this before any other user signs up; it is one-shot.
- Rotate the OpsKeeper mirror token: change `OPSKEEPER_PAPERCLIP_TOKEN` on the
  OpsKeeper compose → `up -d opskeeper` → `POST /api/secrets/<secretId>/rotate`
  with the new value → restart `paperclip-server`.
- Rotate `BETTER_AUTH_SECRET` invalidates Paperclip sessions (everyone signs in
  again) — usually you pair this with a server recreate.

## 2. Verification checklist

On the production host:

```bash
# 1. containers up
docker ps --format '{{.Names}} {{.Status}}' | grep -E '^paperclip|^opskeeper '
# 2. Paperclip API + UI over TLS
curl -s https://business.yueming.xin/api/health        # {"status":"ok",...}
# 3. OpsKeeper mirror endpoint: no token → 401, pcp token → 200 JSON
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:28080/api/v1/paperclip/incidents
curl -s -H "Authorization: Bearer $OPSKEEPER_PAPERCLIP_TOKEN" \
  https://opskeeper.yueming.xin/api/v1/paperclip/incidents | head -c 200
# 4. plugin status via the Paperclip API (with a signed-in cookie)
curl -s http://127.0.0.1:3100/api/plugins/<pluginId>/health
# 5. sync job outcomes (postgres)
docker exec paperclip-db psql -U paperclip -d paperclip -tAc \
  "select status, count(*) from plugin_job_runs group by status"
```

Expected: the sync job runs once a minute and every row is `succeeded`.

## 3. Install the plugin from scratch

```bash
# 1. build the fork's plugin bundle (dist included) and dereference the SDK
cp -RL <paperclip-fork>/packages/plugins/plugin-opskeeper-sync /opt/paperclip/plugins/
chmod -R a+rX /opt/paperclip/plugins

# 2. compose already bind-mounts /opt/paperclip/plugins at /opt/paperclip-plugins:ro
docker compose -f /opt/paperclip/docker-compose.yml up -d server

# 3. sign in (cookie) + install by local path
curl -s -c /tmp/pc.jar -X POST http://127.0.0.1:3100/api/auth/sign-in/email \
  -H 'Content-Type: application/json' \
  -d '{"email":"<admin>","password":"<password>"}'
curl -s -b /tmp/pc.jar -H 'Origin: http://127.0.0.1:3100' \
  -X POST http://127.0.0.1:3100/api/plugins/install \
  -H 'Content-Type: application/json' \
  -d '{"packageName":"/opt/paperclip-plugins/plugin-opskeeper-sync","isLocalPath":true}'
```

Then push the config from §1.3 and restart the server so the worker picks it up.

## 4. Sync recovery — failure modes seen in practice

| Symptom (in `docker logs paperclip-server` or `plugin_job_runs.error`) | Cause | Fix |
|---|---|---|
| `OpsKeeper 404` / job fails with HTML `<!doctype ...` | `OPSKEEPER_PUBLIC_URL` unset on the OpsKeeper manager → the Paperclip handler is nil and the route is not registered | set `OPSKEEPER_PUBLIC_URL` in `/opt/opskeeper/docker-compose.json`, `up -d opskeeper` |
| `OpsKeeper 403: {"code":"forbidden",...}` | the secret holds a viewer JWT instead of the `pcp_…` static token | rotate the company secret to the `OPSKEEPER_PAPERCLIP_TOKEN` value, restart server |
| `Unexpected token '<'` | plugin `opskeeperBaseUrl` is missing the `/api/v1/paperclip` suffix — the request hit the SPA HTML | fix config (§1.3), restart server |
| `All resolved IPs for … are in private/reserved ranges` | plugin `http.fetch` is SSRF-guarded: private-range targets are always refused, no env switch | use a public hostname (e.g. `https://opskeeper.yueming.xin/api/v1/paperclip`) — do NOT point at `opskeeper:8080` / `127.0.0.1` |
| `connect ECONNREFUSED …:443` for one tick | transient during an OpsKeeper restart/rollout | wait one tick (self-heals); if it persists, check `opskeeper` health and nginx |
| job stuck `running` | worker crashed / server restarting | `docker compose restart server`; plugin re-enables on boot |
| `plugin status: disabled` | someone disabled it, or install validation failed | check `/api/plugins/<id>/health`, then `POST /api/plugins/<id>/enable` (only allowed from `disabled`/`error`) |

After any config change, restart the server (`docker compose restart server`)
so the worker reloads the instance config — the config API persists the row
but the running worker keeps the old values until reload.

## 5. Disable and rollback

- **Pause the mirror** (least invasive): `POST /api/plugins/<id>/disable` — the
  worker stops and no further sync runs; the state in Paperclip remains as-is.
- **Remove the plugin**: delete the plugin via the Paperclip UI/API, then remove
  `/opt/paperclip/plugins/plugin-opskeeper-sync` if you also want the bundle gone.
- **Full rollback of the Paperclip integration**:
  1. stop the plugin (disable), so no worker hits OpsKeeper;
  2. restore `/opt/opskeeper/docker-compose.json.bak-*` to drop
     `OPSKEEPER_PUBLIC_URL`/token changes if those were made for the integration;
  3. optionally remove the `business.yueming.xin` nginx vhost block (back up the
     file first) and stop the paperclip containers: `docker compose -f
     /opt/paperclip/docker-compose.yml down`;
  4. OpsKeeper itself is untouched by any of the above — the mirror endpoints are
     additive, read-only, and gated by `OPSKEEPER_PAPERCLIP_TOKEN`.
- **Caution on the nginx config**: `nginx.conf` is a **single-file bind mount**.
  Editing it in place with an editor that replaces the file (write-to-temp +
  rename, e.g. `python open(...,"w")` or most editors) detaches the mount's
  inode and the container keeps seeing the OLD file. Either write in place
  (`cat new.conf > /opt/.../nginx.conf`) and reload, or recreate the container
  (`docker compose -f /opt/opskeeper/docker-compose.json up -d nginx`).
  The same applies to the certificate files mounted into the container.

## 6. Upgrading the upstream Paperclip image

The plugin API is pinned to `@paperclipai/plugin-sdk` 1.0.0 / manifest
`apiVersion: 1`. After a Paperclip image bump:

1. `docker pull ghcr.io/paperclipai/paperclip:latest` (or pin a specific
   tag; record the digest you deployed).
2. Compare `PAPERCLIP_PUBLIC_URL`/plugin config compatibility; the manifest
   schema and capability names the plugin declares (`companies.read`,
   `jobs.schedule`, `http.outbound`, `secrets.read-ref`, `plugin.state.read`,
   `plugin.state.write`, `agent.tools.register`, `ui.dashboardWidget.register`)
   were still present upstream at the time of writing — re-check if the upgrade
   is a major jump.
3. `docker compose -f /opt/paperclip/docker-compose.yml up -d` (db schema
   migrations run on boot; back up the `pgdata` volume first).
4. Verify with §2 — the plugin worker restarts and re-registers its three
   tools (`opskeeper_incident_lookup`, `opskeeper_incident_detail`,
   `opskeeper_sync_state`) and the dashboard widget.
5. Rollback: change the image back to the previous digest/tag, `up -d`, re-run
   §2.

The certificate for `business.yueming.xin` renews automatically via acme.sh
(`deploy-paperclip.sh`), writes the files under
`/opt/opskeeper/agentteams-https-persistent/` (bind-mounted) and reloads nginx.

## 7. Approval bridge (not implemented)

`approvalBridgeEnabled` is not implemented and not exposed (task 3.8 of
`openspec/changes/opskeeper-paperclip-feasibility` is open). There are no
approval-error paths to operate: Paperclip has **no** approve/reject/silence/
repair capability; the mirror is strictly read-only. Do not grant the token any
write scope — the adapter only serves GET.
