# Poof!

Lightweight self-hosted deployment daemon. Push to git → deployed.

```
poof add myapp
# next git push → live at myapp.yourdomain.com
```

## How it works

1. `poof add myapp` registers a project and puts the deploy workflow into the repo from your machine (with `gh` or a token you already have; or it prints a link to do it in a browser). No repo secret is needed: the workflow proves which repository it is with GitHub's OIDC token, and the server stores no GitHub credential at all.
2. On every push to `main`, GitHub Actions builds a Docker image, pushes it to GHCR tagged both `:<commit-sha>` (immutable, what gets deployed) and `:<branch>` (moving, for anything that wants to follow the branch), then calls `POST /projects/myapp/deploy` on your Poof! server.
3. Poof! pulls the image, starts the container on its own isolated network (`poof-app-myapp`, shared only with Caddy), and pushes the updated routing config to Caddy's admin API. Caddy handles TLS automatically.

No DNS changes needed per project — a single wildcard A record (`*.yourdomain.com → server`) covers everything.

## Requirements

- A Linux server with Docker
- A wildcard DNS A record pointing to the server (for subdomains), or individual DNS records per project
- A `Dockerfile` in each project repo (unless deploying static sites)

> `poof install` configures Docker's `default-address-pools` (in `/etc/docker/daemon.json`) and restarts Docker. Poof gives every project its own network, and Docker's defaults cap you at 31 networks total — past that, deploys fail. Poof picks a free `/19` by inspecting your existing Docker subnets and host routes, so it won't collide with a VPC or LAN you already use. If you've already set `default-address-pools` yourself, Poof leaves it alone.

## Installation

### Server

One command sets up everything — Caddy, Docker image, config, and starts the server:

```sh
curl -fsSL https://poof.rac.so/install | sh -s server
```

Only requires Docker. The installer will prompt for the API domain (e.g. `poof.yourdomain.com`), generate an auth token, and start both Caddy and Poof!.

### Client

```sh
curl -fsSL https://poof.rac.so/install | sh -s client
```

The installer will prompt for the server URL and token printed by the server install.

