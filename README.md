# openwrt-feed-builder

Collects OpenWrt packages from HTTP sources and builds a signed custom feed —
opkg (`.ipk`, `Packages`) for 24.10 and older, apk (`.apk`, `packages.adb`)
for 25.12 and newer, several branches side by side in one tree (see
[OpenWrt 25.12 / apk](#openwrt-2512--apk)). Raw upstream binaries (a `type: binary`
source) are repacked into locally built packages — e.g. the mihomo binary
gunzipped to `/opt/clash/bin/clash` with mode 0755 — so plain files from the
internet install like regular packages, both via the ImageBuilder and via an
ASU server. A [`type: sdk` source](#compile-packages-with-the-openwrt-sdk)
builds packages from source in Docker, including kernel modules for which
upstream provides no matching binary.

## Build

```sh
make build     # go build -> ./openwrt-feed-builder
make test              # gotestsum, -race (ARGS=... for go test flags)
make test.config       # check XDG settings and publish with stubbed commands
make test.checks       # check Git and coverage error handling
make test.repeat       # every test twice in one process, shuffled order
make test.coverage     # + artifacts/coverage.{out,html}, GO_TEST_COVERAGE_THRESHOLD
make test.docker       # the same in a golang image (test.docker.coverage, ...)
make test.docker.alpine  # musl image with apk-tools + shellcheck
make lint      # golangci-lint + shellcheck + .gitattributes check + pre-commit hooks (incl. gitleaks)
make lint.fix  # golangci-lint --fix
make go.format # golines + gofumpt + goimports + gci
```

Lint setup: `.golangci.yml` enables all linters (`default: all`) except a few
opinionated ones and `forbidigo` (a CLI prints with `fmt.Print*`); the
complexity limits are raised (cyclop 30, gocognit 50, funlen 150 lines / 60
statements, nestif 8) and the add.sh templates are exempt from dupword/lll. golangci-lint is pinned via `go run`
(`GO_GOLANGCI_LINT_CMD=golangci-lint` to use a local binary), pre-commit runs
through `uvx`. The generated `add.sh` scripts are shellchecked by the test suite
when shellcheck is installed.

CI (`.github/workflows/ci.yml`) runs the linters, `make test.coverage` on the
runner and `make test.docker.alpine`, where the apk-tools and shellcheck tests
run too. When usign is installed, `make test` also signs a temporary package
index using a staged test key, verifies it and checks for changes to the index.
The default CI images do not install usign. Renovate (`renovate.json`) bumps the go.mod requires, the actions, the
pre-commit hook revs and the tool pins of the Makefile (golangci-lint,
gotestsum, pre-commit, the alpine of the musl test image); the `go` directive
is bumped by hand, `test.docker` takes its golang image tag from it.

Single static binary. Dependencies: `github.com/spf13/cobra`, `gopkg.in/yaml.v3`,
`github.com/ulikunitz/xz`.
Feeds for 25.12+ branches additionally need apk-tools ≥ 3 and fakeroot on the
build host (see below).

## Use

```sh
./openwrt-feed-builder -c config.yaml build [--refresh] [--full] [--sign] [--reindex] [--index-script PATH] [--only TYPE_OR_NAME[,...]]
./openwrt-feed-builder -c config.yaml indexdiff [--script scripts/ipkg-make-index.sh]
./openwrt-feed-builder -c config.yaml sign     # (re)sign an existing tree in place
./openwrt-feed-builder -c config.yaml verify   # validate every signature + repo.pub
./openwrt-feed-builder -c config.yaml howto    # print how to add the feed on a router
./openwrt-feed-builder -c config.yaml serve
./openwrt-feed-builder genkey [--secret keys/secret.key] [--public keys/public.key]
./openwrt-feed-builder genkey --apk [--secret keys/apk-private.pem] [--public keys/apk-public.pem]
./openwrt-feed-builder --version
./openwrt-feed-builder help <command>    # every command has --help
```

`-c/--config` (default `config.yaml`) goes anywhere on the command line.
Output is coloured yay-style (`::` sections, `==>` sources, yellow `WARNING:`,
red `ERROR:`) when stdout is a terminal; `--color` / `--no-color` force it,
`NO_COLOR` or `TERM=dumb` turn it off.
Ctrl-C / SIGTERM cancel running downloads and SDK builds and stop `serve`
gracefully.

`build` writes an UNSIGNED tree by default (an unsigned rebuild also drops the
now-stale `Packages.sig` from every dir it touches). Signing is either opt-in
per build (`--sign`) or a separate step: `sign` signs every `Packages` index
under `output_dir` and regenerates `repo.pub` / `add.sh` with the key baked
in, touching nothing else — it also covers trees built on a host without the
keys and re-signing after a key rotation. `verify` is the read-only check:
every `Packages` must have a `Packages.sig` that verifies against
`sign.public_key` and the served `repo.pub` must match that key; non-zero
exit otherwise (fits a pre-`publish` hook).

`build` is incremental by default: it merges into the existing output tree and
skips packages whose bytes are already in place (no copy / re-index / re-sign).
When a package ships a newer version, its older `.ipk` files in the same dir
are pruned and the index rebuilt; a release dropped from `layout.version`
loses its `<release>/` dir (and `packages-<branch>/` once the branch has no
release left); packages no longer produced by any source stay until a
`--full` build rebuilds the tree from scratch (staged + atomically swapped).
Cached downloads are validated against the metadata the source exposes and
re-fetched on mismatch. `--only` selects which sources contribute to the
feed. With the incremental default the rest of the feed stays as-is.
`--reindex` regenerates the index of every feed dir, not just the touched
ones — use after an index-format change.

The `Packages` indexes are normally generated natively. For debugging there
are two escape hatches built on the official OpenWrt generator (vendored
verbatim from the `openwrt-24.10` branch as `scripts/ipkg-make-index.sh`; the
builder shims its `mkhash` / GNU `stat` host-tool dependencies, so it runs on
macOS too): `build --index-script scripts/ipkg-make-index.sh` builds the tree
with the official script instead, and `indexdiff` regenerates every index
both ways and prints a unified diff per feed dir. It uses the system temporary
directory for the comparison. A custom script must leave the feed tree untouched.
Expected deviations of the script: control fields pass through unstripped
(`Source*`, `Maintainer` — the native indexer drops them because opkg's
prefix-matching parser corrupts its package blob on `SourceName` /
`SourceDateEpoch`), no `MD5Sum`, and packages named `kernel` / `libc` are
skipped.

How a cached download / build is considered up to date, per source type:

| source type  | cache validation                                                        |
|--------------|-------------------------------------------------------------------------|
| `feed`       | size + SHA256 from `Packages`; size only from `packages.adb`            |
| `github`     | asset size from the Releases API                                        |
| `github_dir` | file size from the Contents API                                         |
| `ipk`        | file exists in the cache (URL is the key; no upstream metadata)         |
| `html`       | file exists in the cache (URL is the key; no upstream metadata)         |
| `binary`     | asset cached by URL; the .ipk/.apk is rebuilt deterministically         |
| `sdk`        | completed package count per source settings, image, release and target  |

One `build` at a time can use a given `cache_dir`. Both `build` (including
`--reindex`) and `sign` lock `output_dir` exclusively. A command that
encounters a busy lock exits immediately. A build holds both locks from
collection through cache cleanup. Signing takes the output lock before
looking for indexes and holds it until it finishes writing the signatures,
public key copies and install scripts.
The empty `.<output-name>.feedbuilder.lock` beside the output directory
stays in place across full tree replacements. Leave the file there.
For parallel builds use separate cache and output directories.

Readers (including `indexdiff` and `verify`), `make publish` and `make fetch`
do not take these locks. Wait for all writes to finish before reading or
copying a feed. Keep the source unchanged until the command finishes,
including the whole interval from verification through the end of rsync
for `make publish`. Keep other writers away from the destination during
rsync. Run `make fetch` only after the remote build finishes, then wait
for rsync to finish before reading, building or signing the local feed.

Everything re-fetches/rebuilds with `--refresh`. Placed feed files are compared
by SHA256 against the routed package, so an unchanged package never touches its
feed dir. The helpers a build regenerates every run (`add.sh`, `repo.pub`,
`repo-apk.pem`) are rewritten only when their content changes, so `publish`
(rsync by size and mtime) leaves them alone too. A signed `packages.adb` is
the exception: its ECDSA signature differs on every `sign`, so the apk
indexes are sent after each signing run; usign signatures are deterministic.

Assets whose file name already rules them out are not downloaded at all: a
name carrying an architecture outside `architectures:` or a target outside
`targets:` (`<pkg>_<ver>_<arch>[_<target>_<subtarget>]`), or an extension no
carried branch uses (`.apk` without a 25.12+ release, `.ipk` for a source
pinned to 25.12). Names without a recognizable architecture are downloaded and
filtered by their metadata as before.

The cache does not grow forever: after a build that visited every source (no
`--only`, no failed source or index) every entry the run did not use is
removed — downloads of URLs no source resolves to any more, repacked binaries
and UPX results of old versions, sdk builds of combinations no longer
configured. Only file names the builder itself creates are touched.

See `config.example.yaml` for the config format.

## Compile packages with the OpenWrt SDK

Copy the AmneziaWG example from `config.example.yaml` into your config,
enable it and check that its releases appear under `layout.version`.

```sh
./openwrt-feed-builder -c config.yaml build --only sdk
./openwrt-feed-builder -c config.yaml build --only sdk --refresh
```

By default the builder pulls
`quay.io/openwrt/sdk:<target>-<subtarget>-v<release>` for each combination
of `releases` and `targets`. Omit them to use `layout.version` and the global
targets. When present, each must be a nonempty list, even for one value.
Specify full target/subtarget pairs for SDK builds. Docker runs
Make inside the container.

For a patched kernel or custom vermagic, prepare a matching Docker image
on the build host first. Set `image` to its local name and select one release
and target per source. Even for a custom branch, `releases` identifies the
point release that receives the packages. The image must provide a writable
OpenWrt SDK in `/builder`, Bash, and an unprivileged build user. Feed Builder
uses the local image without pulling it. This example assumes the package
is defined in `sdk-packages/example/Makefile` and the feed carries 24.10.7.

```yaml
sources:
  - type: sdk
    name: example
    image: local/openwrt-sdk:mediatek-filogic-patched
    releases: ["24.10.7"]
    targets: ["mediatek/filogic"]
    local_packages: ./sdk-packages
    packages: [example]
```

`local_packages` resolves relative to the YAML file on the build host.
For each requested package, a matching subdirectory is mounted read-only
under `/builder/package/`. Other packages come from SDK feeds. Sources with
the same image, release, target/subtarget and local package directory share a
container run. Their `feeds` lines and `packages` lists are merged, so use
distinct feed names. Each source applies its own `include` and `exclude` globs.
With the default filters, each requested package must produce at least one
matching package or subpackage. The longest requested prefix in the group
wins, so `tools-extra` counts for `tools` when both `tool` and `tools` are
requested. Explicit `include` globs can select other outputs.

A cache miss or `--refresh` rebuilds the entire group, including when
`--only` selects one member. This keeps the same feeds and dependencies
and lets the next unfiltered build reuse the update. Only the selected
members contribute packages to this run's feed. The previous cache stays
intact until every member succeeds.

The SDK and ccache persist in Docker volumes named `openwrt-feed-sdk-*`,
separate from the completed package cache. A container of the same name
guards its volume against concurrent builds until the packages are copied.
A new image ID, changed feeds or different local mounts select a fresh volume.
Use `--refresh` after rebuilding a tag, editing a local package or changing a
remote feed's contents. A full rebuild exits with an error and keeps the
previous feed if any selected SDK source fails.

Built packages route like the official mirror: kmods (exact kernel dependency)
go under their release's `<release>/targets/<t>/<st>/kmods/<kernel>/`, plain
userspace into the branch-wide `packages-<branch>/<arch>/` feed shared by all
point releases. `release_bound: true` on a source pins its userspace to the
built release too (for tools that must ship in lockstep with their kmod).

### Recovering an interrupted SDK build

After a forced exit such as SIGKILL, a container can keep the SDK name
reserved. Pause builds on this Docker host and wait for any package copies
to finish. A stopped container may still be the source of a copy. Use the
exact `openwrt-feed-sdk-…` name printed with the failed run or shown below.

```sh
docker container ls -a --filter name=openwrt-feed-sdk- --format '{{.Names}} {{.Status}}'
docker volume ls --filter name=openwrt-feed-sdk-
name='REPLACE_WITH_EXACT_SDK_NAME'
docker container inspect "$name"
```

Only if the container belongs to the interrupted build and its status is
`exited`, run `docker container rm "$name"`. Leave active containers alone.
Removing the container retains the named volume for the next build.

To reclaim disk space, inspect the volume and check that Docker lists
its exact name among unused volumes.

```sh
docker volume inspect "$name"
docker volume ls --filter dangling=true --format '{{.Name}}' | grep -Fx "$name"
```

If both checks succeed and the SDK is obsolete, `docker volume rm "$name"`
removes that volume, including its checkout and compiler cache.

## Build cycle (Makefile)

Run `make help` to list the targets. `make verify` checks the generated
feed signatures. Use `make test.config` to test configuration handling with
synthetic files. To preview the command without running the script, use
`make -n test.config`.

Make reads `config.mk` and `config.yaml` from
`${XDG_CONFIG_HOME:-$HOME/.config}/openwrt-feed-builder/`. To use another
directory, set `XDG_FEED_BUILDER`. Start with `local.mk.example` for the
deployment and publication destinations and `config.example.yaml` for the
feed. Optionally link the XDG directory to `~/sync/openwrt/feed-builder/`
on trusted workstations. Keep private signing keys outside the shared folder.

Before switching configurations, save any checkout copies of `local.mk` and
`config.yaml`. Make reads `local.mk` after the workstation settings regardless
of its age. Check `make -n deploy.diff` and `make -n publish.diff` with your
usual overrides. Read the actual destination in the final rsync command.
Earlier checks also print example addresses in dry runs. A destination of
`/` or an empty string means you still need to set it.

Choose a nonempty directory path without whitespace. Before deployment,
compare the checkout YAML with the selected source. A newer checkout copy
wins even after you switch directories. Keep a working checkout copy because
deployment uses `rsync --delete`.

Edit the synced YAML when using a managed configuration. Make refreshes the
checkout copy of `config.yaml` when the source is newer, so local edits can
be overwritten. This also happens before `make deploy.diff`, which previews
the transfer over rsync. Use `make -n deploy.diff` to print the planned
commands without copying the YAML or contacting the host.
`make deploy` sends the checkout copy to the build host.
Without the XDG files, keep your own `config.yaml` and `local.mk`.

The builder resolves relative output, cache and signing key paths from the
directory of the YAML path passed to `-c`. With the default copy this is the
checkout. For example, `make feed FEED_CONFIG=/srv/feeds/config.yaml` resolves
`output_dir: ./output/releases` to `/srv/feeds/output/releases`.

Make reads `PUBLISH_SRC` separately for verification, fetching and publishing.
Use the same path relative to the checkout on both hosts, without a trailing
slash. `make fetch` appends it to both checkout roots. In the example above,
`PUBLISH_SRC := output/releases` works if `/srv/feeds` is the checkout root
or the checkout's `output/` links to `/srv/feeds/output/`.

```sh
make feed           # build the feed (FEED_ARGS="--full --sign --only sdk" for flags)
make sign           # sign the tree in place
make verify         # validate signatures (publish runs it automatically)
make howto          # print how to add the feed on a router
make serve          # serve the feed over HTTP
make genkey         # generate the usign keypair
make genkey.apk     # generate the apk (25.12+) EC keypair
make deploy         # sync this repo -> DEPLOY_DEST (build host); deploy.diff = dry run
make fetch          # pull the generated output/releases/ <- DEPLOY_DEST; fetch.diff = dry run
make publish        # push output/releases/ -> PUBLISH_DEST (web server); publish.diff = dry run
```

### Build and sign on one host

Run these commands on a host with access to the signing keys.

```sh
make feed FEED_ARGS="--sign"   # build + sign (or: make feed && make sign)
make verify                    # every index / key / add.sh ok
make publish.diff              # what would change on the web server
make publish                   # runs verify again, then pushes output/releases/
make howto                     # the commands / feed lines for the routers
```

Needs usign (24.10 signing), apk-tools >= 3 (25.12 indexes and signing),
fakeroot (`binary` sources as .apk), upx (sources with `upx:`) and Go.
Only `sdk` sources require Docker.

### Build remotely and sign on a separate host

Preview the transfer with `make deploy.diff`. Replace the build host and
checkout path in the SSH command with the configured destination.

```sh
make deploy                                  # code + config to the build host
ssh build-example 'cd /srv/src/openwrt-feed-builder && go run ./cmd/openwrt-feed-builder build'
make fetch                                   # unsigned feed (output/releases/ only) back here
make sign                                    # sign it with the local keys
make verify
make publish                                 # feed to the web server
```

`make deploy` excludes `keys/`. Keep private signing keys on the signing
host. The remote build produces an unsigned tree that `make fetch` retrieves
for local signing. The build host's `.cache/`, `output/` and `keys/` are
protected from `--delete`. Deployment compares file contents by checksum
and updates `local.mk` and `config.yaml` even if their sizes and timestamps
are unchanged. A missing file in the sending checkout leaves the
corresponding build host copy in place.

The feed tree is `output/releases/` (`output_dir`; `PUBLISH_SRC` in the
Makefile names the same path). `output/` and `.cache/` may be symlinks to a
disk or a subvolume outside the checkout; `releases` itself must stay a real
directory — `build --full` swaps it by renaming next to it, and `publish`
would send a link instead of the tree. Its name is the one the feed gets
under `PUBLISH_DEST`.

### Moving an existing feed

To keep the old layout, use `output_dir: ./releases` in `config.yaml` and
`PUBLISH_SRC := releases` in `local.mk` on both hosts.

To adopt the default layout, pause builds, signing, fetches and publication.
Check where `output/` points before moving anything. From each checkout
that still has the old tree, run this once, locally and on the build host.
Deployment excludes both trees.

```sh
test -d releases && test ! -L releases &&
    mkdir -p output &&
    test ! -e output/releases && test ! -L output/releases &&
    mv releases output/
```

If a check fails, stop and inspect both paths. Keep existing trees separate
until you have compared their contents. Once both trees are in place, use
`output_dir: ./output/releases` and `PUBLISH_SRC := output/releases` on both hosts.
Review `make fetch.diff` before `make fetch`, which uses `--delete`.

## Signing (usign)

`genkey` and feed signing shell out to `usign`. Install it first.

- Debian/Ubuntu: `apt install signify-openbsd` (binary may be `signify-openbsd`)
- OpenWrt itself: `opkg install usign`
- macOS (no Homebrew formula) — build from source; needs only a C compiler,
  no cmake:

  ```sh
  git clone --depth 1 https://git.openwrt.org/project/usign.git
  cd usign
  cc -O2 -std=gnu99 -o usign ed25519.c edsign.c f25519.c fprime.c sha512.c main.c base64.c
  mkdir -p ~/.local/bin && cp usign ~/.local/bin/    # ensure ~/.local/bin is on PATH
  ```

Then generate a keypair and enable signing:

```sh
openwrt-feed-builder genkey            # writes keys/secret.key, keys/public.key, prints the key id
```

```yaml
sign:
  enabled: true
  secret_key: ./keys/secret.key
  public_key: ./keys/public.key
```

The secret key can also come from a command instead of a file — its stdout is
the key, staged in a private temp file only for the build. Set either
`secret_key` or `secret_key_cmd`, not both:

```yaml
sign:
  enabled: true
  secret_key_cmd: "pass show openwrt/feed-secret-key"
  public_key: ./keys/public.key
```

The generated `add.sh` installs the public key on the router
(`/etc/opkg/keys/<key-id>`), so a signed feed passes opkg's `check_signature`
without touching the router's global setting.

## OpenWrt 25.12 / apk

25.12 replaced opkg with apk-tools v3: packages are `.apk` files in the ADB
format, every feed dir carries one `packages.adb` index with the signature
embedded, routers list feeds in `/etc/apk/repositories.d/customfeeds.list`
(one `.../packages.adb` URL per line) and trust PEM keys from
`/etc/apk/keys/`. The directory layout is the same as before
(`packages-25.12/<arch>/<feed>/`, `25.12.x/targets/<t>/<st>/{packages,kmods/<kernel>}/`).

`layout.version` may list releases of several branches; each branch gets its
own tree in its own format:

```yaml
layout:
  version: ["24.10.8", "25.12.5"]
```

Which branch a package lands in:

1. the branch of its source's release — a github tag matching a
   `layout.version` entry (`tags: [v24.10.8, v25.12.5]` routes each tag's
   assets into its release), `kmod_version:`, or an sdk build's release;
2. else the source's `openwrt: "25.12"` pin;
3. else every carried branch of the package's format: `.ipk` files go to the
   opkg branches, `.apk` files to the apk branches. A package that fits no
   carried branch is skipped with a note.

Source file patterns (`asset_match`, `pattern`, a `github_dir` URL without a
glob) default to the formats the branches need: `*.ipk`, `*.apk` or
`*.[ai]pk`. A `feed` source reads `packages.adb` as well as `Packages[.gz]`.
`binary` sources are packaged once per format (`.apk` version
`<version>-r<revision>`; the version must be a valid apk version), `sdk`
sources harvest whatever the SDK of each release produced.

Package metadata is read natively; writing ADB shells out to apk-tools v3
(`apk_tool:` in the config, default `apk` on PATH):

| step                   | tool                                       |
|------------------------|--------------------------------------------|
| index                  | `apk mkndx` (unsigned)                     |
| signing (`sign`, `--sign`) | `apk adbsign --sign-key <apk key>`     |
| `verify`               | `apk verify` against `sign.apk_public_key` |
| `binary` sources       | `fakeroot apk mkpkg` (files owned by root) |

Get it from Arch `pacman -S apk-tools`, Alpine ≥ 3.23, or use an OpenWrt 25.12
SDK's `staging_dir/host/bin/apk`. On the build host that means apk-tools +
fakeroot alongside Docker. The signing host also needs apk-tools.

apk signs with an ECDSA P-256 key, not usign:

```sh
openwrt-feed-builder genkey --apk      # keys/apk-private.pem + keys/apk-public.pem
```

```yaml
sign:
  enabled: true
  secret_key: ./keys/secret.key          # usign, opkg branches
  public_key: ./keys/public.key
  apk_secret_key: ./keys/apk-private.pem # EC, apk branches (or apk_secret_key_cmd)
  apk_public_key: ./keys/apk-public.pem
```

The public key is served as `repo-apk.pem`; the 25.12 `<release>/add.sh`
installs it as `/etc/apk/keys/<feed_prefix>.pem`, writes the feed URLs into
`/etc/apk/repositories.d/customfeeds.list` and runs `apk update`. An unsigned
apk feed needs `apk --allow-untrusted`.

## Source layout

Standard Go layout: a thin `cmd/` entry point, the cobra command tree in
`internal/cli`, all logic in `internal/feedbuilder`.

```
cmd/openwrt-feed-builder/main.go   # signal context, runs cli.NewRoot()
internal/cli/                      # cobra commands: flags -> feedbuilder calls
internal/feedbuilder/              # all logic (package feedbuilder)
```

| Go file (in `internal/feedbuilder/`) | role                                   |
|--------------------------------------|----------------------------------------|
| `build.go`       | the build command, one method per step |
| `commands.go`    | sign / verify / howto / serve / genkey / indexdiff + helpers |
| `errors.go`      | sentinel errors                        |
| `osutil.go`      | exec / file / cleanup helpers          |
| `config.go`      | YAML config load + validate            |
| `sources.go`     | resolve sources to .ipk/.apk URLs      |
| `binary.go`      | type binary: repack raw files as .ipk/.apk |
| `sdk.go`         | SDK batch planning and package cache   |
| `sdk_docker.go`  | SDK container execution and cleanup    |
| `download.go`    | retrying HTTP client + on-disk cache   |
| `ipk.go`         | ar/tar parsing of .ipk + control       |
| `index.go`       | Packages/Packages.gz + index.json + usign signing |
| `apk.go`         | ADB (.apk / packages.adb) reader + apk-tools wrappers |
| `layout.go`      | output dir layout + target detection   |
| `version.go`     | Debian/opkg version comparison         |
| `repohelpers.go` | add.sh + repo.pub / repo-apk.pem       |
| `serve.go`       | static HTTP server                     |
| `appinfo.go`     | version constant                       |

## Notes

- Every feed dir carries an `index.json` next to its `Packages` /
  `packages.adb`, in the shape of the official feeds (`{"version": 2,
  "architecture": …, "packages": {name: version}}`): what an ASU server and
  owut read package versions from, so a self-hosted ASU can mirror this feed's
  indexes without parsing `Packages` (or `packages.adb`, which it cannot).
  A tree built before this existed gets them with `build --reindex`; `verify`
  warns about a dir without one.
- `usign` (signing / `genkey`) and apk-tools v3 (apk index, signing, verify,
  `binary` .apk packaging) are shelled out; the apk key is generated natively.
- The GitHub API calls of the `github` / `github_dir` / `binary` sources are
  rate-limited to 60/hour per IP without a token. `build` looks for one in
  this order and prints where it came from: `GITHUB_TOKEN` in the
  environment, the output of `github_token_cmd:` in the config (any command:
  `pass show github/token`, `gh auth token --hostname github.com`; a failure
  there stops the build), then `gh auth token` when gh is installed and
  logged in. Without any the calls run unauthenticated.
- HTTP downloads use a small retry loop in `download.go` (4 retries, exponential
  backoff, retries 429/500/502/503/504).
- Sources are kept untyped (`map[string]any`) so each resolver reads only the
  fields it needs.
- `control.tar.{gz,xz}` and uncompressed `control.tar` are all decompressed
  (xz via `github.com/ulikunitz/xz`, a pure-Go reader).
- SDK sources pass merged feeds on stdin and use `docker cp` to collect
  packages in a temporary directory under `cache_dir`. The builder removes
  the container on completion, including after a failed compile.
