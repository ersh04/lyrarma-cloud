# Lyrarma Cloud

<p align="center">
</p>

<h1 align="center">Lyrarma Cloud</h1>
<p align="center">
  <strong>Fast open-source cloud platform</strong>
</p>

<p align="center">
  <a href="#"><img src="https://img.shields.io/badge/release-v3.3.x-lightgrey.svg" alt=""></a>
  <a href="#"><img src="https://img.shields.io/badge/Go-v1.26.5-blue.svg" alt="Go"></a>
  <a href="#"><img src="https://img.shields.io/badge/license-MIT-green.svg" alt="License"></a>
  <a href="#"><img src="https://img.shields.io/badge/PRs-welcome-brightgreen.svg" alt="PRs"></a>
</p>

## About

Lyrarma Cloud is an open-source file storage platform you can host and customize yourself. It provides a browser interface and an HTTP API for managing files, organizing folders, and sharing downloads

The application runs as a single Go server. One PostgreSQL database stores cloud profiles and file metadata, while the dedicated `lyrarma-services-users` database stores authentication data. An S3-compatible object store holds file contents. HTML pages are rendered on the server with Pongo2; the frontend uses plain JavaScript and CSS, with no separate frontend build step

## Contents

- [Features](#features)
- [Requirements](#requirements)
- [Server installation](#server-installation)
- [Local setup](#local-setup)
- [Configuration](#configuration)
- [Using the web interface](#using-the-web-interface)
- [Policies and registration acceptance](#policies-and-registration-acceptance)
- [HTTP API](#http-api)
- [Project structure](#project-structure)
- [Development](#development)
- [Troubleshooting](#troubleshooting)
- [License](#license)

## Features

- Account registration and sign-in with bcrypt password hashing and JWT authentication
- File uploads through a file picker or drag and drop, including multiple-file selection in the browser
- Quarantine scanning with MIME detection, SHA-256, ClamAV, media validation, archive limits, and pluggable content moderation
- Nested folders, file downloads, and deletion of files or entire folder trees
- Public links for individual files and ZIP downloads of shared folders
- Private files and folders by default, with access controlled by their owner
- English and Russian interfaces
- A web app manifest and service worker for installation in supporting browsers and caching interface assets. File operations still require a connection to the server
- Configurable upload limits, request timeouts, and session cookies

## Requirements

| Component | Purpose |
| --- | --- |
| Go | The module declares Go **1.26.5** in [go.mod](go.mod). Use a toolchain that satisfies that requirement |
| PostgreSQL | Separately stores authentication data and cloud metadata. Both included Compose files use `postgres:17.11-alpine` |
| Docker with Compose | Starts the two bundled local PostgreSQL services. Optional if you already have PostgreSQL instances |
| S3-compatible storage | Stores uploaded file contents. Two existing buckets and working credentials are required |
| File scanning utilities | With `SCANNER_ENABLED=true`, requires `file`, `clamdscan`, ImageMagick `identify`, `ffprobe`, `ffmpeg`, and `7z` on the application host |
| Python 3 with venv | Runs the bundled NudeNet adapter in an isolated environment when configured through `SCANNER_MODERATION_COMMAND` |
| Git | Clones the repository |

[compose.db.yaml](compose.db.yaml) and [compose.users_db.yaml](compose.users_db.yaml) start **only PostgreSQL**. The Go server runs on your host, and S3 storage must be configured separately

## Server installation

The dependency installer supports Debian and Ubuntu hosts running systemd. Automatic Go installation supports `amd64` and `arm64`. Run it as root or as a user with `sudo` access after cloning the repository

```sh
cd lyrarma-cloud
chmod +x install.sh
./install.sh
```

The script performs the following setup

- Installs Git, curl, CA certificates, jq, OpenSSL, lsof, and archive tools
- Keeps an existing Go installation that satisfies `go.mod`, or installs the latest stable Go release from `go.dev` after verifying its SHA-256 checksum
- Installs Docker Engine and the Compose plugin from Docker's official package repository when needed, or keeps an existing working installation
- Reads `SCANNER_ENABLED` from the process environment, then `CONFIG_FILE` or the project `.env`, defaulting to `true`
- Installs `file`, ClamAV, ImageMagick, FFmpeg, and 7-Zip when scanning is enabled, downloads missing ClamAV databases once, and tests scanning through `clamdscan --stream`
- Installs the local NudeNet image moderation adapter in an isolated Python environment and verifies the bundled model when scanning is enabled
- Creates a missing `.env` with mode `0600` and generated `JWT_SECRET` and `BETA_TEST_KEY`, preserving an existing configuration file
- Downloads the Go module dependencies without starting the application or database containers

Go releases installed by the script are stored under `/opt/lyrarma/go<VERSION>`, with `go` and `gofmt` links in `/usr/local/bin`. Existing Docker packages that conflict with Docker CE are reported instead of being automatically removed. A non-root application user may need Docker access configured according to the [Docker post-install instructions](https://docs.docker.com/engine/install/linux-postinstall/)

Edit `.env` after installation to set the database URLs, both S3 buckets, region, endpoint, credentials, and application limits. Existing configurations must use `SCANNER_ANTIVIRUS_COMMAND="/usr/bin/clamdscan --stream"` to allow scanning private temporary files. New configurations enable the bundled NudeNet adapter through `SCANNER_MODERATION_COMMAND`; existing configurations and custom moderation commands are preserved, so follow the NudeNet setup below to enable it explicitly

When using both bundled PostgreSQL services, start the application with

```sh
./run.sh
```

When both databases already run elsewhere, skip Docker installation and start the Go server directly

```sh
./install.sh --skip-docker
CONFIG_FILE="$PWD/.env" go run ./src
```

For a remote users database with a local cloud database, use the standalone [remote-users-db](remote-users-db/README.md) directory on the database server, set `USERS_DATABASE_URL` in the application configuration, start only the local cloud database, and run the application directly

```sh
docker compose -f compose.db.yaml up -d --wait
CONFIG_FILE="$PWD/.env" go run ./src
```

By default, `run.sh` starts both bundled database services. For a remote users database,
use `./run.sh --skip-users-db`; when both databases are managed elsewhere, use
`./run.sh --skip-databases`.

The launcher builds `bin/lyrarma-cloud` in the foreground before stopping the previous
managed process. It uses `go build -buildvcs=false -p 1`, `GOMAXPROCS=1`, `GOGC=50`, and a 256 MiB
soft Go memory limit for the build. This reduces compiler concurrency on small VMs;
the memory limit is a garbage collector target, not an operating system memory cap.
VCS stamping is disabled so deployment builds do not depend on readable Git metadata
or the repository owner matching the account running the launcher. Git revision
metadata is omitted from the resulting executable.
Override these build settings with `LYRARMA_BUILD_PROCS`, `LYRARMA_BUILD_GOGC`, and
`LYRARMA_BUILD_MEMORY` if needed. Compiler errors are visible in the terminal and
appended to `log`. A failed build or configuration check leaves the previous
managed process running.

The running application also applies a default 256 MiB soft limit to Go-managed
memory (`RUNTIME_MEMORY_MB`, minimum 64) and uses `GOGC=50`. Explicit process
`GOMEMLIMIT` and `GOGC` settings take precedence. This applies to both the launcher
and direct binary startup. It is not a hard RSS limit and does not cover Python,
ClamAV, media utilities, PostgreSQL, Nginx or filesystem cache. See the
[Go memory limit documentation](https://go.dev/doc/gc-guide#Memory_limit).
Go-mediated S3 transfers use one upload slot and one multipart worker to prevent
concurrent part buffers from multiplying memory use. Nginx uploads and S3-side
copies are unaffected by this slot.

For memory diagnosis, start with the scanner queue paused:

```sh
./run.sh --skip-users-db --pause-scanner
```

This sets `SCANNER_PAUSED=true` for the new process. Existing approved downloads
and upload control remain available, while quarantined files are neither scanned
nor promoted. Restart without this flag to resume, provided `SCANNER_PAUSED` is
false in configuration. This is different from `SCANNER_ENABLED=false`, which
allows promotion without external inspection and should not be used merely to
diagnose memory pressure. Existing workers in other instances are not paused.

During the memory increase, run each diagnostic command separately:

```sh
free -h
ps -eo pid,ppid,comm,rss --sort=-rss | head -n 15
findmnt -T /tmp -o TARGET,FSTYPE,OPTIONS
```

RSS is shown in KiB and shared memory can appear in multiple process rows. Check
`available` memory as well as filesystem cache. Scanner staging uses the system
temporary directory; a tmpfs there consumes RAM. If needed, set process `TMPDIR`
to a private, writable directory on a disk-backed filesystem with sufficient
space before startup. The scanner resumes pending files immediately on startup;
`file scan started` records file ID, size and worker ID before processing.

The launcher records its PID in `.run/lyrarma-cloud.pid`, waits up to 45 seconds for
the previous process to stop, and reports success only after the new process answers
`/health`. `LYRARMA_STARTUP_TIMEOUT` sets the HTTP readiness deadline in seconds
(default: 150). The health response keeps its existing JSON body and adds
`X-Lyrarma-PID`; the launcher checks this header to avoid mistaking an old listener
for the newly started process. Startup errors and readiness timeouts show the last
60 lines of `log`; startup logs identify configuration, database preparation,
profile reconciliation, S3 setup, worker startup, template loading, and HTTP listen
stages. Logs are appended across restarts.

The binary supports `--check-config` (validation without database connections) and
`--check-health` (check the configured local HTTP endpoint). Add `--health-pid PID`
to require that a specific process owns the health response. These commands load
the same `CONFIG_FILE` and environment settings as the server.

The launcher stops only a process recorded in its PID file whose executable matches
this repository's binary. For the first upgrade from the old `nohup go run ./src`
script, stop the old instance explicitly before running the new launcher; it will
report a bind error if another process still owns the configured port.

To omit scanning dependencies on a fresh installation, run

```sh
SCANNER_ENABLED=false ./install.sh
```

This also sets `SCANNER_ENABLED=false` in a newly generated `.env`. For an existing installation, edit that setting in the configuration file before rerunning the installer, because existing files are never rewritten

If the ClamAV CDN returns `403` or `429`, wait until the cooldown shown by FreshClam has expired before attempting another download. To finish dependency installation without downloading databases or testing ClamAV, run

```sh
./install.sh --skip-clamav-update
```

This option leaves the FreshClam updater stopped and defers scanner readiness checks. Install matching database files and their `*.sign` files from a trusted host, or download them with FreshClam after the cooldown, then rerun `./install.sh` to enable the updater and verify scanning. Do not disable database signature verification

ClamAV needs enough memory to load its signature databases. Also check `StreamMaxLength`, `MaxFileSize`, and `MaxScanSize` in `/etc/clamav/clamd.conf` against the upload limits you intend to support, respecting ClamAV's own size limits. Restart `clamav-daemon` after changing these values

Installation sources: [Go](https://go.dev/doc/install), [Docker on Debian](https://docs.docker.com/engine/install/debian/), [Docker on Ubuntu](https://docs.docker.com/engine/install/ubuntu/), [ClamAV packages](https://docs.clamav.net/manual/Installing/Packages.html)

## Local setup

### 1. Clone the repository

```sh
git clone https://github.com/ersh04/lyrarma-cloud.git
cd lyrarma-cloud
```

Run the following commands from this directory so the server can find its configuration, templates, and static assets

### 2. Create your configuration

Copy the template if you do not already have a `.env` file:

```sh
cp -n example.env .env
chmod 600 .env
```

Edit `.env` before starting the server:

- Keep `DATABASE_URL` and `USERS_DATABASE_URL` from the template if you use the bundled PostgreSQL services
- Set your own `JWT_SECRET` and either configure `BETA_TEST_KEY` or set `BETA_TEST_KEY=""` for registration without a beta key
- Replace `S3_BUCKET`, `S3_QUARANTINE_BUCKET`, `AWS_REGION`, `AWS_ACCESS_KEY_ID`, and `AWS_SECRET_ACCESS_KEY` with your storage settings
- Install the scanning utilities and set `SCANNER_MODERATION_COMMAND` when semantic content moderation is required
- Set `S3_ENDPOINT` to your provider's endpoint. Remove the example endpoint for standard AWS S3 endpoint resolution
- Set `S3_USE_PATH_STYLE` according to your provider's addressing requirements; the application defaults to `true`

The S3 settings in `example.env` are placeholders. The application does not create buckets for you. The production and quarantine buckets must be different, and the credentials must allow uploads, downloads, copies, and deletion, including multipart upload operations for large files

To start both PostgreSQL databases and Lyrarma Cloud in one command, run:

```sh
./run.sh
```

The application starts in the background and writes its output to `log`. The commands below describe the equivalent manual startup

### 3. Start PostgreSQL

```sh
docker compose -f compose.db.yaml up -d --wait
docker compose -f compose.users_db.yaml up -d --wait
```

The cloud database binds to `127.0.0.1:5432`. The dedicated `lyrarma-services-users` database binds to `127.0.0.1:5433`. Each service uses its own named volume. On startup, the application creates or migrates cloud metadata tables in the first database and creates the authentication `users` table in the second database with exactly `id`, `username`, `password`, `email`, and `plan` columns. The `password` column contains a bcrypt hash, never plaintext, and `plan` is a non-empty PostgreSQL `TEXT[]` array. New cloud `users` tables contain `id` and `created_at`; legacy identity columns are retained for operator review after a one-time reconciliation marker prevents reapplying stale names or plans

The users database also contains `registration_requests`, separate from active accounts. Registration stores the username, email, bcrypt password hash, initial plan, SHA-256 confirmation-key hash, creation time and expiry time there, without creating an authentication user or cloud profile. Requests expire after 24 hours; expired rows are removed at application startup and when a successful registration transaction creates another request. Active requests reserve their username and email until expiry. The 256-bit random confirmation key is URL-safe, is not returned by the API or written to logs, and is only available in memory during registration. The sender submits a confirmation email to the configured post controller; a registration response is not proof of email delivery. Confirmation matches the key hash, checks expiry using the database clock and atomically consumes the request and creates the authentication account. Expired requests are deleted without creating an account; invalid or already used keys return `404`. Concurrent uses of one key cannot create multiple accounts

After confirmation, the server initializes the cloud profile and issues a JWT using the normal session lifetime. The browser route `/confirm-registration?key=<key>` sets the configured authentication cookies and redirects to `/dashboard`. Confirmation responses are marked `no-store` and use `Referrer-Policy: no-referrer`; configure reverse-proxy access logs to omit or redact confirmation query strings. The authentication and cloud databases do not share a transaction: if cloud profile initialization fails after the account is committed, the account remains confirmed and a later normal login retries initialization. The browser displays a localized message asking the user to sign in later rather than consuming the key again

Existing installations must first copy their account names and bcrypt hashes from the legacy cloud `users.password_hash` column into `lyrarma-services-users`, supplying a real email for every account. During startup, the application matches legacy records by username, copies each existing cloud ID into the authentication table, moves the existing cloud plan into the authentication plan array, verifies every cloud profile has an authentication account, and then removes `username`, `password_hash`, and `plan` from the cloud table. Accounts without an existing plan receive `DEFAULT_USER_PLAN`. If a matching authentication account is missing or a plan is not configured, startup stops before the legacy columns are removed

For existing PostgreSQL servers, skip this step and set `DATABASE_URL` and `USERS_DATABASE_URL` to their respective connection strings

### 4. Start the application

```sh
go mod download
go run ./src
```

Open [http://localhost:8080](http://localhost:8080). To check the HTTP server from another terminal:

```sh
curl http://localhost:8080/health
```

Expected response:

```json
{"status":"ok"}
```

This endpoint reports that the HTTP server is responding; it does not probe PostgreSQL or S3. Upload and download a small file through the interface to check the complete storage flow

### 5. Stop the local services

Press `Ctrl+C` in the terminal running Go, then stop PostgreSQL:

```sh
docker compose -f compose.db.yaml down
docker compose -f compose.users_db.yaml down
```

This preserves the database volume. Adding `-v` would remove the volume and its data

## Configuration

Settings are loaded in this order:

1. Non-empty process environment variables take precedence
2. `CONFIG_FILE` selects an explicit dotenv file when set; otherwise only `.env` in the working directory is considered
3. Unspecified non-sensitive settings use the defaults shown below

`example.env` is a template and is never loaded automatically. A dotenv file must be a regular file, no larger than 1 MiB, and inaccessible to group and other users (for example, mode `0600`). Restart the application after changing configuration. Duration values use Go duration syntax, such as `30s`, `2m`, or `24h`, and must be positive

### Application and storage

| Variable | Built-in default | Description |
| --- | --- | --- |
| `DATABASE_URL` | Required | PostgreSQL connection string. The template matches the bundled database |
| `USERS_DATABASE_URL` | Required | PostgreSQL connection string for the dedicated `lyrarma-services-users` authentication database |
| `JWT_SECRET` | Required | Secret used to sign and verify authentication tokens. It must contain at least 32 bytes and must not equal the template value |
| `BETA_TEST_KEY` | Unset | When non-empty, requires a registration key in both the web form and JSON API, must contain at least 16 bytes, and must differ from the template value. An unset or empty value hides the beta-key field and allows registration without it |
| `JWT_TTL` | `24h` | Lifetime of issued JWTs and browser authentication cookies |
| `POST_CONTROLLER_BASE_URL` | Unset | Optional base URL for the post controller, available through `Config.PostControllerBaseURL()` and `Config.PostControllerURL()` |
| `POST_CONTROLLER_TOKEN` | Unset | Optional post controller authentication token, available through `Config.PostControllerToken()`; keep it secret |
| `REGISTRATION_CONFIRMATION_URL` | Unset | Absolute HTTP(S) confirmation page URL without the registration key; the sender adds the URL-encoded `key` query parameter. Required to prepare confirmation emails |
| `MAX_UPLOAD_MB` | Required | Absolute file-size ceiling in MiB, or `-1` for no configured ceiling. Direct file bytes go to S3; the compatibility route has its own smaller body ceiling |
| `MAX_STORAGE_MB` | Required | Absolute per-user storage ceiling in MiB, or `-1` for no configured ceiling |
| `DEFAULT_USER_PLAN` | Required | Name placed in the initial plan list for new users and legacy accounts without a plan during migration |
| `USER_PLANS_JSON` | Required | JSON array of plan objects with `name`, `max_upload_mb`, and `max_storage_mb` |
| `S3_BUCKET` | Required | Existing bucket for file contents |
| `S3_QUARANTINE_BUCKET` | Required | Separate existing bucket for files awaiting a scan result |
| `AWS_REGION` | Required | Region passed to the S3 client |
| `S3_ENDPOINT` | Unset | Custom S3 endpoint; unset uses the SDK's standard endpoint resolution |
| `AWS_ACCESS_KEY_ID` | Unset | Explicit access key; must be supplied together with the secret key |
| `AWS_SECRET_ACCESS_KEY` | Unset | Secret paired with the access key. If both keys are absent, the client uses the AWS SDK's default credential chain |
| `S3_USE_PATH_STYLE` | `true` | Use path-style S3 addressing. Accepts `true` or `false` |
| `DATA_DIR` | `./data` | Retained in the configuration, but the current implementation stores file contents in S3. Setting this does not enable local file storage |

Registration email subjects and plain-text bodies are stored in [registration_email.json](src/handlers/registration_email.json) with English and Russian translations and a `{confirmation_url}` placeholder. The JSON file is embedded in the server binary, so rebuild after changing it. Emails use the selected web interface language; direct API requests use `Accept-Language`, defaulting to English for unsupported or missing preferences

Quarantine and approved objects use `users/<userID>/files/<fileID>` in their respective buckets. Original filenames, folder relationships, access flags, scan status, hashes, user IDs, and active upload reservations are stored in the cloud PostgreSQL database. IDs, usernames, bcrypt password hashes, email addresses, and assigned plan arrays are stored in `lyrarma-services-users`. A complete backup therefore needs both databases and both S3 buckets

Upload and storage limits accept positive integers in MiB or `-1` for no configured limit; zero and values below `-1` are invalid. Finite plan limits cannot exceed their corresponding finite system limits, and a finite file limit cannot exceed a finite storage quota. When an account has multiple plans, the highest value for each limit wins, with `-1` taking precedence over finite values. Effective limits are then capped by any finite system ceilings, and the effective file limit is also capped by the storage quota. To remove a limit completely, set both the plan field and its corresponding system setting to `-1`. Invalid names, duplicate plan definitions, unknown JSON properties, missing defaults, and invalid limits stop application startup

The limits API returns effective sizes in bytes, with `-1` explicitly representing an unlimited value. The dashboard displays unlimited values as localized text, keeps showing used and reserved storage in GB, and hides the percentage bar when there is no storage quota. Upload reservations still track concurrent uploads for unlimited accounts. Unlimited settings do not remove numeric representation limits, available disk or S3 capacity, request timeouts, scanner limits, or restrictions imposed by a reverse proxy or storage provider; adjust those separately. Direct uploads are bounded by S3 and the configured plan, independently of the API's small legacy request-body limit

```dotenv
DEFAULT_USER_PLAN=user
USER_PLANS_JSON=[{"name":"user","max_upload_mb":1024,"max_storage_mb":10240},{"name":"premium","max_upload_mb":10240,"max_storage_mb":102400}]
```

Plan names must start with a lowercase ASCII letter, may contain lowercase letters, digits, `_`, and `-`, and may be up to 32 bytes long

To add and assign plans without changing the application code or database schema:

1. Append another object to `USER_PLANS_JSON`
2. Restart the application so every instance uses the same immutable catalog
3. Assign one or more plans in `lyrarma-services-users`:

```sql
UPDATE users
SET plan = ARRAY['user', 'enterprise-v2']::text[]
WHERE username = 'demo';
```

The database requires a non-empty, one-dimensional plan array without null values, while application startup verifies that every assigned plan exists in `USER_PLANS_JSON`. Before removing a plan from the JSON catalog, remove it from every user's array; otherwise the next startup fails safely. Clients cannot choose their own plans. Uploads reserve quota atomically before S3 transfer, so concurrent requests cannot overrun the configured storage allowance

### File scanning

New uploads are written only to the quarantine bucket with status `uploading`. PostgreSQL acts as the durable queue: workers claim files as `scanning`, run the configured utilities, and store `approved`, `blocked`, or `scan_failed`. Only approved files are copied to the production bucket and made downloadable. Blocked files are removed from quarantine, while failed scans stay quarantined for diagnosis or deletion

File scanning is enabled by default. Set `SCANNER_ENABLED=false` in the server configuration and restart the application to skip external antivirus, media validation, archive inspection, and content moderation. Background workers still move queued uploads from quarantine to the production bucket and mark them as `approved` only after a successful transfer. Full-object SHA-256, actual size and byte-based MIME detection remain enabled without external tools. Previously blocked files and failed scans keep their existing statuses

| Variable | Built-in default | Description |
| --- | --- | --- |
| `SCANNER_ENABLED` | `true` | Whether queued uploads are inspected before approval; `false` skips external security tools; size verification, content sniffing and SHA-256 hashing still run |
| `SCANNER_PAUSED` | `false` | Suspend scanner workers without approving or deleting quarantined files |
| `SCANNER_WORKERS` | `1` | Number of concurrent scanner workers, at most 16; existing explicit values are preserved |
| `SCANNER_POLL_INTERVAL` | `2s` | Delay before polling an empty queue again |
| `SCANNER_TIMEOUT` | `10m` | Maximum duration of one scan and the lease timeout for interrupted work |
| `SCANNER_FILE_COMMAND` | `file` | libmagic command used to detect the actual MIME type |
| `SCANNER_ANTIVIRUS_COMMAND` | `clamdscan` | ClamAV client command; exit code `1` blocks the file |
| `SCANNER_IMAGE_COMMAND` | `identify` | ImageMagick command used to validate images and read dimensions |
| `SCANNER_VIDEO_COMMAND` | `ffprobe` | Command used to validate audio and video streams |
| `SCANNER_FRAME_COMMAND` | `ffmpeg` | Command used to sample video frames for moderation |
| `SCANNER_ARCHIVE_COMMAND` | `7z` | Command used to list archives and decode individual members through bounded stdout |
| `SCANNER_MODERATION_COMMAND` | Unset | Optional executable that receives a file path and detected MIME type. Exit code `0` allows content, `1` blocks it, and any other result produces `scan_failed`. Video moderation receives sampled JPEG frames |
| `SCANNER_MAX_ARCHIVE_DEPTH` | `5` | Maximum nested archive depth |
| `SCANNER_MAX_ARCHIVE_FILES` | `10000` | Maximum total file count across nested archives |
| `SCANNER_MAX_ARCHIVE_MB` | `5120` | Maximum cumulative unpacked size across nested archives in MiB; oversized decoded members are interrupted |
| `SCANNER_MAX_IMAGE_PIXELS` | `100000000` | Maximum width multiplied by height for an uploaded image |
| `SCANNER_BLOCKED_MIME_TYPES` | Executable MIME types when absent | Comma-separated denylist based on detected content rather than the submitted filename. An explicitly empty value disables type blocking only; antivirus and other enabled checks still run. A process environment value takes precedence over the configuration file, including an empty value |

Utility lookup, nonzero error exits, timeouts, malformed output, and truncated output fail closed as `scan_failed`. The moderation command is intentionally provider-neutral so deployments can connect a local model, perceptual-hash service, or external moderation adapter

#### Local NudeNet moderation

The bundled adapter uses [NudeNet 3.4.2](https://pypi.org/project/nudenet/3.4.2/) and its included `320n` model on CPU. File contents are inspected locally without uploading them to an external moderation API. Installation downloads Python packages and model weights contained in the package; runtime inference does not require a network connection

The main installer sets up NudeNet when scanning is enabled. On an existing Debian/Ubuntu server, install or update only this adapter with

```sh
bash tools/nudenet/install.sh
```

Set the following line in the active server configuration and restart the application

```dotenv
SCANNER_MODERATION_COMMAND="/opt/lyrarma/nudenet/venv/bin/python /opt/lyrarma/nudenet/moderate.py"
```

The standalone installer preserves `.env`, installs dependencies in `/opt/lyrarma/nudenet/venv`, copies the adapter to `/opt/lyrarma/nudenet/moderate.py`, and runs a real model self-test. It requires root or sudo access. Repeat it after updating the adapter source; updating the repository alone does not update the installed copy

By default, detections with confidence at least `0.6` block these classes: `FEMALE_GENITALIA_EXPOSED`, `MALE_GENITALIA_EXPOSED`, `ANUS_EXPOSED`, `FEMALE_BREAST_EXPOSED`, and `BUTTOCKS_EXPOSED`. Faces, exposed bellies, male chests, and covered body parts do not trigger the default policy. These are configurable service rules, not a legal determination; test false positives on representative allowed content before using automatic deletion

Tune the adapter through command-line options placed before the file path and MIME type that the scanner appends

```dotenv
SCANNER_MODERATION_COMMAND="/opt/lyrarma/nudenet/venv/bin/python /opt/lyrarma/nudenet/moderate.py --threshold 0.8 --classes FEMALE_GENITALIA_EXPOSED,MALE_GENITALIA_EXPOSED,ANUS_EXPOSED"
```

All frames/pages of GIF, animated WebP and multi-page images are checked, up to `--max-frames 120`. The per-frame limit is `--max-pixels 25000000`; exceeding a limit, unsupported image decoding, missing dependencies, inference errors and malformed model output return exit code `2` and produce `scan_failed`, not approval. A matching detection returns `1` and produces `blocked` with reason `content_policy`; a successful image check returns `0`

The adapter reports `not_applicable` and returns `0` for non-image MIME types, leaving the other scanner checks in place. It does not semantically moderate text, audio, violence, symbols, or images embedded in PDF/Office documents. Existing video scanning extracts at most 120 JPEG frames at five-second intervals; audio and content between sampled frames are not inspected. Recognized archives are inspected through the existing recursive scanner

Each adapter invocation loads the model once; video frames are separate invocations. On memory-constrained hosts, consider `SCANNER_WORKERS=1` and measure resource usage together with ClamAV and PostgreSQL. `SCANNER_ENABLED=false` skips NudeNet and other external security tools while retaining size verification, SHA-256 and byte-based MIME detection

Licensing requires review for the selected package and weights: upstream [PyPI metadata](https://pypi.org/project/nudenet/3.4.2/) declares MIT, while the upstream repository [LICENSE](https://github.com/notAI-tech/NudeNet/blob/v3/LICENSE) declares AGPL-3.0. The adapter does not change those third-party terms

Verify the installed model or run adapter tests with

```sh
/opt/lyrarma/nudenet/venv/bin/python /opt/lyrarma/nudenet/moderate.py --self-test
/opt/lyrarma/nudenet/venv/bin/python -m unittest discover -s tools/nudenet -v
```

### HTTP server and web resources

| Variable | Built-in default | Description |
| --- | --- | --- |
| `SERVER_ADDRESS` | `:8080` | Listening address. Use `127.0.0.1:8080` to bind only to localhost |
| `SERVER_READ_TIMEOUT` | `30s` | Request read timeout. The template overrides this to `30m` |
| `SERVER_WRITE_TIMEOUT` | `60s` | Response write timeout. The template overrides this to `120s` |
| `RUNTIME_MEMORY_MB` | `256` | Soft Go-managed memory target in MiB, at least 64; explicit process `GOMEMLIMIT` takes precedence |
| `WEB_STATIC_DIR` | `web/static` | CSS, JavaScript, translations, and web app assets |
| `WEB_ICONS_DIR` | `web/icons` | Icons and favicon directory |
| `WEB_TEMPLATES_DIR` | `web/templates` | Pongo2 HTML templates |
| `WEB_TRANSLATIONS_FILE` | `web/static/translations.json` | Interface translations in JSON format |

### Browser sessions

| Variable | Built-in default | Description |
| --- | --- | --- |
| `SESSION_COOKIE_NAME` | `auth-session` | Name of the authentication cookie |
| `SESSION_COOKIE_PATH` | `/` | Cookie path |
| `SESSION_COOKIE_HTTP_ONLY` | `true` | Prevents JavaScript from reading the authentication cookie |
| `SESSION_COOKIE_SECURE` | `false` | Limits the cookie to HTTPS when enabled. Leave disabled for the local HTTP setup |
| `SESSION_COOKIE_SAME_SITE` | `Lax` | Accepts `Lax`, `Strict`, or `None` |

## Using the web interface

The dashboard storage meter shows the occupied space and effective plan limit across all folders, including space reserved by uploads in progress. Values are displayed in GB using 1024³ bytes per GB to match the MiB-based plan configuration, refresh after file or folder deletion, and update every 10 seconds while the page is visible

1. Open `/register`, choose a username, email, and password, read and separately accept both policies, and enter `BETA_TEST_KEY` if the server has configured one. With `BETA_TEST_KEY=""`, the field is hidden and no key is required. The API checks a minimum username length of 3 bytes, a valid email address, and password length of 8 bytes
2. Open the confirmation link from the email within 24 hours. A successful confirmation signs you in and opens `/dashboard`. Each link can be used only once; after expiry, register again. Existing account holders can sign in at `/login`
3. Create folders and open the folder where you want to upload files. Select files or drop them into the upload area
4. Wait for scanning to complete, then download approved files from the dashboard or enable public access to share them
5. Share `/shared-file/<fileID>` for a file or `/shared-folder/<folderID>` for a folder. Visitors can download public content without signing in

Making a folder public exposes its entire subtree through the folder ZIP download, including files whose individual `is_public` flag is false. Changing a folder's visibility does not rewrite the access flags of its descendants. Deleting a folder removes its nested folders and files; there is no recycle bin in the current implementation

## Policies and registration acceptance

Both policies are publicly accessible without signing in and use the current interface language, with English and Russian versions available through the language switch

| Document | Public URL | English source | Russian source |
| --- | --- | --- | --- |
| Lyrarma Cloud Privacy Policy | `/privacy-policy` | [privacy.html](web/templates/legal/en/privacy.html) | [privacy.html](web/templates/legal/ru/privacy.html) |
| Lyrarma ID System Policy | `/lyrarma-id/policy` | [id.html](web/templates/legal/en/id.html) | [id.html](web/templates/legal/ru/id.html) |

Registration has two separate required checkboxes, initially unchecked, linking to the documents in new tabs. Acceptance is checked by the web handler and independently by the JSON API before creating a pending registration request. API clients must send the JSON booleans `privacy_policy_accepted: true` and `id_policy_accepted: true`; missing, `null`, or `false` values do not count as acceptance, and strings are rejected. These checks apply to new registrations and do not sign out existing users

The current implementation validates acceptance at registration but does not persist a separate acceptance audit record, policy revision, timestamp or IP address. If your deployment needs proof of acceptance, add an appropriate retention-limited audit mechanism before launch

The policy texts are deployment drafts, not a guarantee of legal compliance. Before publishing, replace every square-bracketed placeholder in **both languages** with the actual operator identity, working contact, legal grounds, providers and countries, retention and backup schedules, request procedures and deadlines, cookie settings, and applicable audience requirements. Review the texts against the real configuration and applicable law, then update the revision label and draft notice in [translations.json](web/static/translations.json). Keep both translations in sync and obtain any additional legally required consents separately; accepting a privacy notice is not blanket consent to all processing

For background on clear privacy notices and data-subject requests, see the [EDPB guidance](https://www.edpb.europa.eu/sme/be-compliant/respect-individuals-rights_en). Whether GDPR or other legislation applies depends on the operator and deployment

## HTTP API

The API is served by the same process as the web interface. Protected routes require:

```http
Authorization: Bearer <token>
```

The browser interface manages its session cookie separately. For direct API calls, obtain a token from `/api/auth/login` and send it in the authorization header

### Endpoints

| Method | Path | Authentication | Purpose |
| --- | --- | --- | --- |
| `GET` | `/health` | No | HTTP server health response |
| `POST` | `/api/auth/register` | No | Create a 24-hour pending registration with JSON `username`, `email`, `password`, `privacy_policy_accepted: true`, and `id_policy_accepted: true`; `beta_key` is required only when the server's `BETA_TEST_KEY` is non-empty; returns `201`, not an active account or confirmation key |
| `GET` | `/api/auth/confirm-registration?key=<key>` | No | Confirm a pending registration and return `username`, `token`, and `expires_at`; invalid, expired or used keys return `404`, identity conflicts return `409`, and session initialization failure after confirmation returns `503` |
| `POST` | `/api/auth/login` | No | Sign in with JSON `username` and `password`; returns `token` and `expires_at` |
| `GET` | `/api/files?folder_id=root` | Bearer token | List a bounded page in one folder; optional `limit`/`offset`, omitted `folder_id` means `root` |
| `POST` | `/api/files/upload?folder_id=root` | Bearer token | Compatibility upload, at most 16 MiB by default; prefer the direct upload session API |
| `GET` | `/api/files/:fileID/info` | Bearer token | Get metadata for an owned file |
| `GET` | `/api/files/:fileID/download` | Bearer token | Download an approved owned file |
| `DELETE` | `/api/files/:fileID` | Bearer token | Delete an owned file |
| `GET` | `/api/files/:fileID/change_permission/:isPublic` | Bearer token | Set file visibility to `true` or `false` |
| `GET` | `/api/folders` | Bearer token | List all folders belonging to the user |
| `POST` | `/api/folders/create` | Bearer token | Create a folder with form fields `name` and optional `parent_id` |
| `POST` | `/api/folders/:folderID/change_permission/:isPublic` | Bearer token | Set folder visibility to `true` or `false` |
| `DELETE` | `/api/folders/:folderID` | Bearer token | Delete a folder and its contents recursively |
| `GET` | `/api/public/files/:fileID/info` | No | Get public file metadata |
| `GET` | `/api/public/files/:fileID/download` | No | Download an approved public file |
| `GET` | `/api/public/folders/:folderID/info` | No | Get public folder metadata |
| `GET` | `/api/public/folders/:folderID/download` | No | Download a public folder tree as ZIP |
| `GET` | `/api/info/max_upload_size` | No | Get the absolute system file-size ceiling in bytes |
| `GET` | `/api/info/limits` | Bearer token | Get the current user's plan list, effective limits, used storage, and reserved storage in bytes |

The file visibility endpoint currently uses `GET`, while the folder visibility endpoint uses `POST`. The table reflects the implemented routes

### Example requests

Register an example account:

```sh
curl -X POST http://localhost:8080/api/auth/register \
  -H 'Content-Type: application/json' \
  -d '{"username":"demo","email":"demo@example.com","password":"example-password","beta_key":"your-beta-test-key","privacy_policy_accepted":true,"id_policy_accepted":true}'
```

Sign in:

```sh
curl -X POST http://localhost:8080/api/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"demo","password":"example-password"}'
```

Copy the returned `token` value into a shell variable:

```sh
TOKEN='paste-token-here'
```

Create a folder at the root:

```sh
curl -X POST http://localhost:8080/api/folders/create \
  -H "Authorization: Bearer $TOKEN" \
  --data-urlencode 'name=Documents' \
  --data-urlencode 'parent_id=root'
```

Upload a small file (at most 16 MiB by default) through the compatibility route, then list that folder's files. Replace `./document.pdf` with an existing local file; to upload into the folder you created, replace `root` with its returned `id`

```sh
curl -X POST 'http://localhost:8080/api/files/upload?folder_id=root' \
  -H "Authorization: Bearer $TOKEN" \
  -F 'file=@./document.pdf'

curl 'http://localhost:8080/api/files?folder_id=root' \
  -H "Authorization: Bearer $TOKEN"
```

File and folder lists return an object with `files` or `folders`, plus `total`. Successful uploads and folder creation return the created entry, including its `id`. API handler errors generally use this structure:

```json
{
  "error": "invalid_credentials",
  "message": "invalid username or password"
}
```

Common statuses include `201` for creation, `400` for invalid input, `401` for authentication failures, `403` for an invalid registration key, `404` for unavailable files or folders, `409` for an existing username or email, `413` for an oversized file, and `507` when the user's storage quota is exhausted

## Project structure

```text
.
├── src/
│   ├── main.go
│   ├── api/
│   ├── config/
│   ├── httpresponse/
│   ├── handlers/
│   ├── middleware/
│   ├── models/
│   ├── scanner/
│   ├── storage/
│   └── webui/
├── web/
│   ├── templates/
│   ├── static/
│   └── icons/
├── compose.db.yaml
├── compose.users_db.yaml
├── example.env
├── go.mod
└── run.sh
```

The `config` package loads and validates one immutable settings snapshot. The `api` package registers routes, `handlers` implements request handling, `scanner` runs background content checks, and `storage` handles PostgreSQL metadata, quota reservations, and S3 objects. The `webui` package renders browser pages and delegates operations to the API

## Development

Run unit tests with `go test ./...`. Setting `LYRARMA_TEST_DATABASE_URL` to a dedicated test database also enables the full HTTP application startup/restart test in `src/startup_integration_test.go`; it uses isolated cloud and authentication schemas. PostgreSQL confirmation tests additionally run when `LYRARMA_TEST_USERS_DATABASE_URL` is set to a dedicated test database connection string. They create and remove an isolated temporary schema and require schema creation permissions; they cover concurrent confirmation, expiry, replay prevention and rollback after account creation conflicts

Run dashboard JavaScript regression tests with `node --test web/tests/dashboard.test.cjs` using Node.js 18 or newer. They cover localized unlimited storage, transitions between finite and unlimited plans, and client-side upload checks

Run the server with `go run ./src` during development. To build a binary from the repository root:

```sh
mkdir -p bin
go build -o bin/lyrarma-cloud ./src
./bin/lyrarma-cloud
```

Keep the working directory at the repository root, or configure the `WEB_*` paths for your deployment. Templates and static assets are loaded from the filesystem and are not embedded in the binary. Restart after changing Go code or templates

Interface text lives in [web/static/translations.json](web/static/translations.json), page layouts in [web/templates](web/templates), and styles in [web/static/style.css](web/static/style.css). When contributing, describe the change and how you verified it in your pull request

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| A required-variable error on startup | Ensure the selected configuration file or process environment supplies the database, secret, S3, absolute-limit, and plan-limit variables shown above |
| Configuration file permissions are rejected | Run `chmod 600 .env`, or provide settings through process environment variables |
| PostgreSQL connection refused | Check both Compose projects and confirm `DATABASE_URL` and `USERS_DATABASE_URL` match their addresses |
| PostgreSQL password authentication fails after changing Compose settings | An existing database volume keeps its original credentials. Update the database credentials or use the credentials with which it was initialized |
| The server starts but uploads fail | Check the server output, bucket existence, endpoint, region, credentials, and S3 permissions. `/health` does not validate storage access |
| Files remain in `scan_failed` | Check that every scanner utility is installed and executable, ClamAV can reach `clamd`, and the moderation adapter follows the documented exit-code contract |
| Upload returns `413` | Check the user's plan file limit, `MAX_UPLOAD_MB`, and the request-body limit configured in front of the application |
| Upload returns `507` | The sum of stored files and active upload reservations exceeds the user's plan storage quota |
| Large transfers time out | Check `SERVER_READ_TIMEOUT`, `SERVER_WRITE_TIMEOUT`, and any proxy timeouts |
| Templates or translations cannot be found | Start from the repository root or set the corresponding `WEB_*` paths |
| Login does not persist over local HTTP | Check that `SESSION_COOKIE_SECURE=false` and the cookie path matches the application |
| Port 8080, 5432, or 5433 is already in use | Change `SERVER_ADDRESS`, or adjust the corresponding database port mapping together with its URL |
| The registration form rejects the beta key | Use `BETA_TEST_KEY` from the active configuration and restart after changing it |

## License

Lyrarma Cloud is distributed under the [MIT License](LICENSE)

## Direct upload lifecycle and recovery

The preferred upload API sends control messages through Go and file bytes to private S3 storage. Set `UPLOAD_GATEWAY_URL` to send file bytes through a streaming Nginx gateway on the UI origin; leave it empty for direct S3 uploads. The dashboard uses the returned URLs automatically. Existing `POST /api/files/upload` clients remain supported for files up to `UPLOAD_LEGACY_MAX_MB` (16 MiB by default); larger legacy requests return `413` and must migrate to upload sessions. Unlimited plans do not disable this compatibility-route limit.

The responsibilities are separated into HTTP adapters (`src/handlers/file_upload_handlers.go`), the upload coordinator (`src/services/uploads.go`), reconciliation (`src/services/upload_recovery.go`), PostgreSQL repositories and S3 operations. The scanner remains the only component that can approve a file. No new third-party application dependencies are required.

### API contracts

All session routes require the existing Bearer JWT. JSON control bodies are limited to 16 KiB; clients cannot set approval status, S3 keys or owners. Responses containing signed URLs use `Cache-Control: no-store`. Signing URLs requires an owned, nonexpired `uploading` session.

| Method and path | Result |
| --- | --- |
| `POST /api/files/uploads` | `201`: `{ "upload": { ... }, "part_count": 2, "parallel_parts": 4 }` |
| `GET /api/files/uploads/:id` | Owned session, geometry and concurrency; no S3 credentials or internal keys |
| `POST /api/files/uploads/:id/parts/:number` | `{ "url": "...", "method": "PUT", "headers": { ... }, "expires_at": "...", "size": 33554432 }` |
| `GET /api/files/uploads/:id/parts` | `{ "parts": [{ "number": 1, "size": 33554432, "etag": "...", "sha256": "..." }] }` |
| `POST /api/files/uploads/:id/complete` | File metadata with scan status `uploading`; repeated completion returns the same file |
| `DELETE /api/files/uploads/:id` | `202`: logical cancellation; quota remains reserved until verified cleanup |

Example creation body (all sizes are bytes):

```json
{
  "name": "video.mp4",
  "folder_id": "root",
  "size": 73400320,
  "content_type": "video/mp4"
}
```

Optionally include `sha256` as the 64-character hexadecimal full-file SHA-256. The scanner compares this digest before publishing. This is distinct from S3's multipart composite checksum. The client-provided MIME type is provisional and is replaced by content-based detection.

For each part, POST `{}` to its signing route, then PUT exactly that part's bytes to the returned URL, forwarding the returned headers. A browser supplies `Content-Length` automatically. Other clients must supply the exact returned size. When `checksum_sha256` is true, the signing body must contain `{"sha256":"<base64 SHA-256 of this part>"}`; for PUT mode this is the digest of the entire small file. S3 validates these checksums, and completion uses S3's returned part checksums. ETags remain opaque identifiers, never full-file cryptographic hashes.

For a fresh PUT session with no signed capability issued yet, the parts route
returns an empty list from durable session state without sending HEAD for a key
that cannot yet contain browser-uploaded data. Once any URL has been issued,
resuming still checks S3. Multipart lists and all completion checks remain
mandatory. An S3 403 is not treated as a missing object: permissions must still
allow HEAD/GET, listing and verified cleanup. See the
[HeadObject permission rules](https://docs.aws.amazon.com/AmazonS3/latest/API/API_HeadObject.html).

Use consecutive part numbers starting at 1 and the returned `part_size`. The final part may be smaller than 5 MiB. The service increases part size when necessary to remain within 10,000 parts, with a conservative application maximum of 5 TiB. Multipart starts at 64 MiB by default. Smaller files use the same signing route with part number 1 and a normal PUT.

Call completion only after every PUT succeeds. Do not send a client-selected ETag manifest: the service lists and validates all parts directly in S3, including pagination, expected sizes and checksums. `409` can mean another instance owns the operation; retry the same session with backoff. `503` means the outcome may be uncertain; keep the session ID and retry. Creating a new session is not an idempotent retry of creation, and outstanding reservations will remain until recovery expires them. A lost creation response is cleaned up automatically.

The browser stores only session identifiers and part digests/ETags in session storage. After reselecting a file in the same tab, it checks S3's list and recomputes each part's digest before skipping an existing part. Failed parts are retried four times with exponential delay and jitter. If browser storage is unavailable, uploading still works but resuming can require retransmission. File bytes and signed URLs are not persisted by the browser helper. Cookie-authenticated control routes under `/uploads` proxy small JSON messages to the same API; they reject cross-site requests and never proxy file bytes.

Other API changes:

- `GET /api/files` accepts `limit` (default 200, maximum 1000) and `offset` (default 0). Responses add `limit` and `offset`; `total` is the complete visible count. The dashboard provides page navigation. Offset pages can shift during concurrent writes; clients needing a consistent export should stop mutations or deduplicate IDs.
- `DELETE /api/files/:fileIDs` accepts up to 100 comma-separated IDs. It returns one JSON response with `results: [{id,status}]`, where accepted items have status 202. HTTP 200 means every item was queued, and HTTP 207 reports partial failure in a batch; a single rejected item returns its 4xx/5xx status. Repeating an accepted deletion is safe. Used space is released after physical cleanup rather than at request acceptance.
- Downloads support a single byte range, HTTP 206, suffix/open ranges, `Content-Range`, HTTP 416, `If-Range`, `Accept-Ranges` and exact lengths. Multiple ranges may be ignored with a complete 200 response. Only approved files can be downloaded; public lookups require `is_public = TRUE` and `status = 'approved'` in SQL. Streams are closed by Fiber and have a six-hour maximum lifetime.
- JWTs require HS256, an expiration claim and a safe nonempty user ID. Existing valid issued tokens keep working. Authentication routes and session creation have per-instance rate limits; active reservations are additionally limited per user in PostgreSQL.

### Durable state and data preservation

The upload state machine is `initializing → uploading → finalizing → completed`. Initializing/uploading sessions can become `aborted` or `failed`; finalizing sessions can become `failed` only after reconciliation proves a validation failure or confirmed absence after expiration and grace. Terminal states cannot be reopened. Upload state and file scanning state are independent.

Session creation locks the user's PostgreSQL row, verifies the destination folder, sums used and reserved bytes and inserts the reservation and session in one transaction. A successful multipart initiation is persisted before issuing any capabilities. A crash between S3 initiation and persisting the UploadId is recovered by listing and aborting multipart uploads for the exact server-generated key.

Completion persists an authoritative manifest before assembling S3 parts. It verifies the actual object size and a server-authored session marker before a single transaction inserts metadata, consumes the reservation and marks the session completed. The user's row and the session are locked consistently. An uncertain database COMMIT never causes object deletion: the next request or background pass reads persistent state and retries the same operation. Two instances cannot simultaneously own a healthy operation because a PostgreSQL transaction-scoped advisory lock is held on a dedicated connection during the S3 workflow. Configure PostgreSQL connection capacity for these pinned connections; the cloud pool has a minimum capacity of 32.

Small PUT capabilities target `uploads/<session>/object` in quarantine. Completion conditionally copies the verified object to `users/<owner>/files/<file>` before making it visible to the scanner. Replaying a still-valid PUT can only affect staging bytes. Multipart capabilities are tied to an UploadId and become unusable after completion. Approved large objects use multipart server-side copy when the provider rejects ordinary CopyObject for size. Scanner promotion and physical deletion share a file lock, preventing a delayed scanner from recreating an already-cleaned object.

Deleting a file sets `status = 'deleting'`, clears public access and inserts `file_deletions` in one transaction. All normal reads hide deleting files immediately. The maintenance worker deletes both bucket objects, confirms their absence, removes metadata and records a completed tombstone. Errors keep the obligation and quota intact. Scanner results atomically enqueue bucket-specific cleanup jobs, so failed quarantine deletion is retried after restart. Folder deletion creates the same obligations for every contained file; active uploads are canceled, and already-finalizing uploads reconcile into root so completed bytes are preserved. Folder creation, deletion and upload commits serialize on the owner row.

Recovery runs independently of HTTP, with separate bounded workers for uploads, user deletions and scan cleanup so one queue cannot block all others. It reconciles incomplete completions, aborts abandoned multipart uploads, verifies absence and releases terminal reservations only after capability expiry and a cleanup grace period. SDK requests have at most three attempts. Background retries persist capped exponential delays, up to one hour, and remain durable until success instead of silently discarding data after an attempt limit. Monitor repeated failures and queue age. Reconciliation cleans objects associated with tracked sessions and deletions; it intentionally does not guess ownership or delete untracked historical objects from a bucket listing. Review those through a separate inventory process.

Archive scanning never materializes archive-controlled paths. Members are decoded individually through stdout into server-created temporary files, with actual output bounded by declared sizes and a cumulative budget; traversal, links and duplicate names are rejected. External scanning still needs temporary disk for antivirus/media tools. Run it with an isolated temporary volume, storage/CPU/memory limits and an unprivileged account.

### Upload configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `UPLOAD_GATEWAY_URL` | Empty | Same-origin Nginx upload URL ending in `/_s3-upload/`; empty sends bytes directly to S3 |
| `UPLOAD_MULTIPART_THRESHOLD_MB` | `64` | Multipart threshold; a normal PUT must remain at most 5 GiB |
| `UPLOAD_PART_SIZE_MB` | `32` | Minimum chosen part size; allowed range 5 MiB–5 GiB |
| `UPLOAD_PARALLEL_PARTS` | `4` | Browser concurrency, 1–16 |
| `UPLOAD_MAX_ACTIVE` | `32` | Outstanding uncleaned sessions per user, including unlimited plans |
| `UPLOAD_URL_TTL` | `15m` | Capability lifetime, at most 1h and shorter than the session |
| `UPLOAD_SESSION_TTL` | `24h` | Session expiration; no new parts are signed after expiration |
| `UPLOAD_CLEANUP_GRACE` | `1h` | Additional delay before terminal quota release; at least the operation timeout |
| `UPLOAD_RECOVERY_INTERVAL` | `30s` | Maintenance polling interval |
| `UPLOAD_OPERATION_TIMEOUT` | `2m` | Bound for one control/S3 workflow |
| `UPLOAD_CHECKSUM_SHA256` | `false` | Enable S3 per-part SHA-256 and composite multipart checksum support |
| `UPLOAD_LEGACY_MAX_MB` | `16` | Maximum file accepted by the compatibility route, at most 64 MiB |

### Nginx upload gateway for Bucket.ru

Bucket.ru's S3 endpoint rejects browser PUT preflight. The gateway avoids that
request: the browser PUTs to `https://cloud.lyrarma.com/_s3-upload/...`, and Nginx
streams the original signed request to `https://s3.buckets.ru/`. Go handles only
upload control messages. Multipart sessions, quota reservations, resume and
quarantine/scanning keep the same lifecycle. The gateway uses server bandwidth
but does not buffer whole uploads in Go or Nginx.

Use the ready-to-install snippets and step-by-step instructions in
[`deploy/nginx/README.md`](deploy/nginx/README.md). They preserve the signed S3
Host/path/query, verify upstream TLS, restrict PUTs to generated quarantine keys,
strip application credentials and keep signatures out of upload logs.
Install the Nginx route before enabling `UPLOAD_GATEWAY_URL`; configure the exact
UI origin, `S3_USE_PATH_STYLE=true`, and keep `S3_ENDPOINT` pointing at S3.
Both buckets must remain private. The provider does not need browser CORS for
this same-origin path. The public `*.bckt.ru` distribution domain is not involved.

The application can print configuration matching its validated settings with
`--print-nginx-upload-config=http` or `--print-nginx-upload-config=server`,
without opening database or S3 connections. It returns an explicit 503 if a
configured gateway upload reaches Go instead of Nginx.

### S3 deployment requirements

Use HTTPS endpoints. With the gateway, S3 must be reachable from Nginx and Go;
without it, S3 must also be reachable from browsers. Direct presigned URLs use
`S3_ENDPOINT`, so an internal-only hostname will not work in direct mode. Keep both buckets private; block public ACLs and public bucket policies. The API identity needs object GET/HEAD/PUT/DELETE, server-side copy, multipart initiation/completion/abort, ListParts and ListMultipartUploads. Clients receive individual capabilities only.

The following CORS configuration applies only to **direct browser-to-S3** uploads,
with `UPLOAD_GATEWAY_URL` empty, on providers that support preflight. It is not
required for the same-origin Nginx gateway. Configure the quarantine bucket's
CORS for the exact deployed UI origins, for example:

```json
[
  {
    "AllowedOrigins": ["https://cloud.example.com"],
    "AllowedMethods": ["PUT", "GET", "HEAD"],
    "AllowedHeaders": ["content-type", "content-length", "x-amz-meta-upload-session", "x-amz-checksum-sha256"],
    "ExposeHeaders": ["ETag", "x-amz-checksum-sha256"],
    "MaxAgeSeconds": 300
  }
]
```

An upload-only template is available in
[`deploy/quarantine-cors.json`](deploy/quarantine-cors.json). Set its `AllowedOrigins`
to the deployed UI origin, such as `https://cloud.lyrarma.com`. This file uses
the S3 API/AWS CLI `CORSRules` wrapper; consoles that expect an array need only its
`CORSRules` array. Apply the rule to the quarantine bucket, not the public web
server. Preserve any existing rules: `PutBucketCors` replaces the complete bucket
configuration. Applying it requires administrative bucket CORS permissions; an
object read/write key may not have them. Keep the bucket private.

For a dedicated quarantine bucket with no other rules, an operator with an already
configured AWS CLI profile can apply the file explicitly:

```sh
aws --endpoint-url https://s3.buckets.ru --region ru-1 s3api put-bucket-cors \
  --bucket lyrarma-cloud-quarantine \
  --cors-configuration file://deploy/quarantine-cors.json
```

Panels that accept literal HTTP response headers should use one row for each
header name, with comma-separated values:

| Header | Value |
| --- | --- |
| `Access-Control-Allow-Origin` | `https://cloud.lyrarma.com` |
| `Access-Control-Allow-Methods` | `PUT` |
| `Access-Control-Allow-Headers` | `content-type, content-length, x-amz-meta-upload-session, x-amz-checksum-sha256` |
| `Access-Control-Expose-Headers` | `ETag, x-amz-checksum-sha256` |

The S3 configuration pattern `x-amz-*` is not a header prefix wildcard in an HTTP
`Access-Control-Allow-Headers` response; use the explicit names above. The literal
`x-amz-` does not authorize `x-amz-meta-upload-session`. The panel must apply these
headers to successful preflight OPTIONS responses as well as PUT responses;
headers added only to object GET/HEAD responses cannot enable browser uploads.

An unsigned diagnostic request can be sent without credentials or a signed upload URL:

```sh
curl --max-time 15 -i -X OPTIONS \
  'https://s3.buckets.ru/lyrarma-cloud-quarantine/uploads/cors-check/object' \
  -H 'Origin: https://cloud.lyrarma.com' \
  -H 'Access-Control-Request-Method: PUT' \
  -H 'Access-Control-Request-Headers: content-type,x-amz-meta-upload-session'
```

Some S3 gateways distinguish native storage requests from S3 requests using the
signature query parameters. An unsigned URL can therefore take a different route;
its 400 response alone does not prove that signed-upload preflight is unsupported.
For a diagnostic that selects the S3 route without any real credentials, run:

```sh
python3 tools/check_upload_cors.py
```

The defaults are `https://s3.buckets.ru`, bucket `lyrarma-cloud-quarantine`, region
`ru-1`, and origin `https://cloud.lyrarma.com`. Use `--help` or override the values:


```sh
python3 tools/check_upload_cors.py \
  --endpoint https://s3.buckets.ru \
  --bucket lyrarma-cloud-quarantine \
  --origin https://cloud.lyrarma.com --region ru-1
```

Exit status 0 means the probe received a successful preflight response with the
required CORS headers, 1 means preflight was not confirmed, and 2 means a network
or input error. An authorization error for dummy credentials is inconclusive;
use the actual browser preflight response to investigate further. The probe has
a 10-second network timeout and does not require AWS CLI or third-party Python
packages.

The probe sends only OPTIONS to a diagnostic object path with a current date and
explicitly fictitious signing parameters. It does not upload an object, change
bucket settings, or validate the real account's permissions. It prints CORS
response headers and the request ID without requiring a real signed upload URL.
A 405 `MethodNotAllowed` response naming `OPTIONS` and resource `OBJECT` means the
S3 handler rejected preflight before an object upload could start. Preserve that
request ID for provider support instead of sharing live signed URLs.

OpenStack Swift S3 API has a separate `cors_preflight_allow_origin` setting in its
`[filter:s3api]` configuration. If the provider uses Swift, ask it to check this
setting and enable the deployed UI origin; do not infer the provider's internal
configuration solely from its response headers. See the
[Swift S3 API implementation](https://github.com/openstack/swift/blob/master/swift/common/middleware/s3api/s3api.py).
This is a provider-side configuration, not a setting in the Lyrarma application.
The current upstream Swift S3 API also marks the standard `cors` subresource as
unsupported; the AWS CLI `PutBucketCors` example above applies only to providers
that implement that API. See its
[request routing](https://github.com/openstack/swift/blob/master/swift/common/middleware/s3api/s3request.py).
Do not keep changing custom object response headers when S3 preflight itself is
rejected with `MethodNotAllowed`; ask the provider to confirm the supported
browser-upload/CORS configuration.

The response must allow the exact origin, PUT, and all requested headers. A 400/403
response without the CORS headers blocks the browser before it sends the object.
If it persists after saving the bucket rule, ask the provider to enable or repair
OPTIONS/CORS handling on its S3 endpoint. Do not add OPTIONS to S3 `AllowedMethods`;
S3 handles preflight automatically. Changing Go API CORS headers cannot fix a
request made directly to the S3 host. Browser-side CORS/TLS/DNS errors are not
visible to the API process, and XHR cannot distinguish them programmatically; use
the browser console to identify the cause. Never copy the full signed URL into
logs or support tickets. No application restart is needed after a bucket CORS
change, but start a new upload attempt to repeat preflight.

Do not enable credentialed wildcard CORS on the Go API. Browser cookies authenticate the same-origin control bridge; the Nginx upload gateway strips them before forwarding, and direct S3 uploads receive no application cookies.

Before enabling direct uploads, run the integration suite against the actual provider, especially signed Content-Length enforcement, conditional CopySourceIfMatch, ListParts pagination, checksum modes and abort visibility. A presigned URL alone is not a universal provider-independent size limit. The implementation binds the exact length in the signature and rejects unexpected actual sizes before committing; providers that ignore signed lengths cannot safely enforce the storage quota and must not be used for direct uploads.

Configure AbortIncompleteMultipartUpload lifecycle rules on both buckets for abandoned direct and promotion uploads. Configure expiration only for the quarantine `uploads/` staging prefix, with retention longer than session expiry plus cleanup grace and the provider's maximum in-flight request duration. Never age-delete all quarantine or production objects: failed scans and user files may legitimately remain there. Requests started before URL expiry may finish later; repeated cleanup and lifecycle are required for late staging PUTs. Grace alone cannot impose a universal upper bound on an external provider's in-flight request duration.

Use unversioned staging or a deliberate noncurrent-version expiration policy. S3 delete markers hide current objects in versioned buckets but do not reclaim historical versions; logical user quotas do not count provider version history. Physical temporary usage can exceed logical quota while staging, scanning and promotion copies coexist. Monitor provider usage separately. Application retries preserve logical data but do not replace S3 durability, replication or backups.

### Storage error diagnostics

An application 503 on `GET /uploads/:id/parts` is a control-plane failure before
file transfer through Nginx. The underlying operation may be a database access,
S3 HeadObject for PUT mode, or ListParts for multipart mode. The response keeps
its generic `storage_unavailable` contract; do not infer bad credentials or an
upload gateway problem from that status alone.

`upload operation deferred`, `upload reconciliation deferred`, deletion and
cleanup failures log structured metadata: `error_type`, service/operation,
`http_status`, `api_code`, `request_id`, `storage_trans_id`, `sql_state` and
`cause_type`, where available. HTTP failures also include the method and static
route pattern. Session-marker validation reports
`validation_code=upload_session_mismatch`. Fields containing invalid or excessive
provider values are omitted. Provider messages, request URLs, query strings,
headers, SQL text and connection details are not included by this formatter.
See [AWS SDK error metadata](https://docs.aws.amazon.com/sdk-for-go/v2/developer-guide/handle-errors.html).

After updating and restarting, reproduce the failure and inspect the latest
`upload operation deferred` line. The HTTP status and request ID from S3 help
identify permission, endpoint or provider failures; DNS, TLS, timeout and
SQLSTATE categories distinguish network and database issues. An error while
reconciling an old session is retried with persisted backoff. It is not evidence
of a RAM leak and does not authorize deleting session records or freeing their
reservations before cleanup is confirmed.

For a server-side check using the same configuration and S3 credentials, run
the updated binary from the project directory with the same `CONFIG_FILE` and
environment settings as the server:

```sh
./bin/lyrarma-cloud --check-storage --storage-upload-id=c4cb2e341f1b47e5869a854a020dfe1a
```

Use the PUT session ID from the failing request. This command performs only
ListObjectsV2 for the exact object prefix (at most one result), HeadObject, and
GetObject with a one-byte range in the quarantine bucket. It consumes at most
one successful object byte and closes the response even if Range is ignored.
Known empty objects use GET without Range to avoid a meaningless 416 response.
The command never writes/deletes objects, changes bucket settings, connects to
databases or runs background workers. Without `--storage-upload-id`, it probes
a random nonexistent key; it does not create a session or object. Multipart
objects use different keys and are not covered by this PUT-specific probe.

Each request has a five-second timeout, and setup/probes share a 20-second
deadline. Output contains operation/outcome, sanitized error codes, request IDs
and presence/size/marker-match facts, not credentials, object contents or object
names from the listing. Exit 0 means the read probes succeeded or reported a
missing object; a failed listing or another failed request returns 1. Write,
copy, delete, multipart and browser gateway permissions are not tested.

A HEAD 403 is ambiguous: a missing object can produce 403 rather than 404 when
listing rights are unavailable. The GET error code and exact-prefix listing
provide additional evidence. Do not interpret every 403 as an absent object.
For Bucket.ru, check the active key's selected containers, read/write access
and expiration in **S3 Keys**. Both `S3_BUCKET` and `S3_QUARANTINE_BUCKET` must be
selected; keep the containers private. Ensure the access ID and secret in the
server configuration belong to the same active key. Restart the application
after changing its credentials. See the provider's
[key setup instructions](https://bucket.ru/docs).

### PostgreSQL migration and rollout

The legacy initializer is preserved, followed by embedded versioned SQL migrations under `src/storage/migrations`. Startup holds a PostgreSQL advisory transaction lock, applies additive changes and records them in `schema_migrations`. Version 001 adds upload mode, expected SHA-256, checksum flags, persisted manifest, capability/cleanup timestamps, retry state and cleanup completion; it permits empty PUT files. It adds `files.expected_sha256`, the `deleting` file status, durable `file_deletions` and `object_cleanup_jobs` outboxes and recovery/pagination indexes. Existing file IDs, object keys, owners, metadata and scan statuses are preserved. Populated legacy identity columns are retained rather than dropped automatically.

Back up both databases and buckets, restore a copy into staging and run the migration/integration suite there before production rollout. DDL takes locks, so schedule the first rollout for a suitable maintenance window. Drain old API instances before allowing the new lifecycle; an old binary cannot maintain the deletion outbox. Deploy API and browser assets together, set `SESSION_COOKIE_SECURE=true` behind HTTPS, preserve the external Host header at the reverse proxy and configure private bucket policies/CORS/lifecycle before inviting clients to upload. Do not manually release reservations or remove finalizing objects while the database outcome is uncertain. Roll back application binaries only after accounting for pending finalizations and deletion jobs; a schema downgrade is not performed automatically.

The ignored `web/templates/legal/` directory remains operator-supplied. Provide the existing private policy templates during deployment; this change does not publish or rewrite them.

### Verification

Run ordinary checks with the Go version declared by the module:

```sh
gofmt -w .
go vet ./...
go test ./...
go test -race ./...
go build ./...
node --test web/tests/*.test.cjs
LYRARMA_TEST_NGINX_BINARY=/usr/sbin/nginx go test ./src/storage -run TestNginxUploadGateway -count=1 -v
python3 -m unittest discover -s tools/nudenet -p 'test_*.py'
```

Real database/S3 tests are opt-in and create isolated schemas and uniquely named buckets. Use dedicated test credentials and a disposable S3 service:

```sh
export LYRARMA_TEST_DATABASE_URL='postgres://test:test@127.0.0.1:15432/test?sslmode=disable'
export LYRARMA_TEST_USERS_DATABASE_URL="$LYRARMA_TEST_DATABASE_URL"
export LYRARMA_TEST_S3_ENDPOINT='http://127.0.0.1:19000'
export LYRARMA_TEST_S3_ACCESS_KEY='test-access-key'
export LYRARMA_TEST_S3_SECRET_KEY='test-secret-key'
go test -race ./...
```

Without these variables the corresponding real-service tests explicitly skip; mock tests are not evidence of provider compatibility. Tests cover existing-schema migration, concurrent quota reservation, transactional completion, cross-instance locks, small PUT, multipart retries/resume, concurrent completion, lost acknowledgements, replay isolation, abort discovery, signed lengths and durable deletion. Capacity/load tests, actual production-provider behavior and external antivirus/media utility interoperability must also be validated in the target deployment.

### Audit verification record (2026-11-22)

Validation used Go 1.26.5 from the local toolchain cache and an isolated PostgreSQL 17.7 server. The system Go wrapper selected mismatched compiler/runtime versions and was bypassed without changing the system installation. Formatting, vet, build, ordinary tests and race tests passed. PostgreSQL tests include concurrent quota reservations, existing multipart-schema migration, folder/upload races, scan-cleanup outboxes, one-time legacy identity migration and a TCP proxy that drops a real COMMIT acknowledgement after the transaction has committed. Retrying that transaction preserves one metadata record and one quota charge. Browser tests passed (7 tests). Moderation adapter tests passed (9 tests), with 3 image tests skipped because optional image dependencies were unavailable.

Real S3 integration tests were added but could not execute in this environment: no Docker daemon was available; the MinIO binary endpoint returned HTTP 410; fetching/building MinIO and pulling its official image encountered dependency/registry network timeouts. Local HTTP fixtures verify the real AWS SDK's signed lengths, multipart pagination, abort confirmation and errors embedded in successful HTTP responses. These tests do not establish production-provider compatibility, multi-gigabyte throughput or external antivirus/media interoperability. Run the real-service suite against the intended S3 provider before rollout.

The audit changed the following existing files; pre-existing unrelated working-tree changes were preserved:

- Wiring/configuration: `src/main.go`, `src/api/api.go`, `src/config/config.go`, `src/config/load.go`, `example.env`.
- HTTP/auth/domain: `src/handlers/auth_handler.go`, `src/handlers/file_handlers.go`, `src/handlers/folder_handlers.go`, `src/middleware/auth.go`, `src/models/models.go`, `src/models/file_helpers.go`.
- Persistence: `src/storage/postgres.go`, `src/storage/postgres_auth.go`, `src/storage/postgres_files.go`, `src/storage/postgres_folders.go`, `src/storage/postgres_quota.go`, `src/storage/postgres_registration.go`, `src/storage/postgres_user_links.go`, `src/storage/postgres_users.go`, `src/storage/s3.go`.
- Scanning: `src/scanner/scanner.go`, `src/scanner/scanner_test.go`.
- Web interface: `src/webui/files.go`, `src/webui/policies_test.go`, `src/webui/session.go`, `src/webui/upload_test.go`, `src/webui/webui.go`, `web/static/dashboard.js`, `web/static/translations.json`, `web/templates/dashboard.html`, `web/tests/dashboard.test.cjs`.
- Documentation: `README.md`.

New components and their tests:

- `src/config/uploads.go`, `src/config/uploads_test.go`, `src/models/upload.go`, `src/models/upload_test.go`, `src/middleware/auth_test.go`.
- `src/handlers/doc.go`, `src/handlers/file_upload_handlers.go`, `src/handlers/file_handlers_test.go`.
- `src/services/uploads.go`, `src/services/upload_recovery.go`, `src/services/maintenance.go`, `src/services/downloads.go`, `src/services/uploads_test.go`, `src/services/uploads_integration_test.go`, `src/services/downloads_test.go`.
- `src/storage/doc.go`, `src/storage/migrations.go`, `src/storage/migrations/001_upload_lifecycle.sql`, `src/storage/postgres_uploads.go`, `src/storage/postgres_deletions.go`, `src/storage/postgres_object_cleanup.go`, `src/storage/postgres_pagination.go`, `src/storage/postgres_uploads_integration_test.go`, `src/storage/postgres_commit_fault_test.go`.
- `src/storage/s3_uploads.go`, `src/storage/s3_downloads.go`, `src/storage/s3_promotion.go`, `src/storage/s3_uploads_test.go`, `src/storage/s3_multipart_test.go`.
- `src/scanner/archives.go`, `src/scanner/archives_test.go`, `src/scanner/process_unix.go`, `src/scanner/process_other.go`.
- `src/webui/uploads.go`, `web/static/uploads.js`, `web/tests/uploads.test.cjs`.

No production migration or bucket operation was performed. Test services used disposable local data and were stopped after validation. Runtime secrets and private legal templates were preserved. Deployment still requires backups, the provider compatibility suite, private-bucket/CORS/lifecycle configuration, capacity testing, supplied policy templates and monitoring of persistent retry queues. Browser hashing allocates one part per active worker; tune part size and concurrency for client memory. Keep scanner security tools enabled in production.
