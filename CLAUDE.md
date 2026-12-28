# Poof!

Lightweight self-hosted deployment daemon. Single Go binary that acts as both CLI and server. Workflow: `poof add myapp` → `git push` → live at `myapp.yourdomain.com`. Caddy fronts everything for automatic TLS via a wildcard DNS record.

## What Poof! is

A daemon that runs on one Linux server with Docker, plus a CLI that talks to it. The server registers projects, owns a SQLite store, runs each project's container isolated on its own Docker network (`poof-app-<name>`, shared only with Caddy — no implicit neighbors, no lateral reach between projects; `poof-net` is the control plane, Caddy + daemon only), and pushes routing config to a Caddy container's admin API. GitHub Actions builds and pushes images to GHCR, then calls the server's deploy endpoint with the new image tag. Zero per-project DNS work — one wildcard A record covers everything.

## What Poof! is NOT

- Not a Kubernetes / Nomad replacement (single host, no orchestration).
- Not a build system (CI builds the image; Poof! only deploys it).
- Not a multi-tenant PaaS (one operator, one server).
- Not a secret manager (env vars are stored, but not encrypted-at-rest beyond filesystem perms).

## Architecture

```
main.go → cmd.Execute()       (cobra root)
cmd/                          CLI subcommands (one file per command)
server/                       HTTP daemon: handlers.go, server.go, gc.go, gate.go, update.go
store/                        SQLite-backed persistence (modernc.org/sqlite)
config/                       Client + server config TOML loader
caddy/                        Generates Caddyfile, talks to Caddy admin API
docker/                       Docker engine wrapper (deploy, stop, logs, gc)
github/                       GitHub REST client used by the CLI only (workflow file put/delete, dispatch)
workflow/                     Renders the deploy workflow text (templates); pure, no network
secrets/                      The CLI's encrypted credentials file (credentials.json)
static/                       Static-site serving support (mode + GC of unused dirs)
defaults/                     Compiled-in defaults (branch, port)
landing/                      Static landing page served at poof.rac.so
scripts/migrate-url.sh        One-shot migration helpers
install.sh                    Bootstraps server or client install
Dockerfile                    Builds the server image used by `poof install`
```

Server entrypoints live in `cmd/server.go` and `cmd/install.go`. CLI entrypoints share `cmd/root.go` (cobra root, profile flags, HTTP client to the server).

## Data model (`store/store.go`)

