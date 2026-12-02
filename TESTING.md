# Testing stegodon

There are three layers of tests:

1. **Go tests** (`go test ./...`): unit and handler tests, run in CI for every pull request, push to `main` and release tag.
2. **Federation with a real fediverse server**: `./test-federation.sh` puts your local instance on a public HTTPS domain through a Cloudflare Tunnel, so Mastodon, GoToSocial & co. can talk to it.
3. **Automated end-to-end test with two instances**: two isolated stegodon instances, each with its own tunnel, whose TUIs are driven through `tmux`. The two accounts follow each other and exchange posts over real HTTPS federation. This covers what Go tests cannot reach: the SSH TUI, the delivery queue, and federation between two servers.

## 1. Go tests

```bash
go clean && go test ./... && go build    # project default after every change
go test -race -short ./...               # race detector
go vet ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

CI (`.github/workflows/pr-test.yml`) runs gofmt, `go vet`, build, tests, race tests and `govulncheck`. The Docker image and GoReleaser only publish after these jobs pass.

## 2. Federation with a real server: `test-federation.sh`

The script starts a Cloudflare Tunnel and then stegodon with the matching domain:

```bash
brew install cloudflared   # once (other platforms: see the cloudflared docs)
go build
./test-federation.sh
```

Without a Cloudflare account it uses a *quick tunnel*: a random `https://<name>.trycloudflare.com` domain that changes on every run. Remote servers cache actors per domain, so each run is a new identity on the fediverse.

For a stable domain, use a named tunnel. This needs `cloudflared tunnel login`, a tunnel and a DNS route:

```bash
cloudflared tunnel create stegodon-dev
cloudflared tunnel route dns stegodon-dev dev.example.com
CF_TUNNEL=stegodon-dev CF_HOSTNAME=dev.example.com ./test-federation.sh
```

What the script does:

- Starts `cloudflared` and reads the assigned domain from its log.
- Exports the stegodon settings and starts `./stegodon`: `STEGODON_WITH_AP`, `STEGODON_SSLDOMAIN`, `STEGODON_SHOW_GLOBAL`, `STEGODON_SHOW_TOS` and `STEGODON_WITH_PPROF`. `STEGODON_HTTPPORT` and `STEGODON_SSHPORT` are passed through.
- Waits until the domain resolves on a public resolver (`dig @1.1.1.1`) before querying it, then checks `/.well-known/nodeinfo` through the tunnel.
- Stops stegodon and the tunnel on Ctrl+C. A running tunnel makes the instance public, so don't leave it running.

### Manual test against Mastodon

1. Connect with `ssh localhost -p 23232`. Choose a username (e.g. `alice`), a display name and a bio. If a terms screen appears, accept it with Enter.
2. Write a note: Tab to the write view, type, then **Ctrl+S**.
3. On Mastodon, search for `@alice@<name>.trycloudflare.com` and follow. stegodon accepts follows automatically, and your Mastodon account shows up under *Followers*.
4. In stegodon, Tab to *Follow User*, enter `yourname@mastodon.social` and press Enter. Posts from that account appear in the home timeline.
5. Write another note in stegodon and check that it shows up in your Mastodon home timeline. Reply, like and boost in both directions.

## 3. Automated end-to-end test with two instances (tmux)

A TUI can't be driven with `go test`, but `tmux` can do it: `tmux send-keys` types into a detached terminal and `tmux capture-pane -p` returns the screen as text. This lets a script, or Claude Code, run the full flow without a human at the keyboard.

### Prerequisites

`tmux`, `cloudflared`, `dig`, `sqlite3` and an SSH key used only for testing:

```bash
ssh-keygen -t ed25519 -N '' -f ~/.ssh/testkey
```

### Isolated instances

stegodon looks for its files in this order: `./config.yaml` and `./database.db` in the working directory, then `~/.config/stegodon/`. Two rules keep the instances apart:

