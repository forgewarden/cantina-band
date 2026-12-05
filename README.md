# Cantina Band

Cantina Band is a self-hosted Discord music bot that streams pre-encoded DCA audio from a local library. It supports fuzzy song matching, a per-server queue, and an optional downloader service for tracks that are not already available locally.

## Requirements

- A Discord bot token
- A directory containing DCA0 files
- Go 1.26.7 or later, or Docker

In the [Discord Developer Portal](https://discord.com/developers/applications), enable **Message Content Intent** under **Bot > Privileged Gateway Intents**. When adding the bot to a server, grant it **View Channels**, **Send Messages**, **Connect**, and **Speak** permissions.

## Run Locally

```bash
git clone https://github.com/forgewarden/cantina-band.git
cd cantina-band
go build -o cantina-band .
./cantina-band -token "<discord-bot-token>" -music-dir "/path/to/music"
```

The same settings can be supplied with environment variables:

```bash
TOKEN="<discord-bot-token>" MUSIC_DIR="/path/to/music" ./cantina-band
```

## Run With Docker

Stable multi-architecture images for `linux/amd64` and `linux/arm64` are published to GitHub Container Registry. Use a version tag for routine deployments:

```bash
docker pull ghcr.io/forgewarden/cantina-band:0.1.0

docker run --detach \
  --name cantina-band \
  --restart unless-stopped \
  --read-only \
  --cap-drop ALL \
  --security-opt no-new-privileges \
  --cpus 1 \
  --memory 256m \
  --pids-limit 100 \
  --mount type=bind,src="/path/to/discord-token",dst=/run/secrets/discord_token,readonly \
  --mount type=bind,src="/path/to/music",dst=/music,readonly \
  --env TOKEN_FILE=/run/secrets/discord_token \
  ghcr.io/forgewarden/cantina-band:0.1.0
```

The image runs as non-root UID/GID `65532`. The token file and music directory must be readable by that identity. Protect the token file from other host users and never include it in an image or source repository. No inbound port is required.

To build the image locally instead:

```bash
docker build --tag cantina-band:local .
```

An equivalent hardened deployment is available in [`compose.example.yaml`](compose.example.yaml):

```bash
MUSIC_DIR="/path/to/music" \
DISCORD_TOKEN_FILE="/path/to/discord-token" \
docker compose --file compose.example.yaml up --detach
```

## Configuration

Command-line flags take precedence over their corresponding environment variables.

| Flag | Environment variable | Default | Description |
| --- | --- | --- | --- |
| `-token` | `TOKEN` | Required | Discord bot token |
| None | `TOKEN_FILE` | Disabled | File containing the Discord bot token; used only when `TOKEN` is unset |
| `-music-dir` | `MUSIC_DIR` | Required | Directory containing `.dca` files |
| `-downloader-url` | `DOWNLOADER_URL` | Disabled | Base URL of an optional missing-track downloader |
| `-downloader-timeout` | `DOWNLOADER_TIMEOUT` | `20m` | Timeout for downloader requests |
| `-auto-disconnect-delay` | `AUTO_DISCONNECT_DELAY` | `30s` | Delay before disconnecting from an idle voice channel |

The downloader is only contacted when no local track matches. The bot caches up to 1,024 successful download requests, so a repeated request can reuse the local file even when the query differs from the saved filename. This cache resets when the bot restarts; saved `.dca` files remain available through normal filename matching. The downloader must publish the returned `.dca` file into the same music directory visible to Cantina Band; use a shared volume when the services run in separate containers.

The bot handles up to four pending song requests per server and sixteen across all servers. These limits cover local lookups and downloads before a track is added to the playback queue.

The `-token` flag takes precedence over `TOKEN`, which takes precedence over `TOKEN_FILE`.

## Image Tags and Verification

Stable releases publish the following tags from an annotated `vMAJOR.MINOR.PATCH` Git tag:

| Tag | Behavior |
| --- | --- |
| `0.1.0` | Immutable release tag |
| `0.1` | Newest patch in the minor release |
| `0` | Newest release in the major release |
| `latest` | Newest stable release |
| `sha-<12-character-commit>` | Image built from a specific commit |

For reproducible deployments, resolve and record the release digest rather than relying on a mutable alias:

```bash
IMAGE="ghcr.io/forgewarden/cantina-band:0.1.0"
DIGEST="$(docker buildx imagetools inspect "$IMAGE" --format '{{.Manifest.Digest}}')"
docker pull "ghcr.io/forgewarden/cantina-band@${DIGEST}"
```

Release manifests are signed keylessly by `.github/workflows/release.yml`. Verify the signature with [Cosign](https://docs.sigstore.dev/cosign/system_config/installation/):

```bash
cosign verify \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  --certificate-identity-regexp "^https://github.com/forgewarden/cantina-band/.github/workflows/release.yml@refs/tags/v[0-9]+\\.[0-9]+\\.[0-9]+$" \
  "ghcr.io/forgewarden/cantina-band@${DIGEST}"
```

Verify GitHub build provenance with the [GitHub CLI](https://cli.github.com/):

```bash
gh attestation verify \
  "oci://ghcr.io/forgewarden/cantina-band@${DIGEST}" \
  --repo forgewarden/cantina-band
```

Each platform image also includes an attached SBOM and maximum-mode BuildKit provenance.

## Updates and Rollback

Review the GitHub release notes, pull the new immutable version, verify it, and replace the running container. Keep the previously deployed digest in deployment records. Roll back by recreating the container with that previous digest; release tags are never replaced, while `latest`, major, and minor aliases advance with stable releases.

## Publishing Releases

Pull requests and `main` are validated by [`.github/workflows/build.yml`](.github/workflows/build.yml). It runs tests, race detection, static analysis, dependency and vulnerability checks, CodeQL, Dockerfile linting, and non-publishing builds for both supported architectures.

The [release workflow](.github/workflows/release.yml) accepts only annotated stable SemVer tags whose commits are reachable from `main`. It builds each platform once, pushes by digest, scans both digests, stages a multi-platform manifest, then attests and signs its digest before promoting the release tags and creating a GitHub release. If promotion fails, rerun the failed jobs to reuse the same platform digests.

Configure the repository before the first release:

1. Protect `main` and require the `Build` workflow and review before merge.
2. Add a ruleset preventing `v*` tags from being updated or deleted.
3. Create a protected GitHub environment named `release` with a required reviewer.
4. Enable Dependabot alerts, secret scanning, push protection, private vulnerability reporting, and CodeQL.
5. Create and push the first release with `git tag -a v0.1.0 -m "Release v0.1.0"` followed by `git push origin v0.1.0`.
6. After the package is created, link it to this repository and set `ghcr.io/forgewarden/cantina-band` visibility to public.

## Commands

The user running `!play` must be connected to a voice channel. While the bot is connected, users must be in the same voice channel to play, control, or view its queue.

| Command | Description |
| --- | --- |
| `!play <song>` | Fuzzy-match a local song and play it or add it to the queue |
| `!queue` | Show the current song and up to 10 queued songs |
| `!nowplaying` | Show the current song and queue length |
| `!skip` | Skip the current song |
| `!stop` | Stop playback and clear the queue |

Queues hold up to 10 waiting tracks. By default, the bot disconnects from voice 30 seconds after playback finishes if no new track is added. Configure the delay with `-auto-disconnect-delay` or `AUTO_DISCONNECT_DELAY` using a positive Go duration such as `2m`.

Gateway reconnects are limited to at most 10 attempts per hour, with at least one minute between attempts, including after short-lived successful connections. The bot stops reconnecting on terminal Discord gateway errors (such as an invalid token or disallowed intents) and waits for shutdown instead of entering a connection loop. A reset token must be replaced in your token file or environment, then the bot restarted; do not commit it to the repository. If you use a container restart policy, check for repeated startup failures before restarting it.

## Prepare Music

Only regular `.dca` files directly inside the music directory are indexed; subdirectories and symlinks are excluded. File names, without the `.dca` extension, are used as song names. Tracks are streamed from disk and limited to 256 MiB and two hours of audio.

Install [FFmpeg](https://ffmpeg.org/) and the [DCA encoder](https://github.com/bwmarrin/dca), then convert a track:

```bash
go install github.com/bwmarrin/dca/cmd/dca@latest
ffmpeg -i input.mp3 -f s16le -ar 48000 -ac 2 pipe:1 | dca > output.dca
```

## License

[MIT](LICENSE)