- **Project** — name, domain, image, repo, branch, port, folder (monorepo), static mode (`"" | static | spa`), external upstream container (`external`; `Upstream()` returns `host:port`, `IsExternal()` gates container operations), build flag, CI flag, CI mode (`managed` | `callable`), paused flag (503 routing while set; toggled only by pause/resume, never by configure).
- **Volume** — managed (`/var/lib/poof/<project>/<container-path>`) or explicit (`host:container`).
- **Network** — Poof-managed Docker network (`name`, `internal`) plus a `network_members` table of attachments. A member has a kind: `project`, `container` (unmanaged), `caddy`, or `poof`. Membership is desired state, re-applied by `reconcileNetworkMembers` on every sync.
- **Redirect** — independent 301 from one domain to another.
- **WildcardCertificate** (table `wildcard_certificates`): a zone (`rac.so`) plus the Caddy DNS provider module and the name of the env var, in the Caddy container, holding its API token. Its presence is the whole switch: every routed domain exactly one label below the zone is grouped under `*.<zone>`. No per-project flag, no opt-out.
- **Deployment** — image tag, status, timestamp; powers rollback. Status lifecycle: `running` → `success`/`failed`; deploys made while the project is paused end at `staged` (created, never started) and are resolved to `success`/`failed` at resume. Rollback only considers `success` rows, so never-started images can't be rollback targets.
- **Commit approvals** (card #1151 item 1, decided 2026-12-27; `server/approvals.go`, `store/approvals.go`): `projects.requires_approval` (set only through `SetProjectRequiresApproval`, PATCH field `requires_approval`, admin only), table `commit_approvals` (`project`, `commit_sha`, `created_at`, `expires_at`, `used_at`), and `deployments.commit_sha`. `authFlex` puts the OIDC `sha` claim in the request context (`oidcCommitOf`); on a gated project `deployProject` / `deployStaticProject` call `ConsumeCommitApproval` (atomic, single use, unexpired) and otherwise hold the build: `holdImage` pulls with the job token (`ContainerManager.Pull`) and records status `held`; `holdStatic` calls `StaticDeployer.Stage` (extract without swapping `current`). `POST /projects/{name}/approve` (Change) records an approval for `ApprovalTTL` (1 h) and, if `LatestHeldDeployment` is still on disk (`ImageExists` / `HasVersion`), consumes it and deploys: images through `runDeployOpts(..., noPull=true)` with the held row set to `released`, static by `Rollback(heldID)` with the held row set to `success`. Gone from disk: 409 asking to re-run the workflow, approval kept. `LastDeployment` skips `held`/`released`, so a plain redeploy never picks up an unapproved image; static GC keeps a held version's directory while its tarball is within retention. Token deploys are not gated. A gated project whose OIDC token has no `sha` is a 403.
- **APIToken** (table `api_tokens`, `store/tokens.go`): per-project token, `project`, `level` (`observe` | `change`), `name` (label), `token_hash` (SHA-256 hex, unique; the secret is never stored), `created_at`, `last_used_at`. Deleted with the project (`DeleteProject`). The global token is not a row; it stays in the server config.
- **GC config** — one global policy (`keep`, `disabled`), stored in `settings`. No per-project overrides and no age-based rule; both were removed after production showed a single policy row in use.

## CLI surface (`poof --help`)

Project lifecycle:
- `poof add <name>` — register; the server answers with the workflow file to place (`ci` in the response) and the CLI commits `.github/workflows/poof-auto-ci-<name>.yml` from the operator's machine, or prints the links to do it by hand. See *GitHub access* below.
- `poof add <name> --external <container>[:<port>]` — **external project**: Poof owns the domain and routing, nothing else. No image, repo, branch or CI; Caddy proxies straight to a container Poof doesn't manage (Compose, hand-run). Port defaults to 80. Registration **refuses if the container doesn't exist** (existing is enough — a stopped container still proves the name is real), so a typo fails immediately instead of surfacing later as a 502. The per-app network is created and the upstream attached at registration, since there's no deploy step to do it. `deploy`/`rollback`/`snapshot` refuse; `remove` deletes the route and network and explicitly reports that the container was left running. `list`/`status` report the status `external` and print only what Poof actually knows (domain + upstream) — the container is not Poof's, so there is no running state to report and `projectRunning` never inspects one. Replaces the static-project-plus-snippet shim. **Remote upstream:** when the target's host is an IP address (`--external 10.0.0.3:8901`, `Project.HasRemoteUpstream`), it is a service on another machine: no container-exists check, no per-app network, no member row (`ensureProjectNetwork` and `ensureExternalMemberships` skip it), and `remove` touches no network. This is how a route to another host joins a wildcard zone instead of living in a hand-written conf.d file, which would get a certificate of its own.
- `poof configure <name>` — change any field except token; only passed flags mutate.
- `poof clone <src> <suffix>` — create `<src>-<suffix>` deploying from branch `<suffix>`; optional `--env --all|--only|--except|--ask`. Refuses if the source has a Caddy snippet unless `--caddy-yes` (copy verbatim — references to the source's container are NOT rewritten) or `--caddy-no` (skip) is passed.
- `poof remove <name>` — stop container, delete project; `--data-keep|--data-delete` for managed volumes.
- `poof refresh <name>` / `poof refresh --all` — regenerate the workflow file (idempotent). `--all` continues past per-project failures and exits non-zero if any failed.
- `poof ci print <name>` — print the workflow text the server wants in the repo (`GET /projects/{name}/ci`), or with `--links` the browser links to place it by hand.

Deploy / observe:
- `poof deploy <name> [--image <tag>]` — manual redeploy. The server pulls anonymously (it has no registry credential), so a private image no longer on the host fails with a hint; `--dispatch` fires the project's GitHub workflow from the operator's machine instead (`workflow_dispatch` with `tag=<sha>` redeploys without rebuilding; no `--image` builds the branch). **Static projects:** a plain deploy re-points `current` at the newest `success` version still on disk (`redeployStatic`; missing directories are skipped, none left is a 409 naming `--from`), and `--image` is refused. It never uploads. `--from <dir>` is the only CLI path to `POST /deploy/static`: it refuses a folder without a top-level `index.html` unless `--no-index`, skips `.git`, and prints path, file count and size first. There is deliberately no default folder: the old CLI tarred the cwd, and on 2026-11-06 that published private repos' source at robin.rac.so.
- `poof approve <name> <sha>`: approve a commit on a project with `--requires-approval yes` (see *Commit approvals* in the data model). `poof configure --requires-approval yes|no` toggles the gate (admin token).
- `poof rollback <name>` — redeploy previous successful image. **Static projects:** the target is the second-newest `success` version whose directory is still on disk (`staticVersionsOnDisk`, shared with plain deploy); rows whose directory was GC'd or deleted by hand are skipped, so they never become a target. Fewer than two on disk is a 400.
- `poof pause <name>` / `poof resume <name>` — take a project offline and back online. Pause: 503 on all routes (snippet withheld), container stopped without removal (`docker update --restart=no` + `docker stop` — the restart-policy flip prevents a daemon restart from reviving it). Registration untouched. Deploys while paused are **staged**: container created but not started (deploy path is always create+start; start is skipped when paused), deployment row recorded as `staged`. Resume: `--restart=always` + `docker start` (starts the staged container if one exists), clears flag, resolves the staged row to success/failed by the start outcome. A start failure does NOT re-pause — same semantics as pushing a broken image. `status`/`list` show `paused`.
- `poof snapshot <name>` — forensic snapshot: `docker commit` to `poof-snapshot/<name>:<timestamp>` + logs + inspect dump under `<data_dir>/snapshots/` (0600 — inspect contains env secrets). Works on stopped containers; GC never touches snapshot images (separate repo name, never recorded as deployments). Flow: pause → snapshot → fix → resume. Refused for static projects.
- `poof status <name>`, `poof list`, `poof logs <name> [-n N]`, `poof server-logs`, `poof troubleshoot`, `poof version`.

Tokens (admin):
- `poof token create <project> --level observe|change [--name <label>]` prints the `poofp_<64 hex>` token once; `poof token list [project]`; `poof token revoke <id>`. Endpoints `POST/GET /tokens`, `DELETE /tokens/{id}`.

Config / env / volumes / redirects:
- `poof config [set <key> [value] | unset <key>]` — local keys: `server` (poof.toml), `token` (encrypted credentials file, per profile; `-` reads stdin). Local credential keys (encrypted `credentials.json`, see *Client credentials*): `github-token`, `github-token-env`, `gh`, `passphrase`. Server keys: `domain`, `github-user`. `unset` clears a server key (`DELETE /config/{key}`). With `--profile` / `--profile-env` for multi-server setups.
- `poof env get|set|unset|copy` — copy supports `--all|--only|--except|--ask`.
- `poof volume add|list|remove` — managed (`/app/data`) or explicit (`/host:/container`). Volume IDs are global, but every volume endpoint is scoped to the project in the path: an id belonging to another project 404s rather than being read or deleted.
- `poof net create|ls|delete|add|show|list|remove` — Poof-managed Docker networks for deliberate connectivity. `create <name> [--internal]` defines a network; `add <network> [member...] [--caddy] [--poof]` attaches members; `show <network>` lists them; `list <project>` shows a project's networks; `remove <network> [member...]` detaches. `delete` refuses while anything is attached and leaves the underlying Docker network in place.
  - **Members** (`store.NetworkMember`, table `network_members`) have a kind: `project` (container attached at every deploy), `container` (a container Poof doesn't manage — Compose, hand-run), `caddy`, or `poof` (the daemon, for members that call its API internally instead of via the public URL). An unrecognized name is recorded as `container`; projects take precedence.
  - **Membership is desired state, reconciled** — `reconcileNetworkMembers` runs inside `syncCaddy()` (so on every mutation) and re-attaches anything missing. This is what makes it stronger than `docker network connect`: Caddy and the daemon have no deploy of their own, so without reconciliation an attachment would silently vanish when they are recreated. Additive only — never detaches, so hand-wired containers are left alone.
  - **`--caddy` is reachability, not routing.** It attaches the Caddy container so it *can* dial the members; the Caddyfile is generated from projects, redirects and snippets only, so `net add --caddy` contributes zero bytes to it and no domain points anywhere. Routing a domain to a non-Poof container is `poof add <name> --external <container>` (route + network + attachment in one command); `--caddy` is for the case where the route is published by hand with `poof caddy set`.
  - **A project's own per-app network is a valid attachment point** (`appNetworkOwner`, `server/networks.go`). `poof-app-<project>` is absent from the `networks` table — it is created at deploy time — but `addNetworkMembers` accepts it when the project exists and is not static. That is where an unmanaged container has to live to be reachable as a `poof spell proxy` target, and recording the attachment instead of `docker network connect`-ing it is what makes it survive a recreate. Project removal deletes every member of `poof-app-<name>` along with the network: a stale row would have reconciliation recreate the network on the next sync.
  - **An external project's upstream is recorded as a member** of `poof-app-<name>` (`ensureProjectNetwork`), and backfilled for projects registered before that (`ensureExternalMemberships`, run at the top of every reconcile — no schema migration). Without the row it was the one attachment nothing re-applied: Poof never deploys that container, so a `docker compose down && up` detached it and the project 502'd permanently.
- **Container flags file** (no CLI): `<data_dir>/containers/<project>.flags` (`config.ContainerFlagsPath`), extra `docker create` flags in Docker's CLI syntax, edited on the server by hand. `runDeploy` reads it through `containerFlags` before anything is stopped (so deploy and rollback both apply it; resume starts the container that deploy created) and passes it as `ExtraFlags`, appended just before the image. `docker.ParseFlags`: `#` comments, shell-style quotes, every token must be a flag with its value attached by `=` (a bare word would become the image name), and flags Poof sets itself are refused (`--name`, `--network`/`--net`, `--restart`, `--rm`, `-e`/`--env`/`--env-file`, `-v`/`--volume`). A missing file is no flags; an unreadable or invalid one is a 400 naming the file, with the running container untouched. **Deliberately no API endpoint:** raw flags (`--privileged`) reach the host, so editing them takes server access. Decided 2026-11-27 (poof#806) as the first piece of the root/admin/project token split: root-only settings live in native-format files on the server.
- `poof redirect add|list|delete` — domain-level 301s independent of any project.
- `poof wildcard-certificate add <zone> [--dns cloudflare] [--token-env CLOUDFLARE_API_TOKEN]|list|delete <zone> [--yes]`: serve a zone's direct subdomains under one wildcard certificate, so their names stay out of Certificate Transparency logs. Verbs follow the CLI's convention: `list` (never `ls`), and `delete` for a standalone definition (`remove` is for detaching a member from a parent). Named `wildcard-certificate`, not `wildcard`, because "wildcard" already means the DNS record in this project. `delete` confirms, since ungrouping publishes every name under the zone, irreversibly.

Caddy / GC / install / update:
- `poof caddy get|set|delete|list` — per-project Caddy snippet override (in addition to `/etc/caddy/conf.d/*.Caddyfile` static files).
- `poof gc [project] [--keep N] [--all] [--dry-run]`, `poof gc set --keep N`, `poof gc status|on|off`.
- `poof install [--domain --token --use-caddy --yes]` — bootstraps Docker address pools + Caddy + server container.
- `poof update local|server|both [version]`.

Spells (`poof spell <name>`):
- `poof spell proxy <source> <target>` — install a Caddy reverse_proxy on a source project. Source: `<project>` or `<project>/<path>`. Target: `<project>` (port resolved from DB) or `<container>:<port>`. Strip-prefix implicit when path is present; `--keep-prefix` opts out. A raw `<container>:<port>` target is also **attached** to `poof-app-<source>` and recorded as a member, since a snippet only names an upstream — it doesn't make it reachable. A static source has no network of its own, so the spell prints the `poof net create` / `net add --caddy` recipe instead.
- `poof spell clean-urls <project>` — install `try_files {path}.html {path}` so static sites serve `/about` from `/about.html`.

Both spells refuse to overwrite an existing Caddy snippet — clear it with `poof caddy delete <name>` first. Reversal is `poof caddy delete <project>`.

Global flags: `--profile <name>`, `--profile-env`.

## Authorization levels (`server/tokens.go`)

Card #1151 item 3, decided 2026-12-28. Every route in `handler()` is wrapped in `s.authz(level, h)`; there is no unguarded route, and a new one is Admin unless written otherwise. `resolve` turns the bearer into a principal: the global token (constant-time compare) is **Admin**; a `poofp_` token is looked up by SHA-256 and gives its project plus **Change** or **Observe** (never Admin); anything else is 401. Insufficient level, or a `{name}`/`{target}` path value other than the token's project, is 403 with the required level in the message. Levels nest: Admin > Change > Observe.

- **Observe**: `GET` of project, `/ci`, `/logs`, `/env` (keys), `/volumes[/{id}]`, `/networks`, `/caddy`, `/version`; `GET /projects` is Observe but filtered to the token's project (`principalOf` in `listProjects`).
- **Change**: `PATCH /projects/{name}`, deploy and deploy/static (`authFlex`: global token or any `poofp_` token goes through `authz(levelChange)`, otherwise GitHub OIDC as before), rollback, refresh, pause, resume, snapshot, env set/unset, `env/copy-to/{target}` (both ends checked), managed volumes.
- **Admin**: everything else (create/delete/clone project, caddy PUT/DELETE and snippets list, `/networks...`, redirects, wildcard certificates, `/config`, `/gc...`, `/logs/server`, `/update`, `/tokens...`). Spells only use the caddy and network endpoints, so they are Admin.
- **PATCH field limits**: `adminOnlyPatchFields` (`domain`, `external`) are refused with 403 for non-Admin. Add future outside-the-project fields (e.g. a requires-approval flag) there.
- **Volumes**: an explicit host path is Admin only (add and remove) and, for everyone, must be strictly inside `cfg.DataDir` after `filepath.Clean` (`pathInside`, 400 otherwise). Managed host paths are `<data_dir>/<project>/<container-path>` and may not climb out of the project directory. Symlinks are not resolved.

## Design principle: flags vs spells

Core commands (`add`, `configure`, `clone`, ...) only grow flags when the behavior can't be decomposed into a follow-up command, or when decomposing it would be too expensive (e.g. forces an extra deploy). Everything else lives under `poof spell <name>` as a named recipe. This keeps the per-command flag surface small and the catalog of small composite actions discoverable in one place (`poof spell --help`).

## Project options reference

| Option | Default | Notes |
|---|---|---|
| `--domain` | `<name>.<root-domain>` | Custom domain otherwise. |
| `--image` | `ghcr.io/<github-user>/<name>` | |
| `--repo` | `<github-user>/<name>` | |
| `--branch` | `main` | |
| `--port` | `80` | Container port. |
| `--folder` | (none) | Monorepo subdir; workflow triggers + builds scoped to it. |
| `--static` | off | Serve files via Caddy instead of running a container. |
| `--spa` | off | Adds `try_files` fallback to `index.html` (requires `--static`). |
| `--build` | off | Build static assets via Dockerfile, output to `/poof` (requires `--static`). |
| `--ci` | `yes` | `yes` (push-triggered), `no`, or `callable` (reusable workflow). |

## Server config (`/etc/poof/poof.toml`)

```toml
token            = "..."                              # required
public_url       = "https://poof.yourdomain.com"      # routed by Caddy to the daemon
api_port         = 9000
data_dir         = "/var/lib/poof"
caddy_admin_url  = "http://caddy-proxy:2019"
caddy_static_dir = "/etc/caddy/conf.d"
```

The server also stores the public domain and `github-user` (the account whose repos and images are the defaults), set via `poof config set` from the client. Neither is a credential.

### GitHub access: the server holds none (`server/ci.go`, `cmd/ci.go`, `cmd/credentials.go`)

History: a classic PAT on the server was stolen on 2026-11-11 (the whole account). A GitHub App with a private key on the server replaced it on 2026-11-15, then a device-flow user token on 2026-11-18 (spec: `docs/github-auth-redesign.md`). On 2026-11-20 that went too: the only thing the token did was commit one workflow file per project, and a leak of it exposed the full contents of every ticked repo. Deploys never needed it (OIDC + job token, see *Deploy authentication*), GHCR accepts no App or fine-grained token anyway, and a server is more exposed than the laptop that already holds the operator's git credentials. So:

- **The server never calls GitHub.** Mutating handlers compute a **CI plan** (`[]CIAction`: `write` or `delete` of `.github/workflows/poof-auto-ci-<name>.yml` in `owner/repo@branch`, with the rendered content and a commit message) and return it as `ci` in the response (`projectResponse` for create/update, a `ci` key for clone, delete and refresh). `GET /projects/{name}/ci` returns the plan alone. `updateProject` prepends a `delete` on the old repo/branch when either moved, so a push-triggered workflow does not linger on the old branch. External projects have no plan.
- **The CLI applies the plan** (`applyCI` in `cmd/ci.go`) with the first credential found on the operator's machine (`githubCredential` in `cmd/credentials.go`): the `gh` login if allowed, the token stored in `credentials.json`, the env var that file names, then `$GH_TOKEN` / `$GITHUB_TOKEN`. With none it prints the browser links: GitHub's `/new/<branch>?filename=&value=` pre-filled editor, `/edit/<branch>/<path>` for an existing file (paste `poof ci print`), `/delete/<branch>/<path>`. A 403 via `gh` means the login lacks the `workflow` scope (`gh auth refresh -s workflow`). Nothing in the apply step is fatal: the registration already happened.
- **Using the operator's `gh` login is opt-in**: `GH` is nil until asked once on a terminal (`ghAllowed`), persisted in the credentials file; without a terminal the answer is no.
- **Re-pulls go through the workflow.** Managed container workflows take a `workflow_dispatch` input `tag`; the job then skips the build and deploys that image with its own `GITHUB_TOKEN`. `poof deploy --dispatch [--image <ref>]` fires it (`github.Client.Dispatch`, Actions write), and a failed anonymous pull on a manual deploy answers with the workflow's URL (`redeployHint`). Rollback never pulls: GC retention keeps previous images on disk.
- **Retired** (v0.42, 2026-11-21): per-repo `POOF_TOKEN` deploy tokens. `authFlex` accepts only the API token or OIDC; the `repo_tokens` table and `projects.token` values are dropped at startup; the callable template no longer declares `POOF_URL` / `POOF_TOKEN` secrets (every caller used `secrets: inherit`). `purgeGitHubCredentials` deletes `github-token`, `github-login` and `github-client-id` from settings at startup, and `/config` refuses those keys.

### Client credentials (`secrets/`, `cmd/credentials.go`, `cmd/config_credentials.go`)

`~/.config/poof/credentials.json` (next to `poof.toml`, shared by all profiles) holds the GitHub token the CLI may use, encrypted: AES-256-GCM, key = Argon2id(SHA-256(len‖env ‖ len‖typed), salt‖pepper). The two ingredients are `$POOF_KEY` and a passphrase typed at use (`Settings.Ask`); each may be empty, always mixed the same way, no modes. Both empty works and prints `WEAK:` on every command that opens the file. The pepper is a public constant in the binary: a speed bump for context-free scrapers, not key strength; it changes only with the format `Version`. Non-secret settings (`ask`, `gh`, `github_token_env`) are in the clear header and bound to the ciphertext as AAD, so a command needing no secret never prompts and an edited header fails to decrypt. `--passphrase-stdin` reads the typed half from stdin (automation, vault injection). Changing `$POOF_KEY` requires re-storing the token (`fatalWrongKey` says so). The Poof API token lives there too (`Values.APITokens`, keyed by profile name, "" = default); the header's `api_token_profiles` lists which profiles have one so `poof config` can say "stored" without decrypting. `resolveToken()` in `cmd/root.go` is the single resolver, cached per run: `$POOF_TOKEN` → credentials file → legacy `token` in `poof.toml` (honoured, with a one-line note on a terminal). `poof config set token` writes the encrypted one and deletes the clear-text copy (`config.DeleteClientSetting`). Commands that never reach the server never open the file.

## Client config (`~/.config/poof/poof.toml`)

```toml
server = "https://poof.yourdomain.com"
token  = "..."

[work]                       # named profile
server = "https://poof.work.com"
token  = "..."
# import = "~/.config/poof/work.toml"  # alternative: pull profile from another file
```

Selected via `--profile work` or `POOF_PROFILE=work` + `--profile-env`. The GitHub credential is not per profile: it lives in `credentials.json` beside this file (see *Client credentials*).

## Network model

- Each containerized project gets its own Docker network `poof-app-<name>`, created at deploy time; Caddy is attached to it for routing. Torn down on project removal (best-effort — a net kept alive by hand-attached containers is left with a warning).
- `poof-net` is the control plane: Caddy + the Poof daemon only, **enforced** — `server.ControlPlaneNetwork`; `poof net create poof-net` and `poof net add poof-net ...` are both refused. A convention would erode one exception at a time, and every exception becomes a neighbour of the daemon (which holds the Docker socket). Anyone wanting a shared network creates their own and attaches Caddy/the daemon with `--caddy` / `--poof`.
- Cross-project traffic is always deliberate: a Poof-managed extra network (`poof net create` + `net add`), or `poof net add poof-app-<name> <container>` to invite a hand-managed container into a project's world (e.g. as a raw `poof spell proxy` target — which does exactly that call). A manual `docker network connect` still works but is not reconciled, so it is lost the moment the container is recreated.
- Static projects have no container and no per-app network.
- **Docker address pools.** One network per project runs into Docker's built-in ceiling of 31 networks (15 × /16 from `172.17/12` + 16 × /20 from `192.168/16`); past it, every deploy fails with `all predefined address pools have been fully subnetted`. `poof install` therefore sets `default-address-pools` in `/etc/docker/daemon.json` to a single free `/19` sliced into `/28`s — 512 networks of 13 usable addresses. The base is chosen at install time by scanning existing Docker subnets *and* host routes, preferring `172.16.0.0/16` (Docker's own defaults start at `172.17`, so it's conventionally free) and falling back to `10.210+`. The step is idempotent: if `default-address-pools` is already present it is left alone and Docker is not restarted. Existing networks keep whatever subnet they were created with — changing the pool does not renumber them.
- **Project names must be DNS-safe.** Caddy dials containers by name (`poof-<project>`), and Go's resolver enforces RFC 1123 strictly while Docker's embedded DNS does not — so an invalid name resolves fine from inside a container but 502s every proxied request. `store.ValidateProjectName` rejects such names at `add`/`clone` time (e.g. `.z0` → `poof-.z0`, whose first label `poof-` ends in a hyphen).

## Routing model

- Default: project lives at its subdomain (`<name>.<root-domain>`).
- Manual Caddyfiles: drop `*.Caddyfile` into `caddy_static_dir` for non-Poof services; survives reloads.
- Per-project snippet override: `poof caddy set <name>` pushes a snippet that takes precedence over the generated route.
- `poof redirect` rules apply at the Caddy layer, independent of any project.
- SPA fallback: for `static=spa` projects the `try_files {path} /index.html` fallback is emitted inside a catch-all `handle` block placed after the project's snippet (never as a top-level rewrite-phase directive), so snippet `handle` routes like an `/api/*` proxy compose with `--spa`.
- Paused projects: emitted as a bare `respond ... 503` site block (snippet withheld) regardless of container/static deploy state.
- **The Caddyfile on disk is the config Caddy runs.** `syncCaddy` validates (`POST /adapt`), writes the result atomically to `<data_dir>/caddy/Caddyfile` (`config.CaddyfilePath`), then pushes those same bytes (`POST /load`). Caddy mounts that directory **at `/etc/caddy`** (`-v /var/lib/poof/caddy:/etc/caddy:ro`) and runs the image's default command, so a Caddy restart, a host reboot, and the documented `docker exec -w /etc/caddy <container> caddy reload` all load the routes Poof last applied. Anywhere else, `/etc/caddy/Caddyfile` is the image's welcome page, which drops every route and closes the admin API to Poof (2026-10-25 outage). A rejected config is never written: on disk it would keep Caddy from starting. The mount is the **directory**, never the file: the write is a rename, and a single-file bind mount keeps the replaced inode. The snippet directory (`caddy_static_dir`, default `/etc/caddy/conf.d`) is mounted nested inside it, and Docker cannot create a mount point inside a read-only mount, so Poof keeps an empty `conf.d/` beside the Caddyfile (`config.SnippetMountPoint`). `poof install` sets Caddy up this way and writes a bootstrap Caddyfile (admin API + conf.d import) only when none exists; with `--use-caddy` it refuses a container without the `/etc/caddy` mount or started with another config or `--resume`.
- **Every routing change is verified, and a failed sync is reported.** `poof caddy set` adapt-checks the candidate config (`POST /adapt`) before storing the snippet — the project is force-routed for the check, since snippets are usually set before the first deploy — and a rejected snippet 400s without being written. `caddy.ErrValidateUnavailable` (admin API unreachable) 503s rather than passing — unverifiable is not valid, and storing it would push an unchecked snippet on the next sync. `poof caddy set --no-validate` (`skip_validate` in the body) skips the adapt check entirely and is the escape hatch for a host whose Caddy is down. When a reload does fail, `syncRouting` logs at ERROR, sets the `X-Poof-Routing-Error` response header and injects `routing_error` into the JSON body; the CLI prints a banner and exits non-zero. The stored change is kept — the DB is desired state — but nothing reports success.
- **Wildcard grouping** (`caddy.GenerateCaddyfile`, `wildcardZoneFor`, `writeWildcardBlock`). Every routed address (the poofHost block, projects, redirects) is first rendered as a `site` (domain + body at site-block depth). A site whose domain is exactly one label below a registered zone is not emitted as a site block: it goes inside the zone's `*.<zone>` block as `@site_<label> host <domain>` + `handle @site_<label> { <body, one level deeper> }`. One label only, because that is all a wildcard certificate covers: the apex and `a.b.<zone>` stay standalone (register `b.<zone>` for the latter). Ungrouped output is byte-identical to before.
  - **Bodies move unchanged.** Named matchers a body defines (`@poofDotfiles`, a snippet's own) are scoped to the enclosing `handle`, so sibling sites defining the same name do not collide (verified with `caddy adapt`). The SPA catch-all `handle` stays confined to its host because it is nested inside the host handle; hoisted to the wildcard block's top level it would serve one site's `index.html` for every name in the zone.
  - **The block ends in `handle { respond 404 }`.** A wildcard gives every name under the zone valid TLS; without the catch-all an unregistered name would fall through every handle and get an empty 200.
  - **The block is emitted even for a zone with no sites**, so the wildcard is issued at registration: a broken DNS-01 setup surfaces then, not on the next project's first request.
  - **Registration is adapt-checked** (`validateCaddyfileWithWildcard`, the same pattern as `caddy set`): the candidate config with the zone added must pass `/adapt` before the zone is stored. That is what refuses a snippet that cannot live inside a `handle` (site-level directives such as `tls`, `log`, `bind`) without a directive blacklist. Unreachable admin API → 503, nothing stored. `caddy set` on a grouped project gets the same protection for free, since its candidate config is generated grouped.
  - **What it cannot check:** the DNS provider token. A missing or under-scoped token adapts fine and then fails issuance at runtime, leaving every grouped site without a valid certificate.
- **Domains are unique across projects and redirects** — enforced with a 409 at `add`, `configure` and `redirect add` (`domainConflict` in `server/handlers.go`). Caddy rejects a *whole* config containing two site blocks with the same address, so a duplicate does not break one project, it freezes routing for every project on the host.

## CI integration

`poof add` / `poof refresh` (and `configure`, `clone`, `remove` when a CI-relevant field changes):
1. The server renders `.github/workflows/poof-auto-ci-<name>.yml` (`workflow.Render`, templates in `workflow/workflow.go`) and the CLI commits it **to the project's configured branch** — push triggers only fire for workflow files present on the pushed branch, so committing to the default branch would leave non-default-branch projects (e.g. clones) without CI. If the branch doesn't exist on GitHub yet, the commit fails with a hint to push the branch and run `poof refresh`. No repo secret is written.
2. The workflow builds + pushes to GHCR on `push` to the configured branch (and only on changes to `--folder` if set), then `POST`s to the server's deploy endpoint. It also accepts `workflow_dispatch`; container workflows take an optional `tag` input that redeploys an existing image without rebuilding.

### Deploy authentication: OIDC + the job's own token (`server/oidc.go`)

Decided 2026-11-18 (spec in `docs/github-auth-redesign.md`). The deploy endpoints (`authFlex`) accept two bearer tokens: the global API token, or a **GitHub Actions OIDC token** (recognised by its unverified `iss` claim). Anything else is a 401 that names the retired `POOF_TOKEN`.

- The generated workflow requests `id-token: write`, fetches the JWT with `audience=<public_url>` and sends it as the bearer. `oidcVerifier` checks RS256 against GitHub's JWKS (`token.actions.githubusercontent.com/.well-known/jwks`, cached in memory; an unknown `kid` refetches at most once a minute), `iss`, `aud == cfg.PublicURL`, `exp`/`nbf` with 60 s skew, and a non-empty `repository`. `authorizeOIDC` then requires `repository` to equal the project's repo (case-insensitive), requires `ref` to be `refs/heads/<project branch>` (any other branch, tag or PR ref is a 401; the workflow file is deliberately not pinned, card #1151) and **pins `repository_id`** in settings (`oidc-repository-id:<repo>`) on first sight: a repo recreated under the same name does not inherit the project. `SetOIDCEndpoints` lets tests point the verifier at a fake issuer.
- The job's `GITHUB_TOKEN` travels in the `X-Poof-Registry-Token` header (`server.RegistryTokenHeader`; a header so it never lands in a logged body). `runDeploy` uses it as `x-access-token` for that pull only; `docker.pull` logs in inside a throwaway `DOCKER_CONFIG` directory that is deleted after the pull, so no credential is left in `config.json`. Without the header (manual `poof deploy`, legacy workflow) the pull is anonymous: the server has no registry credential of any kind, and a private image not on disk is fetched by dispatching the workflow (see *GitHub access*). Restart, rollback, pause/resume never pull.
- `--ci callable` workflows can only hold `id-token: write` if the calling job grants it; README says so.
- Package name collision (seen 2026-11-18): pushing to a GHCR package that exists but is not linked to the repo fails with 403 at blob HEAD. The image default `ghcr.io/<owner>/<project>` assumes the package is the repo's own.

Image tags and labels (container workflow, `github/github.go`):
- `:<full commit sha>`: immutable; the only tag Poof deploys and records.
- `:<branch>`: moving; the `docker/metadata-action` convention, with characters invalid in a tag replaced by `-` (`feature/x` → `feature-x`). For pull-based consumers that follow a branch instead of being told an image.
- `org.opencontainers.image.revision=<sha>`: maps a digest (e.g. the one behind `:<branch>`) to its commit in one config read, on any registry, without resolving every sha tag.
- `org.opencontainers.image.source=<repo URL>`: GHCR links the package to the repo from it.
- `co.racso.poof.branch=<raw branch name>`: immutable record of the branch built (the tag moves; this doesn't).
- `co.racso.poof.managed=true`, as before.

The branch tag and label exist only for branch builds (`GITHUB_REF` under `refs/heads/`). A run from a PR or a git tag gets neither: an absent label means "no branch", an empty one would read as a value. Existing repos pick all of this up on `poof refresh`.

CI modes: `managed` (default; standalone push-triggered workflow) or `callable` (`on: workflow_call` reusable workflow invoked from a user-owned outer workflow that wraps tests/lint/matrix builds).

## Garbage collection

One global policy: keep the N newest tags per image repo (default 3). `--keep` on a manual run overrides it for that run only, and overrides the disabled flag too — an operator asking by hand means it. Sweeps orphan images and prunes dangling layers on schedule. `--dry-run` shows planned deletions. Snapshot images (`poof-snapshot/*`) are never touched: separate repo name, never recorded as deployments, always tagged. Images backing a **running container on any project** are always kept — one image repo is often deployed by several projects (a test and a prod copy), and untagging one another project is running leaves it shown as a bare image id.

### GC / deploy exclusion (`server/gate.go`)

Docker's layer store is shared host-wide, so `docker rmi` / `docker image prune` can free layers an in-flight `docker pull` is still extracting — surfacing as a containerd `failed to extract layer ... UtimesNanoAt ... no such file or directory` and a 500 on an otherwise healthy deploy. `deployGate` is a reader/writer gate over that hazard:

- **Deploys are readers** — concurrent with each other (they race only with deletion). Held across the pull in `runDeploy`, the static deploy handler, and the self-update pull.
- **GC is the writer** — exclusive. Automatic GC uses `tryEnterGC` and *skips* if a deploy is in flight; it is opportunistic and must never make a deploy wait. Manual `poof gc` uses `enterGC(ctx)` and waits (2 min cap, so a hung pull can't wedge it). A waiting writer blocks new deploys, so a stream of deploys can't starve it.
- **One GC worker, not a goroutine per deploy.** Deploys call `requestAutoGC()`, a non-blocking send on a 1-buffered channel; `gcWorker` waits for a 30s deploy-free window before sweeping, then drains any request the sweep already covered. A push to main deploys test then prod seconds apart from the same image — the quiet period collapses those into one sweep *after* both land, rather than firing one into the gap between them.

Single daemon, single process, so an in-process gate is the whole story — no queue to persist.

The set of images backing running containers is resolved **once per sweep** (`docker.RunningImageIDs`, one `docker ps` + one batched `docker inspect`) and passed into `GC`/`SweepOrphans`. It used to be recomputed inside the per-project loop, one `docker inspect` per running container per project.

## Pending ideas (not yet implemented)

Captured here so they aren't lost. Add new ones to this section as they come up.

### `poof rollback --before <date>` — time-based rollback

Roll back to the last successful deploy before a given date, walking history with pull fallback.

```
poof rollback <project> --before 2026-04-20
poof rollback <project> --before today
poof rollback <project> --before yesterday
```

Flow: query `deployments` for `status='success' AND deployed_at < ?` newest-first, then for each candidate (a) `docker inspect` locally, (b) `docker pull` from registry, (c) skip and try the next. If none available, report what was tried. Resilient to images disappearing from both local disk (GC'd) and the registry.

Date parsing: ISO (`2026-04-20`), `today`, `yesterday`. Relative phrases ("3 days ago") are nice-to-have.

### `poof rollback --list` — deployment history with availability

```
  #   Date                 Image         Status
  42  2026-04-26 20:32     0df529...     local (current)
  41  2026-04-26 15:27     20d886...     local
  40  2026-04-25 00:25     8f6c7b...     local
  39  2026-04-20 17:12     2ab4be...     remote
  38  2026-04-19 15:56     6fca30...     gone
```

Status detection:
- `local` — `docker inspect` succeeds.
- `local (current)` — image is the running container's.
- `remote` — `HEAD https://<registry>/v2/<owner>/<repo>/manifests/<tag>` returns 200 (auth via existing GitHub creds; `registryHost()` already exists in `docker.go`).
- `gone` — neither local nor remote.

Registry checks can be slow with many entries; consider limiting to the most recent ~20 and marking older as `unknown`.

## Existing docs in repo

- `README.md` — public-facing user docs.
- `CLAUDE.md` — this file; main source of truth for developers.
- `landing/index.html` — marketing page deployed at `poof.rac.so`.