- Give each instance its **own working directory** that has no `config.yaml` and no `database.db`. Don't use the repository root, because it contains a `config.yaml`.
- Point `HOME` at a directory inside it. Database, SSH host key and avatars then go to `<dir>/home/.config/stegodon/` and never touch your real `~/.config/stegodon`.

```bash
go build
E2E=$(mktemp -d -t stegodon-e2e)
for i in A B; do
  mkdir -p "$E2E/inst$i/home"
  cp stegodon test-federation.sh "$E2E/inst$i/"
done

# Instance A: SSH 23301, HTTP 9301 / instance B: SSH 23302, HTTP 9302
# Logs go to run.log; tmux sessions are 130x35 (the TUI needs at least 115x28).
tmux new-session -d -s instA -x 130 -y 35 \
  "cd $E2E/instA && HOME=$E2E/instA/home STEGODON_SSHPORT=23301 STEGODON_HTTPPORT=9301 ./test-federation.sh 2>&1 | tee run.log"
tmux new-session -d -s instB -x 130 -y 35 \
  "cd $E2E/instB && HOME=$E2E/instB/home STEGODON_SSHPORT=23302 STEGODON_HTTPPORT=9302 ./test-federation.sh 2>&1 | tee run.log"

# Wait until both are ready and read their domains (check each file separately)
until grep -q 'Ready for federation testing' "$E2E/instA/run.log" 2>/dev/null; do sleep 2; done
until grep -q 'Ready for federation testing' "$E2E/instB/run.log" 2>/dev/null; do sleep 2; done
DOMAIN_A=$(grep -oE '[a-z0-9-]+\.trycloudflare\.com' "$E2E/instA/run.log" | head -1)
DOMAIN_B=$(grep -oE '[a-z0-9-]+\.trycloudflare\.com' "$E2E/instB/run.log" | head -1)
echo "A=$DOMAIN_A B=$DOMAIN_B"
```

The instances reach each other through their public tunnel domains, just like two real servers. Outbound requests to private or loopback addresses are blocked by the SSRF guard. If you federate two instances directly over `localhost` or a LAN without a tunnel, start them with `STEGODON_ALLOW_PRIVATE_NETWORKS=true`.

### Driving the TUI

```bash
SSH="ssh -i ~/.ssh/testkey -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
tmux new-session -d -s alice -x 130 -y 35 "$SSH -p 23301 localhost"
tmux new-session -d -s bob   -x 130 -y 35 "$SSH -p 23302 localhost"

# wait_for <session> <text>: poll the screen until <text> appears (30 s timeout)
wait_for() {
  for _ in $(seq 1 30); do
    tmux capture-pane -p -t "$1" | grep -q "$2" && return 0
    sleep 1
  done
  echo "timeout waiting for '$2' in $1"; tmux capture-pane -p -t "$1"; return 1
}

# tsend <session> <text>: send text, then Enter separately (text and Enter in one
# send-keys call can lose the Enter while the TUI is still busy)
tsend() { tmux send-keys -t "$1" "$2"; sleep 0.5; tmux send-keys -t "$1" Enter; }

# Register: username, display name, bio
for u in alice bob; do
  wait_for $u "choose wisely"
  tsend $u "$u"
  wait_for $u "leave empty to skip"
  tsend $u "$u e2e"                    # display name
  wait_for $u "save profile"
  tsend $u "e2e test account"          # bio
  wait_for $u "new note"
done

# Look at the screen at any time
tmux capture-pane -p -t alice
```

Key names for `send-keys`: `Enter`, `Escape`, `Tab`, `BTab` (Shift+Tab), `C-s` (post), `C-n` (notifications), `C-u` (clear input), `Up`/`Down`, and `/` for search. Send text and control keys in separate calls. After each action, use `wait_for` instead of a fixed `sleep`, because the TUI and the delivery queue work asynchronously. The bottom line of the screen names the focused view (`focused > follow`, `focused > write`, ...), so `tmux capture-pane -p -t alice | tail -1` tells a script where it is.

A typical flow:

