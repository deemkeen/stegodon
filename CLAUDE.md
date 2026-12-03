# CLAUDE.md

This file provides guidance to Claude Code when working with code in this repository.

## Project Overview

**stegodon** is an SSH-first fediverse multi-user blog written in Go using [Charm Tools](https://github.com/charmbracelet). Users connect via SSH and create notes in a terminal interface. Notes can be subscribed to via RSS and federate via ActivityPub to the Fediverse (Mastodon, Pleroma, etc.) and optionally viewed in a web browser.

## Build and Run Commands

```bash
# Build and run
go build && ./stegodon

# Run tests
go test ./...

# Development workflow (always run after changes)
go clean && go test ./... && go build

# Run with ActivityPub enabled
STEGODON_WITH_AP=true STEGODON_SSLDOMAIN=yourdomain.com ./stegodon

# Run in single-user mode
STEGODON_SINGLE=true ./stegodon

# Run with closed registration
STEGODON_CLOSED=true ./stegodon

# Run in SSH-only mode (no web UI, but RSS/ActivityPub still work)
STEGODON_SSH_ONLY=true ./stegodon
```

## Configuration

Environment variables:
- `STEGODON_HOST` - Bind address for SSH and HTTP (default: 127.0.0.1; use 0.0.0.0 in Docker)
- `STEGODON_SSHPORT` - SSH port (default: 23232)
- `STEGODON_HTTPPORT` - HTTP port (default: 9999)
- `STEGODON_SSLDOMAIN` - Public domain for ActivityPub (default: example.com)
- `STEGODON_WITH_AP` - Enable ActivityPub (default: false)
- `STEGODON_SINGLE` - Single-user mode (default: false)
- `STEGODON_CLOSED` - Close registration (default: false)
- `STEGODON_SSH_ONLY` - SSH-only mode, disables web UI but keeps RSS/ActivityPub (default: false)
- `STEGODON_NODE_DESCRIPTION` - NodeInfo description
- `STEGODON_MAX_CHARS` - Maximum note length (default: 150, max: 300)
- `STEGODON_SHOW_GLOBAL` - Show global timeline in TUI and web (default: false)
- `STEGODON_SHOW_TOS` - Show terms of service acceptance screen (default: false)
- `STEGODON_IDLE_TIMEOUT` - SSH session idle timeout in minutes (default: 30)
- `STEGODON_RELAY_RETENTION_DAYS` - Delete relay posts nobody interacted with after N days (default: 30; 0 = keep forever)
- `STEGODON_ACTIVITY_RETENTION_DAYS` - Delete processed remote log activities (Delete, Undo, Update, Like, Announce, ...) after N days (default: 7; 0 = keep forever)
- `STEGODON_TRUSTED_PROXIES` - Comma-separated reverse proxy IPs/CIDRs trusted for X-Forwarded-For (default: loopback + private networks; `none` = trust no proxy)
- `STEGODON_ALLOW_PRIVATE_NETWORKS` - Disable the SSRF guard for outbound requests, development only (default: false)
- `STEGODON_LOG_FORMAT` - `text` or `json` (default: text)
- `STEGODON_LOG_LEVEL` - `debug`, `info`, `warn`, `error` (default: info)
- `STEGODON_WITH_JOURNALD` - Linux journald logging (default: false)
- `STEGODON_WITH_PPROF` - Enable pprof on localhost:6060 (default: false)

File locations:
- Config: `~/.config/stegodon/config.yaml` (or `./config.yaml`)
- Database: `~/.config/stegodon/database.db` (or `./database.db`)
- SSH key: `~/.config/stegodon/.ssh/stegodonhostkey`

## Architecture

### Application Lifecycle

The application uses a structured lifecycle pattern in `app/app.go`:
- `App` struct encapsulates config, SSH server, and HTTP server
- `New()` creates the app instance
- `Initialize()` runs migrations, a first retention cleanup, the one-time switch to incremental vacuum, and sets up servers
- `Start()` starts servers and the retention worker (every 6 hours), then blocks until shutdown signal
- `Shutdown()` stops the delivery and retention workers, then gracefully stops HTTP then SSH with 30s timeout

### Dual Server Model

The application runs two concurrent servers:
- **SSH Server** (port 23232): TUI client connections via [wish](https://github.com/charmbracelet/wish)
- **HTTP Server** (port 9999): RSS feeds, web UI, and ActivityPub endpoints via [gin](https://github.com/gin-gonic/gin)

Both servers support graceful shutdown on SIGTERM/SIGINT.

### TUI Architecture

Built with [bubbletea v2](https://charm.land/bubbletea/v2) MVC pattern. Main orchestrator in `ui/supertui.go`.

**Views:**
- `createuser` - First-time username selection
- `writenote` - Note creation (with reply mode)
- `myposts` - User's own notes with edit/delete
- `hometimeline` - Combined local + federated timeline
- `globalposts` - Global timeline (all local + all federated posts, admin-enabled)
- `threadview` - Thread/conversation view
- `profileview` - User profile with avatar and recent posts (supports both local and remote/federated users)
- `followuser` - Follow remote users
- `followers` / `following` - Relationship lists
- `localusers` - Browse local users
- `notifications` - View and manage notifications
- `relay` - Manage ActivityPub relay subscriptions (admin)
- `admin` - Admin panel
- `search` - Full-text search overlay (FTS5, activated with `/` from timelines)
- `accountsettings` - Profile editing, avatar upload, account deletion
- `terms` - Terms of service acceptance screen

**Navigation:** Tab cycles forward, Shift+Tab backward. Press Ctrl+N for notifications. Enter opens threads, Esc returns. Press `/` to search from any timeline view.

### Database Layer

SQLite with WAL mode. Singleton pattern with connection pooling (max 8 open / 4 idle connections). Per-connection pragmas include `cache_size(-16000)` (16 MB page cache) and `mmap_size(268435456)` (256 MB memory map, shared through the OS page cache) and `journal_size_limit(67108864)` (WAL file truncated to 64 MB after checkpoints).

**Core tables:** `accounts`, `notes`, `hashtags`, `note_hashtags`

**ActivityPub tables:** `follows`, `remote_accounts`, `activities`, `likes`, `boosts`, `delivery_queue`, `note_mentions`, `relays`

**Admin/feature tables:** `bans`, `notifications`, `info_boxes`, `server_message`, `upload_tokens`, `terms_and_conditions`, `user_terms_acceptance`, `deleted_usernames` (names of deleted accounts stay reserved; actor/WebFinger answer 410)

**Bookkeeping:** `schema_migrations` (names of one-time data migrations already applied)

**Full-text search tables:** `posts_fts` (FTS5 virtual table, content + author only, `prefix='2 3'`; bm25 ranks only the newest 500 matches, one-letter tokens are ignored), `posts_fts_lookup` (source_id → fts_rowid mapping with source_type and created_at)

**Denormalized counters:** `reply_count`, `like_count`, `boost_count` on notes and activities for performance.

**Timeline queries:** each UNION branch of the home/global timeline is sorted and limited on its own and pins a time-ordered partial index with `INDEXED BY` (`timelineIndexes` in `db/migrations.go`: `idx_activities_timeline_top`, `idx_activities_relay_timeline`, `idx_boosts_remote_timeline`, `idx_boosts_local_timeline`). The partial index WHERE clauses must match the query filters word for word (`sqlTopLevelRemoteCreate`). Indexes in `obsoleteIndexes` are dropped on start.

**Retention** (`db/retention.go`): relay posts nobody interacted with (not from followed accounts, not liked/boosted/replied to locally, no replies from outside the relay) are deleted after `relayRetentionDays` (default 30), remote log activities (everything except Create/Follow/Accept, never local rows) after `activityRetentionDays` (default 7); 0 disables either rule. Runs at startup and every 6 hours in batches of 500, also removing search index rows and fixing reply counts, then releases free pages with `PRAGMA incremental_vacuum`.

### ActivityPub Layer

Located in `activitypub/`:
- `httpsig.go` - RSA-SHA256 HTTP signature signing/verification
- `actors.go` - Remote actor fetching and caching (24h TTL)
- `inbox.go` - Incoming activity processing
- `outbox.go` - Outgoing activity sending
- `delivery.go` - Background queue worker with exponential backoff
- `deps.go` - Database and HTTP client interfaces
- `db_wrapper.go` - Production database adapter

### Web Layer

Located in `web/`:
- `router.go` - Gin HTTP routing
- `rss.go` - RSS feed generation
- `handlers.go` - Web UI handlers
- `activitypub.go` - ActivityPub endpoint handlers

## Directory Structure

```
stegodon/
├── app/             # Application lifecycle (App struct, Start, Shutdown)
├── activitypub/     # ActivityPub federation protocol
├── assets/          # Shared embedded assets (logo)
├── cli/             # Non-interactive SSH CLI commands
├── db/              # Database layer (SQLite operations, migrations, retention)
├── domain/          # Domain models (Account, Note, Activity, Relay, etc.)
├── middleware/      # SSH middleware (auth, TUI handler)
├── ui/              # TUI components
│   ├── common/      # Shared styles, commands, session states, layout
│   ├── createuser/  # Username selection
│   ├── writenote/   # Note creation
│   ├── myposts/     # User's notes
│   ├── hometimeline/# Combined timeline
│   ├── globalposts/ # Global timeline (all posts)
│   ├── threadview/  # Thread display
│   ├── profileview/ # User profile display
│   ├── followuser/  # Follow interface
│   ├── followers/   # Followers list
│   ├── following/   # Following list
│   ├── localusers/  # Local user browser
│   ├── search/      # Full-text search overlay (FTS5)
│   ├── relay/       # Relay management (admin)
│   ├── admin/       # Admin panel
│   ├── header/      # Navigation bar
│   ├── accountsettings/ # Profile and account settings
│   ├── notifications/ # Notifications view
│   └── terms/       # Terms of service acceptance
├── util/            # Utilities (config, crypto, helpers, avatar rendering including LoadRemoteAvatarImage)
├── web/             # HTTP server (RSS, ActivityPub, web UI)
│   └── templates/   # HTML templates (embedded)
└── main.go          # Entry point
```

## Key Patterns

### Database Migrations

`db.RunStartupMigrations()` (`db/schema_migrations.go`) runs on every start:
- Schema steps (`CREATE TABLE/INDEX IF NOT EXISTS`, `ADD COLUMN`) are idempotent and always run.
- Data migrations (backfills, cleanups, seeding, key conversion) run once via `runOnce` / `runOnceTx` and are recorded by name in `schema_migrations`; a failed one is retried on the next start.
- Add a new data migration with a new name constant (next number). Never rename or reuse a name.
- `0012_incremental_vacuum` (run from `app.Initialize` via `EnableIncrementalVacuum`) switches the database to `auto_vacuum=INCREMENTAL` with a full `VACUUM` once: it blocks while running, needs free disk space about the size of the database and can take minutes on large databases.

### Outbound HTTP

Requests to URLs from remote servers (actors, objects, WebFinger, avatars, deliveries) must use `util.NewSafeHTTPClient` (or the activitypub `defaultHTTPClient`, which wraps it). It blocks loopback/private/link-local targets after DNS resolution and on redirects (SSRF guard). `STEGODON_ALLOW_PRIVATE_NETWORKS=true` disables it for local development.

### Logging

Use `log/slog` with a constant message and key/value attributes (`slog.Warn("Signature verification failed", "signer", uri, "error", err)`). `util.SetupLogging` installs the handler (text/JSON, optional journald); do not capture `slog.Default()` in package-level variables, since they would be created before setup.

### Auto-Refresh View Pattern

Timeline views that auto-refresh must track active state to prevent goroutine leaks. `ActivateViewMsg` / `DeactivateViewMsg` are targeted: they carry a `View common.ViewID` (`ViewHome`, `ViewMyPosts`, `ViewGlobal`, `ViewNotifications`, `ViewThread`; the zero value `ViewAll` addresses every view, used by tests), and each model ignores messages not meant for it via `msg.For(...)`. At login only home and notifications are activated; the global timeline loads when it is opened. A tick generation counter drops ticks left over from an earlier activation, so exactly one ticker chain runs per active view (see `ui/hometimeline/hometimeline.go`):

```go
type Model struct {
    isActive      bool
    tickerRunning bool // a tick is pending or its load is in flight
    tickGen       int  // bumped on (de)activation; older ticks are dropped
}

type refreshTickMsg struct{ gen int }

func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
    switch msg := msg.(type) {
    case common.ActivateViewMsg:
        if !msg.For(common.ViewHome) {
            return m, nil
        }
        m.isActive = true
        m.tickGen++
        m.tickerRunning = false
        return m, loadData()
    case common.DeactivateViewMsg:
        if !msg.For(common.ViewHome) {
            return m, nil
        }
        m.isActive = false
        m.tickerRunning = false
        m.tickGen++
        return m, nil
    case refreshTickMsg:
        if !m.isActive || msg.gen != m.tickGen {
            return m, nil // stale tick or inactive: stop this chain
        }
        m.tickerRunning = false
        return m, loadData() // dataLoadedMsg schedules the next tick
    case dataLoadedMsg:
        if m.isActive && !m.tickerRunning {
            m.tickerRunning = true
            return m, tickRefresh(m.tickGen)
        }
        return m, nil
    }
}
```

### Dependency Injection for Testing

ActivityPub handlers use interfaces for testability:

```go
type Database interface {
    ReadAccByUsername(username string) (error, *domain.Account)
    // ... other methods
}

type HTTPClient interface {
    Do(req *http.Request) (*http.Response, error)
}

// Production: DBWrapper wraps real database
// Testing: MockDatabase with configurable behavior
```

## ActivityPub Features

**Implemented:**
- Follow/unfollow remote users (WebFinger discovery)
- Auto-accept incoming follows
- Federate notes to followers
- Receive posts from followed accounts
- HTTP signature authentication
- Delivery queue with exponential backoff
- Actor caching (24h TTL)
- Replies and threading (inReplyTo)
- Recursive reply counts
- Like/unlike posts
- Content warnings
- Hashtag parsing
- Relay subscriptions (FediBuzz, YUKIMOCHI)
- Relay pause/resume and content deletion

**Protocol Support:**
- Follow/Accept/Undo activities
- Create/Update/Delete activities
- Like activities
- Announce activities (relay content)
- WebFinger, NodeInfo 2.0/2.1

## Relay Support

Two relay types supported:

**FediBuzz** (hashtag-based):
- Subscribe to `https://relay.fedi.buzz/tag/music`
- Content wrapped in Announce activities

**YUKIMOCHI** (firehose):
- Subscribe to `https://relay.toot.yukimochi.jp`
- Raw Create activities forwarded
- Uses shared inbox (`/inbox`)
- Follow object: `https://www.w3.org/ns/activitystreams#Public`

**Relay features:**
- Pause/resume individual relays (paused relays log but don't save content)
- Delete all relay content from timeline
- Signature verification against relay's key (signer differs from actor)

**Relay management keys (admin panel):**
- `a` - Add relay
- `d` - Delete/unsubscribe
- `p` - Pause/resume
- `r` - Retry failed
- `x` - Clear all relay content

## Test Coverage

Run tests: `go test ./...`
Run with coverage: `go test ./... -cover`

Key coverage areas:
- `domain` - 100% (data structures)
- `createuser` - 87% (username selection)
- `hometimeline` - 78% (timeline view)
- `myposts` - 67% (user notes)
- `util` - 63% (crypto, config)
- `activitypub` - 60% (federation)
- `threadview` - 51% (thread display)
- `db` - 38% (database ops)
- `writenote` - 37% (note creation)

## Development Notes

- Go 1.27+
- Single binary distribution (assets embedded via `embed` package)
- SSH host key auto-generated on first run
- Terminal: 24-bit color, minimum 115x28
- Public keys SHA256-hashed before storage

### SQLite Timestamp Handling (IMPORTANT)

SQLite stores timestamps without timezone info. When reading back, the Go SQLite driver adds a "Z" suffix (e.g., `2026-01-21T01:30:04Z`), but these are **local time, not UTC**.

**Critical**: Always handle Z-suffix timestamps BEFORE RFC3339 parsing. The `parseTimestamp()` function in `db/db.go` strips the Z suffix and parses as local time. If you parse with RFC3339 first, "Z" is interpreted as UTC, causing timestamps to be off by the timezone offset (e.g., 1 hour in CET).

```go
// WRONG: RFC3339 treats Z as UTC
time.Parse(time.RFC3339, "2026-01-21T01:30:04Z") // → 01:30 UTC = 02:30 CET

// CORRECT: Strip Z and parse as local
time.ParseInLocation("2006-01-02 15:04:05", "2026-01-21 01:30:04", time.Local) // → 01:30 CET
```

**Symptoms of incorrect parsing**: `time.Since()` returns negative values (time in future), causing "just now" to display for old timestamps.

## Releasing

Run `scripts/release.sh X.Y.Z` on a clean, pushed `main`: it checks, bumps `util/version.txt`, commits `Release vX.Y.Z`, tags and pushes atomically. The tag runs `.github/workflows/release.yml` (tests once, then GoReleaser and the Docker image in parallel, then, if configured through repository variables, the deploy via `scripts/deploy-server.sh` (database backup, health wait) and the announcement; see DOCKER.md "Automatic Deployment"). `latest` only moves on releases; main pushes publish `main`/`main-<sha>`. CI images use `Dockerfile.release` with natively cross-compiled binaries; keep its runtime stage in sync with `Dockerfile`. See [specs/ops/distribution.md](specs/ops/distribution.md).

## Documentation

- [DATABASE.md](DATABASE.md) - Schema and tables
- [FEDERATION.md](FEDERATION.md) - ActivityPub details
- [DOCKER.md](DOCKER.md) - Docker deployment
- [README.md](README.md) - User documentation
