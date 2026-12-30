# Deploying Qwerty on Railway

This is the runbook for the production deployment of Qwerty (Emissary plus the Qwerty templates) on Railway, behind Cloudflare. Registration is closed, and it stays closed until the check in [Before opening registration](#before-opening-registration) passes.

## Where things live

This repo (Emissary) has no Railway files. It has `.docker/prod-dockerfile` and `docker-compose-production.yml`, which are the upstream generic production files, and the deployment does not use them. The Railway images are built from the `staging/` folder of the [qwertylicious](https://github.com/outlaw-dame/qwertylicious) repo:

| File (in qwertylicious) | What it does |
| --- | --- |
| `staging/App.Dockerfile` | Builds Emissary at a pinned commit, copies in the Qwerty template packages, runs as a non-root user. |
| `staging/app-start.sh` | Writes `/run/qwerty/config.json` from environment variables, starts Emissary, waits for the readiness probe. |
| `staging/app-health.sh` | The readiness probe, also available in the container as `bash /usr/local/bin/qwerty-health`. |
| `staging/Mongo.Dockerfile` | Pinned `mongo:8.0` image with the start script and init script. |
| `staging/mongo-start.sh`, `staging/mongo-init.js` | Start `mongod` with auth and a keyfile, initiate `rs0`, create the users. |
| `staging/owner-bootstrap.sh` | Creates the first owner account. |

`staging/Mongo.Dockerfile` is not in the emissary repo. It is in qwertylicious (`origin/main`, and in the older clones `qwertylicious-harden`, `qwertylicious-notread` and `qwertylicious-sse-fallback`). Anything below that comes from those files is marked "qwertylicious" so you know where to look when it changes.

The pinned Emissary commit is set in `staging/App.Dockerfile` in qwertylicious. At the time of writing, `origin/main` there pins `ab4ba7302258a1ba60f4885730ac644de2eb67f1`, which includes the `/app` reservation (commit `763f2198f`). An older pin, `cbf2c0c3`, does not include it. Check the pin of whatever you deploy before you trust the reserved-name check.

## Architecture

```
browser / fediverse peer
        |
   Cloudflare (proxied CNAME qwertysns.com -> 8lxjtwo7.up.railway.app)
        |
   Worker, route qwertysns.com/* (zone qwertysns.com)
        |
        +-- /            --> 302 redirect to /app/
        +-- /app, /app/*, and the two association files
        |       (/.well-known/apple-app-site-association, /.well-known/assetlinks.json)
        |       served from Worker static assets, with CSP headers
        |
        +-- every other path, passed through untouched --> Railway edge --> Emissary, port 8080
                                                    |
                                                    +--> MongoDB rs0 (Railway private network, port 27017)
```

- `qwertysns.com` is a proxied CNAME to the Railway domain. DNS and the Railway origin certificate have been checked.
- The Worker has one route, `qwertysns.com/*` with `zone_name` `qwertysns.com` (`pwa/deploy/cloudflare/wrangler.jsonc` on qwerty-apps `main`). Every request to the host reaches the Worker first.
- The Worker answers `/` with a 302 to `/app/` (the query string is kept), `/app` with a 308 to `/app/`, `/app/*`, and the two association files. It passes every other path through untouched, so those requests reach Emissary.
- The redirect for `/` is a 302 (temporary) on purpose. A permanent redirect would be cached by browsers, and Emissary is meant to take over `/` later. Changing it to a 301 would make that harder.
- Emissary listens on `PORT`, default 8080. TLS ends at Cloudflare and the Railway edge. Emissary itself runs plain HTTP (`httpsPort` is 0 in the generated config).
- Emissary redirects any public request that does not arrive as `X-Forwarded-Proto: https` (`middleware/https.go`) and trusts that header from any peer (`server.go`). The Railway origin must therefore not be reachable from the open internet except through a path that sets the header honestly. That is an assumption about Railway's edge. Verify it once (see [Smoke tests](#smoke-tests)).

I read the Worker files from qwerty-apps `origin/main`. I did not check what is deployed in Cloudflare, so confirm the deployed Worker matches that file.

## Railway services

Two services in one project, plus volumes.

1. **mongo**, built from `staging/Mongo.Dockerfile`. One volume mounted at `/data/db`. No public domain and no TCP proxy.
2. **app**, built from `staging/App.Dockerfile`. One replica. One volume mounted at `/data` (attachments, caches, exports, certificates). Public domain `8lxjtwo7.up.railway.app`, custom domain `qwertysns.com`.

Run exactly one app replica. Single-replica is a stated limit of the owner-bootstrap and setup-mode procedures in qwertylicious.

### Environment variables: mongo

All five are required. The start script exits if one is missing or malformed.

| Variable | Rule enforced by the script |
| --- | --- |
| `MONGO_INITDB_ROOT_USERNAME` | Any value. Root account name. |
| `MONGO_INITDB_ROOT_PASSWORD` | At least 24 characters. |
| `MONGO_APP_PASSWORD` | At least 24 characters. Password of the `qwerty` application user. |
| `MONGO_REPLICA_KEY` | 32 to 1024 characters from `A-Za-z0-9+/=`. Keyfile shared by replica members. |
| `MONGO_MEMBER_HOST` | `hostname:27017`. Must be the private DNS name other services use to reach this member. |

Generate secrets locally and paste them into Railway. Do not commit them and do not paste them into tickets or chat.

```sh
openssl rand -base64 36   # MONGO_REPLICA_KEY, MONGO_APP_PASSWORD, MONGO_INITDB_ROOT_PASSWORD (use one per variable)
```

Assumption: the `MONGO_MEMBER_HOST` value is the service's `*.railway.internal` name with `:27017`. Railway's private network naming is not something I can verify from the repo. Take the exact name from the service's settings.

### Environment variables: app

| Variable | Required | Rule enforced by the script |
| --- | --- | --- |
| `MONGO_APP_PASSWORD` | yes | Same value as on mongo. At least 24 characters. |
| `MONGO_MEMBER_HOST` | yes | Same value as on mongo. |
| `QWERTY_HOSTNAME` | yes | The public hostname, `qwertysns.com`. Letters, digits, dots, hyphens. Emissary answers 421 for any other `Host`, and the readiness probe checks this. |
| `QWERTY_DOMAIN_ID` | yes | 24 lowercase hex characters. Generate once with `openssl rand -hex 12` and never change it. |
| `QWERTY_MASTER_KEY` | yes | 64 lowercase hex characters (`openssl rand -hex 32`). Generate once and never change it (see below). |
| `QWERTY_LABEL` | no | Site name in the setup pages, up to 64 characters. Present on qwertylicious `origin/main`, not in older clones. |
| `QWERTY_START_MODE` | no | `serve` (default) or `setup`. Leave unset in normal operation. |
| `PORT` | no | Defaults to 8080. Leave at 8080 so it matches the Cloudflare/Railway routing. |

Emissary reads one variable itself: `EMISSARY_CONFIG`, which the start script sets to `file:///run/qwerty/config.json`. `EMISSARY_CONFIG_DB` and `EMISSARY_CONFIG_COLLECTION` apply only when the config lives in MongoDB, which this deployment does not use (`config/commandline.go`).

The master key is a per-domain AES-256 key (`config/masterkey.go`). Treat it like a database credential. If you lose it, or change it after accounts exist, anything Emissary encrypted with it cannot be read back. Assumption: I did not trace every use of the key, so do not rotate it without reading the code first. Store it in the team password manager as well as in Railway.

What `app-start.sh` writes into the config, so you know what is not configurable by variable: one domain with database `qwerty-staging`, `createOwner: false`, activity cache database `activitystream`, `allowPrivateIPs: false`, `trustForwardedHost: false`, `clientIpStrategy: REMOTE-ADDR`, templates from the embedded set plus `/opt/qwerty-packages`, file storage under `/data`. No SMTP settings are written.

The database is named `qwerty-staging` in production. That is the actual name and it is not a mistake in this document.

## MongoDB replica set

### How it starts

`mongo-start.sh` does this, in order:

1. Checks the five variables.
2. Writes the replica key to `/run/qwerty/keyfile` (mode 0400, owner `mongodb`).
3. Starts `mongod --replSet rs0 --keyFile ... --bind_ip_all --ipv6`. Authentication is on from the first instruction.
4. Polls `hello` on 127.0.0.1 every 2 seconds, up to 90 times (about 3 minutes), until the listener answers. It fails if `mongod` exits first.
5. Runs `mongo-init.js`, which uses the localhost exception on a fresh volume to run `replSetInitiate` for one member (`MONGO_MEMBER_HOST`), wait for a primary, and create the root user. It then creates the `qwerty` user with `readWrite` and `dbAdmin` on `qwerty-staging` and `activitystream` only.
6. Touches `/run/qwerty/ready`.

On a restart with an existing volume the script logs in as root, checks that the config is still one member named `rs0` with the expected host, checks that the `qwerty` user's roles have not drifted, and checks the application password. It fails closed on any mismatch. It never resets a password or role.

### Health checks

There is no HTTP port on this service, so Railway cannot run an HTTP health check against it. Assumption: use Railway's service status plus the manual checks below, and rely on the app's own readiness probe to catch a bad database.

Open a shell in the mongo service (Railway's authenticated shell or SSH) and run these. Mongosh prompts for the password, so it stays out of process arguments and shell history.

```sh
mongosh "mongodb://127.0.0.1:27017/admin?directConnection=true" \
  --quiet -u "$MONGO_INITDB_ROOT_USERNAME" --authenticationDatabase admin \
  --eval 'const h=db.hello(); printjson({set:h.setName, primary:h.isWritablePrimary, me:h.me, hosts:h.hosts})'
```

Expected: `set: "rs0"`, `primary: true`, one entry in `hosts`, and `me` equal to `MONGO_MEMBER_HOST`.

```sh
mongosh "mongodb://127.0.0.1:27017/admin?directConnection=true" \
  --quiet -u "$MONGO_INITDB_ROOT_USERNAME" --authenticationDatabase admin \
  --eval 'printjson(rs.status().members.map(m => ({name:m.name, state:m.stateStr})))'
```

Expected: one member in state `PRIMARY`.

Also check that `/run/qwerty/ready` exists (`test -f /run/qwerty/ready && echo ready`).

### What a single member gives you

- Transactions work. They need a replica set, and a one-member set is one. Emissary also needs a replica set for change streams (`config/README.md`).
- Authentication, a private network and a persistent volume.

### What it does not give you

- High availability. If the container restarts, the database is down until it is back. If the volume is lost, the data is lost.
- Failover, read scaling, or a second copy of the data. Backups (next section) are the only recovery path.

## Backup and restore

Backups are `mongodump` archives of the two application databases, `qwerty-staging` and `activitystream`, plus a copy of the app volume's `/data/originals` (uploaded attachments, which are not in MongoDB).

Assumptions about Railway, which I cannot verify from the repo: the Mongo image ships `mongodump` and `mongorestore` (the official `mongo:8.0` image has had the database tools, but check with `which mongodump`); Railway offers volume backups in the dashboard; and you can copy a file out of a running service with the Railway CLI. Test each of these before you need them.

### Back up

For a consistent copy, scale the app to zero first, or accept that writes made during the dump may be only partly captured.

In the mongo shell:

```sh
mkdir -p /data/db/backups   # on the volume, so it survives a restart. Not a substitute for an off-box copy.
stamp=$(date -u +%Y%m%dT%H%M%SZ)
for db in qwerty-staging activitystream; do
  mongodump --host 127.0.0.1 --port 27017 \
    --username "$MONGO_INITDB_ROOT_USERNAME" --authenticationDatabase admin \
    --db "$db" --gzip --archive="/data/db/backups/$db-$stamp.archive.gz"
done
ls -l /data/db/backups
```

`mongodump` prompts for the password. Then copy the archives off the volume to storage that is not Railway (assumption: `railway ssh` or the dashboard; pick one and document it here once it has been tried). Keep at least the last seven daily copies. Delete old archives from the volume so it does not fill up.

Also take a manual Railway volume backup of both volumes from the dashboard before any risky change.

### Restore

Do the first restore into a scratch Mongo service, not production, so you know the archives work.

On a scratch or recovered instance, with the app scaled to zero:

```sh
mongorestore --host 127.0.0.1 --port 27017 \
  --username "$MONGO_INITDB_ROOT_USERNAME" --authenticationDatabase admin \
  --gzip --archive=/data/db/backups/qwerty-staging-<stamp>.archive.gz \
  --nsInclude 'qwerty-staging.*' --drop
```

Repeat for `activitystream`. `--drop` replaces each restored collection, so use it only when you mean it. The archives hold no users, so the `qwerty` user is untouched; if the whole volume was lost, start a fresh mongo service first and let `mongo-init.js` create the users, then restore. After restoring, start the app and run the [smoke tests](#smoke-tests). Restore the attachments folder to `/data/originals` on the app volume if it was lost.

## First run

Do this on a fresh project. Registration stays closed throughout.

1. Create the mongo service with its five variables and volume. Deploy. Watch the logs for `Authenticated staging replica set ready`.
2. Run the two health-check commands above.
3. Create the app service with its variables and volume. Leave `QWERTY_START_MODE` unset. Deploy. The log line `Qwerty hosted readiness passed: configured domain, sign-in, assets, unknown-host rejection` means the loopback probe passed. The start script gives up after 180 seconds with exponential backoff (1, 2, 4, 8 seconds, then 8). A running process is not enough; wait for that line.
4. Add the Railway domain and the custom domain `qwertysns.com`. Confirm the Cloudflare CNAME is proxied.
5. Deploy the Worker from the qwerty-apps repo (see its `pwa/deploy/cloudflare/README.md`).
6. Create the first owner. This is a maintenance window: set `QWERTY_START_MODE=setup`, remove public access to the app for the window (qwertylicious says to have no public domains or TCP proxies in this mode), open an authenticated shell in the app container, run `bash /usr/local/bin/qwerty-owner-bootstrap`, and answer the prompts. The script refuses to run if an owner already exists. Then unset `QWERTY_START_MODE`, redeploy, wait for the readiness line, and sign in through `/signin` to confirm the owner works. Keep the owner password in the password manager.
7. Run the [smoke tests](#smoke-tests).
8. Stop here. Do not open registration. Go on to the next section only when you decide to.

## Before opening registration

The server refuses to let a member claim a first path segment that belongs to a route, and `/app` is now one of them because the Worker serves the app there. The list is `reservedStreamTokens` in `service/stream_.go`: `admin`, `api`, `app`, `nodeinfo`, `oauth`, `poco`, `register`, `signin`, `signout`, `startup`, and anything starting with a dot. The check runs when a Stream's token is saved and only when the token changed. It does not look at rows already in the database. So you have to check the database yourself.

### 1. Confirm the deployed build has the check

The `app` entry arrived in commit `763f2198f`. The commit your image was built from is in `staging/App.Dockerfile` in qwertylicious (`git fetch ... <sha>`). In a clone of this repo:

```sh
git merge-base --is-ancestor 763f2198f <pinned-sha> && echo "has the /app reservation"
```

The current qwertylicious pin, `ab4ba73`, passes this. I ran that check when writing this document. The older pin `cbf2c0c3` fails it.

### 2. Run the tests for the reservation

These need Go 1.27.5 (the version in `go.mod`) and no database. From a checkout of the deployed commit:

```sh
go test ./service -run 'ReservedStreamTokens|ReservedPaths|ValidateToken' -count=1 -v
go test . -run 'TestRoutes_ReservedStreamTokens' -count=1 -v
```

`TestStream_ValidateToken_ReservesTheAppPaths` tries `app`, `App`, `APP`, `aPp`, `.well-known` and others and expects each to be refused with "This token is reserved by the server". `TestRoutes_ReservedStreamTokens` fails if a route and the list drift apart. All of these pass on current `main` (I ran them). I could not run them against the pinned production commit from this sandbox.

Trying to register the name `app` is not a useful check, and I would not do it. A registration username is a User, not a Stream token, and `ValidateUsername` in `service/user.go` has its own short list that does not include `app`. Registration is also closed, so `/register` is a 404. The test above is the real check of the code path.

### 3. Check the production database

Only the app user needs to run this, and it is read-only. In a shell in the mongo service:

```sh
mongosh "mongodb://127.0.0.1:27017/qwerty-staging?directConnection=true" \
  --quiet -u qwerty --authenticationDatabase admin \
  --eval 'db.Stream.countDocuments({token:{$in:["app","api","nodeinfo","poco"]}})'
```

It must print `0`. That is the exact query for the four names that were not reserved before. Because the server treats the list case-insensitively, also run the wider version over all ten reserved names and any spelling:

```sh
mongosh "mongodb://127.0.0.1:27017/qwerty-staging?directConnection=true" \
  --quiet -u qwerty --authenticationDatabase admin \
  --eval 'db.Stream.countDocuments({token:{$regex:/^(admin|api|app|nodeinfo|oauth|poco|register|signin|signout|startup)$/i}}) + db.Stream.countDocuments({token:/^\./})'
```

This must also print `0`. (Both commands prompt for the password.)

### 4. If a count is not zero

Do not open registration. Do not delete anything.

1. Back up first (see above).
2. List what matched, so you know whose it is:

   ```js
   db.Stream.find(
     {token:{$regex:/^(admin|api|app|nodeinfo|oauth|poco|register|signin|signout|startup)$/i}},
     {token:1, templateId:1, ownerId:1, label:1, createDate:1}
   )
   ```

3. A Stream holding one of these tokens is already unreachable at that path, because the route or the Worker answers first. The owner should rename it through the normal edit screen. Saving a changed token runs `ValidateToken`, and the new value cannot be a reserved one.
4. If nobody can rename it in the UI, set a new token directly, for example `db.Stream.updateOne({_id: <id>}, {$set: {token: "<new-token>"}})`, after the backup, then confirm the new token is unique with `db.Stream.countDocuments({token: "<new-token>"})`. Direct writes skip validation and any side effects the app would run, so prefer the UI.
5. Run step 3 again until both queries print `0`.

If the count is nonzero because a member of the public already holds `/app`, that is a sign registration was open at some point. Treat it as an incident: look at the account that created it before renaming.

## Registration: closed, and how to open it later

Registration is closed when the domain has no registration template selected. Emissary reads that as `Domain.registrationId` being empty (`model/domain.go`, `HasRegistrationForm`). With it empty:

- `/register` answers 404 (`handler/wrappers.go`).
- The Mastodon API sign-up route refuses new accounts (`handler/mastodon/accounts.go`).
- `/nodeinfo/2.0` reports `openRegistrations: false`.

qwertylicious has `staging/prove-registration-closed.sh` for this on a disposable fixture. It does not run against production.

To open it, after the previous section passes and only then:

1. Make sure outgoing email works. `registration-simple` sends a confirmation link by email, and `app-start.sh` writes no SMTP settings. Assumption: SMTP is set in the domain settings in the admin console, and the repo does not tell me where. Find that setting and test it with a real address you control before you open anything.
2. Sign in as the owner and go to `/admin/domain/signup`.
3. Under "Registration Method", choose the free registration template. Its template folder is `registration-simple` and its `registrationId` is `register-simple` (`_embed/templates/registration-simple/registration.hjson`). Fill in the page text, confirmation message and terms checkboxes, and save.
4. Check `curl -s https://qwertysns.com/nodeinfo/2.0 | jq .openRegistrations` prints `true`, and that `/register` renders instead of 404.
5. Do one full registration with an address you control: form, email, confirmation link, sign-in.

To close it again, open `/admin/domain/signup` and set the method back to "Not Allowed". Then confirm `openRegistrations` is `false` and `/register` is 404. Accounts already created stay.

## Smoke tests

These are plain reads against the live site. Run them after every deploy. `$H` is `https://qwertysns.com`.

```sh
H=https://qwertysns.com

# Emissary is up and answering for this host
curl -sS --max-time 10 "$H/nodeinfo/2.0" | jq '{version, software, openRegistrations}'
# expect: version "2.0", a software name, openRegistrations false while closed

# Mastodon-compatible API
curl -sS --max-time 10 -o /dev/null -w '%{http_code}\n' "$H/api/v1/instance"
# expect: 200

# Media proxy refuses a bad token with a bare 404
curl -sS --max-time 10 -i "$H/.media-proxy/not-a-real-token" | head -n 12
# expect: HTTP 404, no body worth reading

# The Worker serves the app, with security headers
curl -sS --max-time 10 -I "$H/app/" | grep -i -E '^(HTTP|content-security-policy|x-frame-options|cache-control)'
# expect: 200 and a Content-Security-Policy header

# / is redirected to /app/ by the Worker (temporary, 302)
curl -sS --max-time 10 -I "$H/" | grep -i -E '^(HTTP|location)'
# expect: HTTP 302 with a location ending in /app/

# OAuth discovery
curl -sS --max-time 10 "$H/.well-known/oauth-authorization-server" | jq 'keys'
# expect: a JSON object with issuer and endpoint fields
```

Also check:

- `/signin` returns 200.
- `curl -sS -o /dev/null -w '%{http_code}\n' -H 'Host: other.invalid' <railway-domain>/nodeinfo/2.0` prints 421, if you can reach the origin directly (assumption: Railway's edge may rewrite the `Host` header, which would make this test meaningless).
- Request the origin over plain `http://` and confirm it redirects to https and does not serve content.
- The Railway deploy log has the readiness line from [First run](#first-run).

The exact fields of the NodeInfo and OAuth responses are in `handler/nodeInfo.go` and `handler/oauth-server.go`. I did not run these commands against production, because this runbook was written without access to it.

## Rollback

Application: in Railway, redeploy the previous successful deployment of the app service. If the pin in `App.Dockerfile` was the change, revert that commit in qwertylicious and redeploy. The app keeps no state in the image, so a rollback does not touch data.

Be careful if the new version migrated the database. Emissary upgrades the schema on startup (the registration receipt index came with database version 43, per the qwertylicious README). Going back to an older binary after a migration is not guaranteed to work. Assumption: I did not trace the migration code. Take a backup before every deploy that changes the Emissary pin, and if an older binary will not start on the migrated data, restore that backup.

Worker: in the qwerty-apps repo, redeploy the previous Worker version (`wrangler rollback`, or redeploy the previous commit). Check that the route is still `qwertysns.com/*`.

Database: restore from the last archive (see above). There is no failover, so a bad Mongo deploy means downtime until it is fixed or restored.

Registration: if anything looks wrong after opening it, close it first at `/admin/domain/signup`, then investigate.

## Known limits

- One MongoDB member: no high availability, no failover. Downtime during any restart or volume problem.
- One app replica only.
- Client IPs: the generated config uses `clientIpStrategy: REMOTE-ADDR`. Behind Cloudflare and Railway, that is the proxy's address, not the visitor's. Anything that depends on the client IP (rate limits, abuse controls, logs) sees the proxy. Fixing it means setting a strategy in `app-start.sh` and knowing which header Cloudflare and Railway can be trusted to set (`RIGHTMOST-TRUSTED-COUNT` or `SINGLE-IP-HEADER`, in `server/factory_core.go`). Not done.
- Emissary has no built-in rate limiter (`server.go` still has a TODO for it). Use Cloudflare rules in front.
- No SMTP in the generated config. Email-dependent features, registration included, need it set up first.
- No monitoring or alerting is defined here. Assumption: Railway's service status and logs are all there is.
- Backups are manual. Nothing in this repo schedules them.
- The database is named `qwerty-staging`. Renaming it later means a dump, restore and a change to `app-start.sh`.
- The pinned Emissary commit lives in qwertylicious, so upgrading Emissary is a change in that repo, not this one.
- Anything marked "assumption" above was not verified from the repo.