1. alice: Tab until `focused > follow`, `tsend alice "bob@$DOMAIN_B"`, then wait for the follow to show up under *following*.
2. bob follows `alice@$DOMAIN_A` the same way.
3. alice: Tab until `focused > write`, `tmux send-keys -t alice "hello bob"`, then `tmux send-keys -t alice C-s`.
4. bob: Tab to the home timeline and `wait_for bob "<text of the note>"`. Delivery runs every few seconds.
5. bob replies (Enter opens the thread), alice checks notifications (`C-n`).
6. Check the web UI and RSS of both instances with `curl https://$DOMAIN_A/u/alice` and `curl https://$DOMAIN_A/feed?username=alice`.
7. Account deletion: in bob's *settings* view press `d`, `y`, `y`. Then check:
   - alice's instance has removed bob's posts and remote account (`Delete(Actor)`).
   - `https://$DOMAIN_B/users/bob` and its WebFinger answer `410 Gone`.
   - A new registration as `bob` (any case) on instance B is refused.

You can check the state directly in each instance's database:

```bash
sqlite3 "$E2E/instA/home/.config/stegodon/database.db" \
  "SELECT activity_type, actor_uri, created_at FROM activities ORDER BY created_at DESC LIMIT 5;"
sqlite3 "$E2E/instB/home/.config/stegodon/database.db" \
  "SELECT inbox_uri, attempts, next_retry_at FROM delivery_queue;"
```

### Forged and tampered requests

Security checks are tested with real, signed requests. This small tool signs a JSON body with a user's key and posts it to an inbox. Put it in its own directory, outside the repository:

```go
// forge/main.go — usage: forge <private-key.pem> <keyId> <inbox-url> <body.json>
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/deemkeen/stegodon/activitypub"
)

func main() {
	pemBytes, _ := os.ReadFile(os.Args[1])
	key, err := activitypub.ParsePrivateKey(string(pemBytes))
	if err != nil {
		panic(err)
	}
	body, _ := os.ReadFile(os.Args[4])
	req, _ := http.NewRequest("POST", os.Args[3], bytes.NewReader(body))
	h := sha256.Sum256(body)
	req.Header.Set("Content-Type", "application/activity+json")
	req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("Digest", "SHA-256="+base64.StdEncoding.EncodeToString(h[:]))
	if err := activitypub.SignRequest(req, key, os.Args[2]); err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	out, _ := io.ReadAll(resp.Body)
	fmt.Printf("%d %s\n", resp.StatusCode, out)
}
```

```bash
mkdir forge && cd forge   # with main.go from above
go mod init forge
go mod edit -replace github.com/deemkeen/stegodon=/path/to/stegodon
go mod tidy && go build

# bob's private key from instance B
sqlite3 "$E2E/instB/home/.config/stegodon/database.db" \
  "SELECT web_private_key FROM accounts WHERE username='bob';" > bob.pem
```

Cases worth testing against `https://$DOMAIN_A/users/alice/inbox`:

| Request | Expected |
|---------|----------|
| Create signed by bob, `actor` = bob, object on bob's host | 202 |
| Create signed by bob, `actor` = some other account | 401 `Signer does not match actor` |
| Create with `object.id` or `attributedTo` on another host | 401 `Object origin mismatch` |
| Delete of another account's post | 401 |
| `Date` 13 hours old (change the tool) | 401 `Invalid signature` |
| Body changed after signing (change the tool) | 401 `Invalid signature` |
| Note content with `<script>` / `javascript:` links | stored, but escaped in web UI and RSS |

### Cleanup

```bash
tmux kill-session -t alice; tmux kill-session -t bob
tmux send-keys -t instA C-c; tmux send-keys -t instB C-c   # stops stegodon and the tunnel
sleep 3; tmux kill-session -t instA; tmux kill-session -t instB
rm -rf "$E2E"
```

### Pitfalls