Or download a binary directly from [releases](https://github.com/racso/poof/releases).

## Server configuration

The server config lives at `/etc/poof/poof.toml`. The installer creates this automatically, but you can edit it:

```toml
token            = "your-secret-token"             # required; used by CLI to authenticate with the server
public_url       = "https://poof.yourdomain.com"   # Caddy routes this domain to the Poof! API
api_port         = 9000                            # default; omit to keep
data_dir         = "/var/lib/poof"                 # default; omit to keep
caddy_admin_url  = "http://caddy-proxy:2019"       # omit if your Caddy container is named caddy-proxy
caddy_static_dir = "/etc/caddy/conf.d"             # dir for manual Caddyfile snippets (default shown)
```

After the server is running, push the remaining settings from your machine:

```sh
poof config set domain yourdomain.com
poof config set github-user yourname     # default owner for --repo and --image
```

Run `poof config` at any time to see the current client and server settings.

### GitHub access

**The server holds no GitHub credential.** Deploys need none (see *How a deploy authenticates*), and the one thing that does need one, putting the deploy workflow file into a repository (`poof add`, `poof refresh`, `poof configure`, `poof clone`, `poof remove`), happens from your machine, where a credential already lives. The server tells the CLI which file to write or delete; the CLI uses the first of:

1. **Your GitHub CLI login**, if `gh` is installed. Poof! asks once whether it may use it (`poof config set gh yes|no` changes the answer). The login needs the `workflow` scope: `gh auth refresh -s workflow` if a commit is refused.
2. **A token you store**: `poof config set github-token <token>` (or `-` to read it from stdin). A fine-grained token limited to the repositories Poof! manages, with *Contents* and *Workflows* read and write, plus *Actions* write for `poof deploy --dispatch`. It is kept encrypted; see *Client credentials*.
3. **A token in the environment**: the variable named by `poof config set github-token-env <NAME>`, or `$GH_TOKEN` / `$GITHUB_TOKEN`.
4. **None of the above**: the command prints the links to create, edit or delete the file in your browser, with the content pre-filled. `poof ci print <name>` prints the file (`--links` the links) at any time.

Other people whose repositories deploy through your server run the same commands with their own `gh` or token; nothing of theirs is stored on the server.

### Client credentials

Stored tokens (the Poof API token of each profile, and a GitHub token if you keep one) live in `~/.config/poof/credentials.json`, encrypted. Its key is made from two ingredients mixed together, each optional: `$POOF_KEY` in this machine's environment, and a passphrase you type when the token is needed (`poof config set passphrase`; `poof config unset passphrase` removes it). Either alone protects the file; both together is better; neither is allowed and loudly marked `WEAK`. With a passphrase set, every command that talks to the server asks for it (the API token is in there); with `$POOF_KEY` alone nothing is asked. Scripts pass the passphrase with `--passphrase-stdin`, or skip the file entirely with `$POOF_TOKEN`.

If you change `$POOF_KEY`, the file cannot be opened any more: restore the old value, `poof config unset github-token`, set the new value and store the token again.

## Client configuration

The CLI reads from `~/.config/poof/poof.toml` (respects `$XDG_CONFIG_HOME`; Windows: `%AppData%\poof\poof.toml`). Use `poof config set` to write settings, or edit the file directly:

```toml
server = "https://poof.yourdomain.com"
```

The API token is not in that file: `poof config set token <token>` (or `-` to read it from stdin) stores it, per profile, in the encrypted `credentials.json` next to it (see *Client credentials*), and `$POOF_TOKEN` overrides it for a single run. A `token = "…"` still in `poof.toml` from older versions keeps working, with a note on the terminal; the next `poof config set token` moves it and deletes the clear-text copy.

**On the server machine** (including inside the Poof! container, `docker exec poof poof …`) the CLI needs no client config: when no server is configured and `/etc/poof/poof.toml` exists, it uses `server = "local"` (`http://localhost:9000`), and with no token stored it reads the global token from that file. This survives `poof update server`, which replaces the container and loses anything stored inside it. A client config, `$POOF_SERVER` or `$POOF_TOKEN` still wins when set.

### Profiles

Named profiles let you switch between multiple Poof! servers:

```toml
# default
server = "https://poof.personal.com"
token  = "personal-token"

[work]
server = "https://poof.work.com"
token  = "work-token"
```

```sh
poof --profile work list
```

Or via environment:

```sh
export POOF_PROFILE=work
poof --profile-env list   # errors immediately if $POOF_PROFILE is unset
```

A profile can also import from a separate file:

```toml
[work]
import = "~/.config/poof/work.toml"
```

## CLI

```
poof add <name> [flags]              register project + place its deploy workflow
poof caddy get|set|delete <name>     manage a project's Caddy snippet
poof caddy list                      list projects with custom Caddy snippets
poof ci print <name> [--links]       print a project's deploy workflow, or the links to place it by hand
poof clone <name> <suffix>           clone project as <name>-<suffix> on branch <suffix>
poof config                          show client and server configuration
poof config set <key> [value]        set a client, credential or server configuration value
poof config unset <key>              clear a credential or server configuration value
poof configure <name> [flags]        update project configuration
poof deploy <name>                   redeploy latest image / static version (--from <dir> uploads a folder, --dispatch runs the workflow)
poof env copy <src> <dst> <mode>     copy env vars (--all, --only, --except, --ask)
poof env get <name>                  list env var keys (comma-separated, values never shown)
poof env set <name> KEY=VALUE        set env vars
poof env unset <name> KEY            remove env var
poof gc [name] [--keep N] [--all] [--dry-run]   run garbage collection
poof gc set --keep N                 set how many images to keep
poof gc status                       show the GC policy
poof gc on | off                     enable or disable automatic GC
poof install                         set up a Poof! server on this machine
poof list                            list all projects and status
poof logs <name> [--lines N]         container log lines
poof net create <name> [--internal] create a Poof-managed Docker network
poof net ls                          list Poof-managed networks
poof net delete <name>               delete a network record (must be empty)
poof net add <network> [member...] [--caddy] [--poof]   attach members
poof net show <network>              show what is attached to a network
poof net list <project>              list networks a project is attached to
poof net remove <network> [member...] [--caddy] [--poof] detach members
poof pause <name>                    take a project offline (503 + container stopped) without touching its config
poof redirect add <from> <to>        add a domain redirect (301)
poof redirect delete <id>            delete a redirect by ID
poof redirect list                   list all redirects
poof refresh <name> | --all          re-generate the GitHub workflow
poof remove <name>                   remove project, stop container
poof resume <name>                   put a paused project back online
poof rollback <name>                 redeploy previous image
poof server                          start the daemon
poof server-logs                     show the Poof! server's own logs
poof snapshot <name>                 preserve a project's container for forensics
poof spell proxy <source> <target>   install a Caddy reverse_proxy on a project (see Spells)
poof status <name>                   project details + last deployment
poof token create <name> --level observe|change [--name <label>]
                                     create a per-project API token (shown once)
poof token list [name]               list project tokens (never the secrets)
poof token revoke <id>               revoke a project token
poof troubleshoot                    diagnose server connectivity issues
poof update both [version]           update server first, then local CLI
poof update local [version]          update the local CLI binary (latest or pinned)
poof update server [version]         update the server (latest or pinned)
poof version                         print client version
poof volume add <name> <mount>       add a volume mount to a project
poof volume list <name>              list volume mounts for a project
poof volume remove <name> <id>       remove a volume mount from a project
poof wildcard-certificate add <zone> [--dns cloudflare] [--token-env CLOUDFLARE_API_TOKEN]
                                     serve a zone's subdomains under one *.<zone> certificate
poof wildcard-certificate delete <zone> [--yes]   give its sites certificates of their own again
poof wildcard-certificate list       list zones served by a wildcard certificate
```

Global flags (all client commands):

```
--profile <name>     use a named profile from the client config
--profile-env        read the profile name from $POOF_PROFILE (errors if unset)
--passphrase-stdin   read the credentials passphrase from stdin instead of the terminal
```

All flags have smart defaults — `poof add myapp` is usually enough.

## Cloning (environments)

Clone a project to create a test, staging, or other parallel environment:

```sh
poof clone myapp test              # creates myapp-test, deploys from "test" branch
poof clone myapp staging --env --all  # same, plus copies all env vars
```

The clone inherits the source project's repo, image, port, and folder. The domain is automatically set to `<name>-<suffix>.<root-domain>`, and the branch is set to the suffix. GitHub Actions workflow is set up automatically.

Copy env vars selectively:

```sh
poof clone myapp test --env --only API_KEY,FEATURE_FLAGS
poof clone myapp test --env --except DATABASE_URL
poof clone myapp test --env --ask     # interactive per-key confirmation
```

You can also copy env vars between any two projects independently:

```sh
poof env copy myapp myapp-test --all
poof env copy myapp myapp-test --except DATABASE_URL,REDIS_HOST
```

Use `poof env get <name>` to see available keys (comma-separated, ready for `--only`/`--except`).

### Caddy snippets on clones

If the source project has a custom Caddy snippet, clone refuses to guess what to do with it — the snippet usually references the source's own container name (`poof-<source>`), which won't match the clone. You must choose explicitly:

```sh
poof clone myapp test --caddy-yes   # copy the snippet verbatim — you fix references afterwards
poof clone myapp test --caddy-no    # create the clone without a snippet
```

For the common "frontend has an `/api/*` proxy to a backend" case, re-cast the proxy after cloning with `poof spell proxy myapp-test/api myapp-test-engine` (see Spells below).

## CI modes

The `--ci` flag controls how Poof! sets up GitHub Actions for a project:

- **`--ci yes`** (default) — a standalone push-triggered workflow at `.github/workflows/poof-auto-ci-<name>.yml`, on the project's configured branch. Every push to that branch builds, pushes to GHCR, and triggers a deploy. The branch must already exist on GitHub; if it doesn't yet, push it and run `poof refresh <name>`. The workflow can also be run by hand from the Actions tab (or `poof deploy <name> --dispatch`); given a `tag`, it redeploys that image without rebuilding.
- **`--ci no`** — Poof! does not touch the repo. You're on your own for triggering deploys (call `POST /projects/<name>/deploy` from anywhere).
- **`--ci callable`** — Poof! commits a *reusable* workflow (`on: workflow_call`) instead. You write your own outer workflow that runs tests/lint/matrix builds and then calls this one. Useful when Poof's deploy step is one stage of a larger pipeline. The calling job must grant the permissions the reusable workflow needs: `permissions: { contents: read, packages: write, id-token: write }`.

```sh
poof add myapp --ci callable        # reusable workflow
poof configure myapp --ci no        # stop managing CI for this project
```

### How a deploy authenticates

The generated workflow stores no secret. At deploy time the job asks GitHub for an OIDC token (a short-lived JWT naming the repository, audience = the server's `public_url`) and sends it as the bearer token; the server verifies the signature against GitHub's published keys and checks that the repository matches the project and that the run is on the project's configured branch (a workflow on any other branch, a tag or a pull request is refused). The job's own `GITHUB_TOKEN` travels in the `X-Poof-Registry-Token` header so the server can pull the freshly pushed image; it is used for that one pull, never stored, and GitHub revokes it when the job ends. Restarts and rollbacks use images already on disk.

A manual `poof deploy` therefore pulls anonymously, which is fine for a public image or one still on the host. For a private image that is gone from the host, `poof deploy <name> --image <ref> --dispatch` runs the workflow with that tag: the job pulls it with its own token and the server never needs a registry credential.

A repository's numeric id is pinned the first time it deploys a project: a repo deleted and recreated under the same name cannot take over the project.

Per-repo `POOF_TOKEN` secrets are gone (v0.42): a workflow still sending one gets a 401 saying so. `poof refresh <name>` regenerates a Poof-managed workflow; a hand-written one needs `id-token: write` and the OIDC bearer shown in `poof ci print <name>`.

## Refreshing GitHub config

Re-generate the workflow file for a project:

```sh
poof refresh myapp
poof refresh --all      # after a workflow-template change
```

Useful after template changes or server upgrades. Skips the workflow commit if the file is already up to date.

## Pause & resume

Take a project offline immediately — e.g. while investigating an abuse report — without deleting anything:

```sh
poof pause myapp      # 503 on every route, container stopped
poof snapshot myapp   # optional: preserve the container for forensics
poof resume myapp     # exact previous state restored
```

**Pause** does two things: every route on the project's domain responds 503 (the custom Caddy snippet is withheld too), and the container is **stopped** — not removed — so a compromised workload can't keep making outbound calls, and its writable layer survives for investigation. The registration (repo, port, domain, env vars, snippet) stays untouched. `poof status` and `poof list` show `paused` as a distinct status.

**Deploys while paused are staged**: the new container is created (image pulled, config applied) but not started, and the deployment is recorded as `staged`. This lets you apply a fix *before* going back online — the fix is what starts when you resume. Staged deployments become rollback candidates only after they've successfully started once.

**Resume** starts the container (the staged one, if a deploy happened meanwhile), clears the flag, and restores the exact previous routing. If the container fails to start, the project still resumes — same outcome as pushing a broken image — and the staged deployment is marked `failed`.

**Snapshot** (`poof snapshot <name>`) preserves evidence at any point: the container's writable layer is committed to a local image (`poof-snapshot/<name>:<timestamp>`) and its logs + `docker inspect` output are dumped under `/var/lib/poof/snapshots/` on the server. Works on stopped containers, doesn't disturb anything, and snapshot images are never touched by GC. Note the inspect dump includes the container's env vars — treat the snapshot dir as sensitive.

## Static sites

For projects that just serve files, skip the container entirely — Caddy serves the files directly from disk. Faster, no RAM, no runtime to crash.

```sh
poof add mysite --static                    # serve repo contents as-is
poof add mysite --static --spa              # SPA: add try_files fallback to /index.html
poof add mysite --static --spa --build      # build first via Dockerfile, then serve
```

**`--static`** turns off the container path. New versions come from CI: on each push to the configured branch, the generated workflow tars the checkout (or, with `--build`, the `/poof` output of the Dockerfile) and uploads it; Poof! extracts it into a new version directory and points Caddy at it. Old versions are kept on disk subject to the GC policy.

`poof deploy mysite` never uploads anything. It re-points the site at its latest successful version still on disk, and fails if there is none. To publish a local folder by hand, name it:

```sh
poof deploy mysite --from ./dist             # refuses unless ./dist/index.html exists
poof deploy mysite --from ./files --no-index # a site without an index.html
```

`--from` prints the folder, file count and size before uploading, and never sends `.git`. There is no default folder: running it from the wrong directory is how a repo's source ends up served as a website.

Paths with a segment starting with a dot (`/.github/…`, `/.gitignore`, `/x/.env`) answer **404** on every static site, since the files come from a repo checkout; `/.well-known/` is exempt and served normally.

**`--spa`** adds a `try_files {path} /index.html` fallback so client-side routes fall back to `index.html`. Required for React/Vue/Svelte SPAs. The fallback is generated inside a catch-all `handle` block placed after your custom Caddy snippet, so `handle` routes in the snippet (an `/api/*` reverse_proxy, a WebSocket route) take precedence and compose cleanly with `--spa`.

**`--build`** runs a Dockerfile in the repo to *produce* the static files (useful when the source needs a build step — Vite, Astro, etc.). The Dockerfile must output to `/poof`; everything in `/poof` is what gets served. Combine with `--static` (and optionally `--spa`).

```dockerfile
FROM node:24 AS build
WORKDIR /app
COPY . .
RUN npm ci && npm run build

FROM scratch
COPY --from=build /app/dist /poof
```

The image is never run — it only exists so Poof! can extract `/poof` from it.

Convert an existing project to static:

```sh
poof configure mysite --static --spa
git push                     # configure stopped the container; CI uploads the first version
```

Revert back to a container:

```sh
poof configure mysite --no-static
```

## Monorepos

Use `--folder` to point at a subdirectory containing the Dockerfile. The generated GitHub Actions workflow scopes its trigger (and its build context) to that folder — changes to other folders don't redeploy this project.

```sh
poof add myapp-frontend --folder frontend/
poof add myapp-backend  --folder backend/ --port 3000
```

Both projects share the same repo but redeploy independently when their respective folder changes. Combined with `--static` you get a typical fullstack monorepo:

```sh
poof add web --folder web/ --static --spa --build   # SPA frontend
poof add api --folder api/ --port 3000              # backend container
poof spell proxy web/api api                        # frontend /api/* → backend, no CORS
```

## Volumes

Persistent volume mounts survive container recreations and redeployments.

```sh
poof volume add myapp /app/data                    # managed mount
poof volume add myapp /var/lib/poof/uploads:/app/uploads    # explicit mount (admin token)
poof volume list myapp
poof volume remove myapp <id>
poof deploy myapp   # redeploy to apply changes
```

**Managed mounts** — only a container path is given. Poof! creates and owns the host directory at `/var/lib/poof/<project>/<container-path>`. When removing a managed volume, you will be asked whether to delete the host data (`--data-delete` / `--data-keep` to skip the prompt).

**Explicit mounts**: `host/path:container/path` format. You control the host directory; Poof! never touches it. Only the global (admin) token may add or remove one, and the host path must be strictly inside the server's data directory (`/var/lib/poof`): `/`, the Docker socket, `..` escapes and the data directory itself are refused with a 400. Mounts that already exist are not re-checked.

## Commit approvals

For projects where nothing should go live without a person saying so:

```bash
poof configure myapp --requires-approval yes   # admin token only
poof approve myapp <full-commit-sha>           # change token or admin
```

With the gate on, a deploy that arrives from the workflow (GitHub OIDC) goes live only if its commit has an approval. The commit is read from GitHub's identity token, not from the request. An approval is single use and expires after one hour. Either order works:

- **Approve first:** the build deploys the moment the workflow reports in.
- **Build first:** the server pulls the image (or stores the static upload) with the job's own token, runs nothing, and records the deployment as `held` (the workflow's deploy call gets a `202`). `poof approve` then deploys that held build at once, from disk.

If the held build was garbage-collected before the approval, `poof approve` says so: re-run the workflow for that commit, and the approval (still valid for the hour) deploys it. Held builds that are never approved are removed by the normal garbage collection. Deploys made with a token (`poof deploy`, `poof rollback`) are not gated: the token level is the control there.

## Per-project tokens

The global API token can do everything. For a teammate, a script or an agent that should only touch one project, create a project token:

```sh
poof token create myapp --level change --name deploy-bot   # printed once, store it
poof token list [myapp]
poof token revoke <id>
```

Tokens start with `poofp_`. Poof! stores only a SHA-256 hash, so a lost token cannot be recovered, only replaced. Removing a project deletes its tokens. Managing tokens needs the global token.

| Level | Valid for | Can do |
|---|---|---|
| `observe` | its own project | read-only: status, CI plan, logs, env keys, volumes, networks, Caddy snippet, version; `poof list` shows only that project |
| `change` | its own project | everything observe can, plus deploy (alongside GitHub OIDC), rollback, refresh, pause, resume, snapshot, set and unset env, `poof configure` (not `--domain`), managed volumes |
| admin (global token) | everything | all of the above, plus add, remove and clone projects, domains, Caddy snippets, networks, redirects, wildcard certificates, `poof config`, GC, server logs, updates, tokens, explicit host-path volumes |

A project token never works on another project (403), and `poof env copy` needs `change` on both projects, so in practice only the global token copies across projects. A request below the required level gets a 403 naming it. To use a project token, put it where the global one goes (`poof config set token -`, or `$POOF_TOKEN`).

## Container flags

Extra `docker create` flags for a project's container (memory and CPU limits, a read-only root filesystem, ...) live in a file **on the server**, edited by hand over SSH:

```
/var/lib/poof/containers/<project>.flags     # <data_dir>/containers/<project>.flags
```

```sh
# TAP: public queries on a shared host
--memory=1g --cpus=1
--pids-limit=256
--read-only --tmpfs=/tmp:rw,size=64m
--security-opt=no-new-privileges
```

Poof! adds them to every container it creates for the project: deploy, rollback, and deploys staged while paused. Edit the file, then `poof deploy <project>` to apply it. No file means no extra flags.

- Docker's own CLI syntax, one or more flags per line, `#` for comments, quotes for values with spaces.
- **Attach values with `=`** (`--memory=1g`, not `--memory 1g`). A bare word is refused, since `docker create` would take it as the image name.
- Flags Poof! sets itself are refused: `--name`, `--network`, `--restart`, `--rm`, env vars (`poof env`) and volumes (`poof volume`).
- A file that cannot be read or parsed fails the deploy with a 400 naming the file and the line, before the running container is touched.

There is deliberately no CLI or API to edit it: a raw flag such as `--privileged` reaches the host, so it takes server access.

## External projects

Route a domain to a container Poof! doesn't manage — one started by Compose, or by hand:

```sh
poof add ws --external my-compose-app:3000
# live at ws.yourdomain.com, no deploys involved
```

Poof! owns the domain, the TLS and the routing; the container stays yours. The attachment to the route's network is recorded like any other network member, so it is re-applied if you recreate the container (`docker compose down && up`) — the route doesn't rot. There's no image, repo, branch or CI, and `deploy` / `rollback` / `snapshot` refuse — there's nothing of Poof!'s to deploy. `poof remove` takes down the route and the network it created, and leaves the container running.

`poof list` shows these with the status `external`, and `poof status` prints the domain and the upstream — Poof doesn't own the container, so it reports no running state for it.

The port defaults to `80`. Registration fails if the container doesn't exist, so a typo is caught immediately rather than showing up later as a 502; a *stopped* container is fine.

The upstream can also be a service on **another machine**, given by IP address (for example over a private network between servers):

```sh
poof add warden --external 10.0.0.3:8901
```

There is no container to check or network to attach, so Poof! only owns the route: the address is not verified at registration (Caddy reports a 502 if nothing answers), and `poof remove` takes down the route alone. Like any project, it is grouped under a registered wildcard certificate, which makes this the way to put a route to another host under the wildcard instead of hand-writing a Caddyfile for it.

## Networks

Every project's container runs on its **own** Docker network (`poof-app-<name>`), shared only with Caddy for routing — projects are isolated from each other by default, so a compromised container has no lateral reach. Attaching an **extra** network lets several projects talk to each other privately — e.g. an API and its worker sharing a backend database that's never exposed publicly.

```sh
poof net create backend --internal   # private network, no external connectivity
poof net ls
poof net add backend api worker      # attach both projects
poof deploy api && poof deploy worker # redeploy to apply
```

`poof-net` itself is off limits: it carries Caddy and the Poof! daemon and nothing else, and Poof! refuses to add members to it. Every project gets its own network automatically; if you want several things on one shared network, create it and attach what it needs.

A network can hold more than projects. `--caddy` attaches the Caddy container, `--poof` attaches the Poof! daemon (for members that call its API internally), and any name Poof! doesn't recognise as a project is treated as a container you manage yourself — from Compose, or started by hand:

```sh
poof net create shared
poof net add shared api my-compose-container  # a project and an unmanaged container

poof net show shared         # what's attached
poof net list api            # which networks a project is on
poof net remove shared my-compose-container
```

> **`--caddy` is reachability, not routing.** It puts Caddy on the network so it *can* dial the members; it writes nothing into the Caddy config, so no domain points anywhere until something publishes a route. To give a container Poof! doesn't manage a domain, use [`poof add --external`](#external-projects) — that does both, in one command. `--caddy` is for the case where you publish the route yourself with `poof caddy set`.

A project's own network (`poof-app-<project>`) is a valid target too: attaching an unmanaged container there is how it becomes reachable as a `poof spell proxy` upstream. `poof spell proxy` does it for you when the target is a `<container>:<port>`.

Poof! records every attachment as desired state and **re-applies it**, so membership survives containers being recreated — unlike a one-off `docker network connect`, which is lost the moment that happens. Attaching takes effect immediately; no redeploy needed.

**`--internal`** networks have no external connectivity (no egress, nothing published) — ideal for backend-only traffic between containers.

Detach with `poof net remove <project> <id>` (the ID comes from `poof net list <project>`). Deleting a network with `poof net delete <name>` is refused while any project is still attached; it removes only Poof!'s record and leaves the underlying Docker network in place (it may hold non-Poof endpoints — remove it yourself with `docker network rm` if you want it gone).

Networks are not supported for static projects (they have no container).

## Domain redirects

Redirects send one domain to another with a 301, independent of any project:

```sh
poof redirect add www.mysite.com mysite.com
poof redirect list
poof redirect delete 1
```

## Wildcard certificates

By default Caddy obtains one certificate per domain, and every certificate is published in public [Certificate Transparency](https://certificate.transparency.dev/) logs: anyone can list every hostname you have ever served (`crt.sh` → `%.yourdomain.com`). Registering a zone serves all its direct subdomains under a single `*.<zone>` certificate instead, so new projects never put their names in those logs:

```sh
poof wildcard-certificate add yourdomain.com
poof wildcard-certificate list
poof wildcard-certificate delete yourdomain.com
```

- **Grouping is automatic.** Every project, redirect and the Poof! API itself whose domain is exactly one label below the zone (`app.yourdomain.com`) is routed under the zone's wildcard, from the moment the zone is registered. There is no per-project opt-out.
- **One label only**, because that is what a wildcard certificate covers: the zone itself (`yourdomain.com`) and deeper names (`docs.team.yourdomain.com`) keep certificates of their own. Register `team.yourdomain.com` as a zone too to cover the latter.
- **It needs the DNS-01 challenge.** Caddy must be built with the DNS provider's module (`--dns`, default `cloudflare`), and the provider's API token must be set in the Caddy container's environment (`--token-env`, default `CLOUDFLARE_API_TOKEN`), with permission to edit the zone's DNS. Poof! cannot check the token: a missing or under-scoped one leaves every site under the zone without a valid certificate.
- **Names already logged stay public.** This prevents future leaks only; a certificate issued before the zone was registered is in the logs for good.
- **Unknown names get a 404.** With a wildcard, any name under the zone has valid TLS, so names nothing is registered for answer 404.
- **Registration is checked first.** Every site moves into one wildcard block, so the resulting config is validated with Caddy before the zone is stored. A snippet that cannot live inside it (site-level directives such as `tls` or `log`) makes registration fail, and nothing is saved.
- **Deleting a zone** gives each of its sites a certificate of its own again, which publishes all their names. It asks for confirmation (`--yes` to skip).

Explicit site blocks in manual Caddyfiles (`/etc/caddy/conf.d`) take precedence over the wildcard and keep their own certificates.

## Caddy

Caddy fronts every project — it terminates TLS (auto-renewed via ACME), routes hostnames to the right container, and handles `poof redirect` rules. Poof! regenerates the active Caddy config after every project change. You can extend that config without editing it directly, in two ways: per-project snippets (preferred) and manual drop-in files (for services Poof! doesn't manage).

### Access logs

Every site block Poof! generates logs its requests as JSON lines to `/data/logs/access.log` inside the Caddy container (Caddy's persistent volume), rolled at 50 MiB with 5 files kept. A wildcard zone logs at the block level, so requests for names nothing is registered for (the 404 catch-all) are recorded too: that is where scanners show up. Access logs are kept out of `docker logs`, which carries only Caddy's own events. Manual drop-in files are not covered; add a `log` line to them if you want their traffic in the same file.

### Per-project snippets (preferred)

Attach a custom Caddy snippet to a project. The snippet is merged into the project's site block, so it runs alongside (or instead of) the route Poof! generates.

```sh
poof caddy get <name>      # download the current snippet to a local file for editing
poof caddy set <name>      # push the edited file back to the server
poof caddy delete <name>   # remove the snippet (Poof's default route returns)
poof caddy list            # list projects that have a custom snippet
```

A snippet is checked before it is stored: Poof! renders the config it would produce and asks Caddy to adapt it, so a syntax error comes back as an error on the command instead of a stored snippet that breaks the next reload. If Caddy cannot be reached the snippet is **not** stored either — unverifiable is not the same as valid. Pass `--no-validate` to skip the check and store it regardless.

Typical uses: a `/api/*` reverse_proxy to a sibling backend, a `try_files` directive for clean URLs on a static site, a `header` rule for CORS or caching. For the most common patterns, **prefer a Spell** (next section) — they generate the same snippets but you don't have to write the Caddy yourself.

### Manual Caddyfiles (for non-Poof services)

For services that Poof! doesn't manage at all (e.g. WordPress in a separate Compose stack), drop a `.Caddyfile` into the static config directory (default: `/etc/caddy/conf.d/`). Poof! imports these via Caddy's `import` glob, and they survive every reload.

```caddyfile
# /etc/caddy/conf.d/wordpress.Caddyfile
mysite.com, www.mysite.com {
    reverse_proxy wordpress:80
}
```

The directory must be visible inside the Caddy container (mount it as a volume). An empty directory is fine.

## Spells

Spells are named recipes built on top of plain Poof commands. They exist to keep the flag surface of `poof add` / `poof configure` small: instead of growing a new flag for every minor variation, a small composite tweak gets a named spell.

```sh
poof spell                       # list available spells
poof spell <name> --help         # what a spell does
```

Today there's one spell — `proxy` — and it produces a per-project Caddy snippet (the same kind you'd manage by hand with `poof caddy set`). Future spells will likely produce similar artefacts.

### `poof spell proxy <source> <target>`

Install a Caddy `reverse_proxy` on `<source>` pointing at `<target>`. Useful for fronting a backend through the frontend's own domain to sidestep CORS, or routing a domain to a container that isn't managed by Poof!.

**Source** — must reference an existing project:

```
<project>          whole domain proxies
<project>/<path>   path on the project's domain proxies; rest falls through
```

**Target**:

```
<project>            another Poof project — container + port resolved automatically
<container>:<port>   any container on a network Caddy is attached to. For a
                     hand-managed container, connect it to the source project's
                     network first: docker network connect poof-app-<source> <container>
```

```sh
# Frontend at project-dragon.yourdomain.com proxies /api/* to the backend, no CORS
poof spell proxy project-dragon/api backend-supernova

# Route a domain to a non-Poof container (e.g. one started by Compose)
poof spell proxy my-site my-compose-app:3000
```

By default, the source path is stripped before forwarding so the backend doesn't need to know it's mounted under `/api`. Pass `--keep-prefix` if your backend expects the prefix.

**Spells refuse to overwrite an existing Caddy snippet.** If the source project already has one — from a previous cast or hand-written — the spell errors and tells you how to clear it:

```
$ poof spell proxy project-dragon/api backend-supernova
Error: project "project-dragon" already has a Caddy snippet.
  View it:   poof caddy get project-dragon
  Clear it:  poof caddy delete project-dragon
```

This is deliberate: re-casting or accumulating multiple proxies on one project means deleting first. The trade-off is no silent data loss — the spell never edits content you might have authored or previously cast.

### `poof spell clean-urls <project>`

Install a `try_files` snippet so a request for `/about` serves `/about.html` if it exists — bare-name URLs for static sites generated as flat HTML directories.

```sh
poof spell clean-urls docs
```

Like `proxy`, refuses to overwrite an existing snippet; clear with `poof caddy delete <project>` first.

## Garbage collection

Every deploy pulls a fresh Docker image. Without cleanup, disk fills up fast (production saw 342 images / 41 GB before GC existed). Poof! keeps the **N most recent images per project** and deletes the rest.

Retention is one global number. There are no per-project policies and no age-based rules: the only question GC answers is "how many builds back do you want to be able to roll back to", and that answer is rarely different per project.

**Run on demand:**

```sh
poof gc myapp                       # GC one project
poof gc --all                       # GC every project + sweep orphans
poof gc myapp --keep 5              # override retention for this run only
poof gc --all --dry-run             # show what would be deleted, don't delete
```

**Configure** (GC also runs automatically after every deploy):

```sh
poof gc set --keep 5                # keep the 5 most recent images per project
poof gc status                      # show the current policy
poof gc off                         # disable automatic GC
poof gc on                          # re-enable it, keeping the same count
```

Without configuration the built-in default is `keep 3`. Images backing a **running container on any project** are never deleted — one image repo is often deployed by several projects (a test and a prod copy), and untagging one that another project is running would leave it shown as a bare image id. `--all` also sweeps **orphan images**: images Poof! deployed previously but whose project has since been deleted, renamed, or converted to static.

Snapshot images (`poof-snapshot/*`) are never touched.

## Troubleshooting & gotchas

- **Container-affecting changes require a redeploy.** Env vars, volumes, networks and port are applied at container (re)creation — after `poof configure`, `poof env set`, `poof volume add`, or `poof net add`, run `poof deploy <name>` for the change to take effect.
- **DNS must NOT be proxied through Cloudflare** (or any proxy that terminates TLS) if Caddy is to obtain certificates via ACME. Set the records to DNS-only (`proxied = false`).
- **Custom domains need their own DNS records** pointing at the server. The wildcard record only covers subdomains of the root domain.
- **Auth or connection errors from the CLI?** Run `poof troubleshoot` — it probes config, DNS, TCP, TLS, HTTP and auth in order and names the first thing that fails. With multiple servers, make sure the right profile is active (`--profile <name>` or `POOF_PROFILE` + `--profile-env`).
- **Project names must be valid hostnames.** A project becomes a container named `poof-<name>`, which Caddy resolves by DNS. Names are restricted to what RFC 1123 allows for a hostname — letters, digits, hyphens and dots, with each dot-separated part starting and ending alphanumerically. `poof add` rejects anything else up front, because the failure mode is otherwise miserable to diagnose: Docker's own DNS is permissive enough that the name resolves fine from inside a container, while every request proxied through Caddy returns 502.
- **Running out of networks?** `all predefined address pools have been fully subnetted` means Docker exhausted its address pools — its defaults only allow 31 networks, and Poof uses one per project. `poof install` configures a larger pool; see [Requirements](#requirements).
- **"GitHub not updated" after `poof add`?** The project is registered; only the workflow file is missing. The command printed the links to add it in a browser, or set up a credential (see *GitHub access*) and run `poof refresh <name>`.
- **Agents / automation:** the HTTP API behind the CLI is bearer-token authed and not a stable public surface — drive Poof! through the CLI. A box or CI job exports `GH_TOKEN` for the workflow commits and feeds the credentials passphrase, if any, through `--passphrase-stdin`.

## License

[Mozilla Public License 2.0](https://www.mozilla.org/MPL/2.0/) + [Commons Clause](https://commonsclause.com/).

Free to use, modify, and self-host. The Commons Clause restricts re-selling Poof! itself (e.g. as a hosted product whose value derives substantially from Poof!) without a separate agreement. See the [LICENSE](LICENSE) file for the full text.