- **DNS negative caching:** if a fresh `trycloudflare.com` name is queried before it exists, the local resolver caches NXDOMAIN for minutes. Both stegodon and `curl` then fail to reach it. The script waits on `dig @1.1.1.1` for this reason; don't query the domain any earlier yourself.
- **Quick tunnels refuse to start** while `~/.cloudflared/config.yml` exists. Move it aside, or use a named tunnel.
- **Mixed-up domains:** `grep -h` over both logs prints the domains in an unpredictable order. Read each `run.log` separately.
- **Terminal size:** below 115x28 the TUI shows a "terminal too small" screen instead of the views.
- **Public exposure:** both instances are reachable from the internet while the tunnels run. Stop them when you're done.

## Troubleshooting

### "User not found" when searching from Mastodon

- `STEGODON_SSLDOMAIN` must match the tunnel domain exactly (`test-federation.sh` sets it for you).
- `STEGODON_WITH_AP=true` is required.
- Check WebFinger directly:

```bash
curl "https://<domain>/.well-known/webfinger?resource=acct:alice@<domain>"
```

The response must contain a `self` link of type `application/activity+json` pointing to `https://<domain>/users/alice`. For usernames of deleted accounts the endpoint answers `410 Gone`.

### Posts not federating

```bash
sqlite3 ~/.config/stegodon/database.db \
  "SELECT inbox_uri, attempts, next_retry_at FROM delivery_queue ORDER BY created_at DESC LIMIT 10;"
```

- The delivery worker runs every 10 seconds, retries with exponential backoff and gives up after 10 attempts.
- Logs are structured (`STEGODON_LOG_FORMAT=json` for JSON, `STEGODON_LOG_LEVEL=debug` for more detail). Look for delivery failures, signature errors and rejected inbox requests.
- Incoming requests are rejected with 401 if the signature doesn't cover `(request-target)`, `host`, `date` and `digest`, if `Date` is more than 12 hours old (or more than 1 hour in the future), or if the body doesn't match `Digest`. A large clock skew on your machine causes the same.

### Database locked errors

- Only run one stegodon instance per database.
- Check WAL mode: `sqlite3 ~/.config/stegodon/database.db "PRAGMA journal_mode;"` should return `wal`.

## Database Inspection

```bash
# Remote accounts you've discovered
sqlite3 ~/.config/stegodon/database.db "SELECT username, domain, actor_uri FROM remote_accounts;"

# Follows
sqlite3 ~/.config/stegodon/database.db "SELECT * FROM follows;"

# Recent activities
sqlite3 ~/.config/stegodon/database.db "SELECT activity_type, actor_uri, created_at FROM activities ORDER BY created_at DESC LIMIT 10;"

# Applied one-time data migrations
sqlite3 ~/.config/stegodon/database.db "SELECT name, applied_at FROM schema_migrations;"
```

Use `./database.db` instead if the instance uses a local database, or `<dir>/home/.config/stegodon/database.db` for the isolated E2E instances.

## Production Deployment Notes

Tunnels are for development. For production:

1. Use a real domain with DNS pointing to your server.
2. Put a reverse proxy with TLS in front of port 9999 (Caddy or nginx; see [DOCKER.md](DOCKER.md)).
3. If the proxy doesn't connect from loopback or a private network, set `STEGODON_TRUSTED_PROXIES`.
4. Start with `STEGODON_WITH_AP=true STEGODON_SSLDOMAIN=yourdomain.com ./stegodon`.

## Federation Checklist

- [ ] Tunnel running, `test-federation.sh` reports the nodeinfo check as OK
- [ ] WebFinger returns valid JSON
- [ ] Mastodon (or a second stegodon instance) finds the account
- [ ] Follow in both directions works, *Followers*/*Following* are correct
- [ ] Posts appear on the other side, including replies, likes and boosts
- [ ] Edits and deletes federate
- [ ] Account deletion removes the account's content on the other instance
- [ ] Forged and tampered requests are rejected (see the table above)

## Known Limitations

- Quick tunnel domains change on every run (use a named tunnel for a stable domain).
- No media attachments.
- All follows are accepted automatically.

## Getting Help

Open an issue at https://github.com/deemkeen/stegodon/issues with the error logs, the commands you used, the WebFinger output and the `delivery_queue` contents.
