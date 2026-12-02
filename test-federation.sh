#!/bin/bash

# test-federation.sh
# Helper script to run stegodon behind a Cloudflare Tunnel for local federation testing.
#
# Modes:
#   Quick tunnel (default, no Cloudflare account needed):
#     ./test-federation.sh
#     -> random https://<name>.trycloudflare.com domain, changes on every run
#
#   Named tunnel (stable domain, requires `cloudflared tunnel login` + a configured tunnel):
#     CF_TUNNEL=stegodon-dev CF_HOSTNAME=dev.example.com ./test-federation.sh
#     -> the tunnel's DNS route must point CF_HOSTNAME at this tunnel
#        (cloudflared tunnel route dns stegodon-dev dev.example.com)
#
# Note: remote servers cache actors and keys per domain. With a quick tunnel every run
# is a new domain, i.e. a fresh identity on the fediverse; use a named tunnel if you need
# follows to survive restarts.

set -e

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Configuration
LOCAL_PORT="${STEGODON_HTTPPORT:-9999}"
SSH_PORT="${STEGODON_SSHPORT:-23232}"
CF_TUNNEL="${CF_TUNNEL:-}"
CF_HOSTNAME="${CF_HOSTNAME:-}"
TUNNEL_LOG="$(mktemp -t stegodon-cloudflared.XXXXXX)"
TUNNEL_TIMEOUT=30

print_info() {
    echo -e "${BLUE}[INFO]${NC} $1"
}

print_success() {
    echo -e "${GREEN}[SUCCESS]${NC} $1"
}

print_warning() {
    echo -e "${YELLOW}[WARNING]${NC} $1"
}

print_error() {
    echo -e "${RED}[ERROR]${NC} $1"
}

# Cleanup function
cleanup() {
    echo ""
    print_info "Shutting down..."

    # Stop stegodon first so it stops accepting federation traffic
    if [ -n "$STEGODON_PID" ] && kill -0 "$STEGODON_PID" 2>/dev/null; then
        print_info "Stopping stegodon (PID: $STEGODON_PID)"
        kill "$STEGODON_PID" 2>/dev/null || true
        wait "$STEGODON_PID" 2>/dev/null || true
    fi

    if [ -n "$TUNNEL_PID" ] && kill -0 "$TUNNEL_PID" 2>/dev/null; then
        print_info "Stopping cloudflared (PID: $TUNNEL_PID)"
        kill "$TUNNEL_PID" 2>/dev/null || true
        wait "$TUNNEL_PID" 2>/dev/null || true
    fi

    rm -f "$TUNNEL_LOG"
    print_success "Cleanup complete"
}

trap cleanup EXIT INT TERM

# Check if stegodon binary exists
if [ ! -f "./stegodon" ]; then
    print_error "stegodon binary not found. Please run 'go build' first."
    exit 1
fi

print_success "Found stegodon binary"

# Check if cloudflared is installed
if ! command -v cloudflared &> /dev/null; then
    print_error "cloudflared is not installed."
    echo "Install with:"
    echo "  brew install cloudflared"
    echo "  or see https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/"
    exit 1
fi

print_success "Found cloudflared at $(which cloudflared)"

if [ -n "$CF_TUNNEL" ] && [ -z "$CF_HOSTNAME" ]; then
    print_error "CF_TUNNEL is set but CF_HOSTNAME is missing."
    echo "Usage: CF_TUNNEL=<tunnel-name> CF_HOSTNAME=<public-hostname> ./test-federation.sh"
    exit 1
fi

# Step 1: Start the tunnel (stegodon needs the public domain before it starts)
if [ -n "$CF_TUNNEL" ]; then
    print_info "Starting named Cloudflare tunnel '${CF_TUNNEL}' -> http://127.0.0.1:${LOCAL_PORT}"
    cloudflared tunnel --no-autoupdate run --url "http://127.0.0.1:${LOCAL_PORT}" "$CF_TUNNEL" >"$TUNNEL_LOG" 2>&1 &
    TUNNEL_PID=$!
    PUBLIC_DOMAIN="$CF_HOSTNAME"

    sleep 3
    if ! kill -0 "$TUNNEL_PID" 2>/dev/null; then
        print_error "cloudflared failed to start:"
        cat "$TUNNEL_LOG"
        exit 1
    fi
else
    # Quick tunnels refuse to start when a cloudflared config file exists
    for cfg in "$HOME/.cloudflared/config.yml" "$HOME/.cloudflared/config.yaml"; do
        if [ -f "$cfg" ]; then
            print_warning "Found $cfg - quick tunnels are not supported while it exists."
            print_warning "Move it aside temporarily or use a named tunnel (CF_TUNNEL/CF_HOSTNAME)."
        fi
    done

    print_info "Starting Cloudflare quick tunnel -> http://127.0.0.1:${LOCAL_PORT}"
    cloudflared tunnel --no-autoupdate --url "http://127.0.0.1:${LOCAL_PORT}" >"$TUNNEL_LOG" 2>&1 &
    TUNNEL_PID=$!

    # Wait for cloudflared to print the assigned trycloudflare.com URL
    PUBLIC_DOMAIN=""
    for _ in $(seq 1 "$TUNNEL_TIMEOUT"); do
        if ! kill -0 "$TUNNEL_PID" 2>/dev/null; then
            print_error "cloudflared exited unexpectedly:"
            cat "$TUNNEL_LOG"
            exit 1
        fi
        PUBLIC_DOMAIN=$(grep -oE 'https://[a-z0-9-]+\.trycloudflare\.com' "$TUNNEL_LOG" | head -n 1 | sed 's#https://##')
        if [ -n "$PUBLIC_DOMAIN" ]; then
            break
        fi
        sleep 1
    done

    if [ -z "$PUBLIC_DOMAIN" ]; then
        print_error "Timed out after ${TUNNEL_TIMEOUT}s waiting for the quick tunnel URL:"
        cat "$TUNNEL_LOG"
        exit 1
    fi
fi

print_success "Tunnel ready: https://${PUBLIC_DOMAIN}"

# Show existing accounts (local database.db if present)
if [ -f "database.db" ]; then
    print_info "Using existing database.db"

    ACCOUNT_COUNT=$(sqlite3 database.db "SELECT COUNT(*) FROM accounts;" 2>/dev/null || echo "0")
    if [ "$ACCOUNT_COUNT" != "0" ]; then
        print_info "Found $ACCOUNT_COUNT existing account(s)"

        USERNAMES=$(sqlite3 database.db "SELECT username FROM accounts;" 2>/dev/null || echo "")
        if [ -n "$USERNAMES" ]; then
            echo "Existing users:"
            echo "$USERNAMES" | while read -r user; do
                echo "  - @$user@${PUBLIC_DOMAIN}"
            done
        fi
    fi
else
    print_info "No local database.db - stegodon uses ~/.config/stegodon/database.db or creates it"
fi

echo ""

# Set up stegodon environment
export STEGODON_WITH_AP=true
export STEGODON_SSLDOMAIN=${PUBLIC_DOMAIN}
export STEGODON_HTTPPORT=${LOCAL_PORT}
export STEGODON_SSHPORT=${SSH_PORT}
export STEGODON_WITH_PPROF=true
export STEGODON_SHOW_GLOBAL=true
export STEGODON_SHOW_TOS=true

echo "======================================================================"
echo -e "${GREEN}stegodon Configuration${NC}"
echo "======================================================================"
echo "Host:          127.0.0.1"
echo "SSH Port:      ${SSH_PORT}"
echo "HTTP Port:     ${LOCAL_PORT}"
echo "SSL Domain:    ${PUBLIC_DOMAIN}"
echo "ActivityPub:   enabled"
echo "======================================================================"
echo ""

# Step 2: Start stegodon
print_info "Starting stegodon..."
./stegodon &
STEGODON_PID=$!

print_info "Waiting for stegodon to start..."
sleep 2

if ! kill -0 "$STEGODON_PID" 2>/dev/null; then
    print_error "stegodon failed to start"
    exit 1
fi

print_success "stegodon started (PID: $STEGODON_PID)"

# Step 3: Check the tunnel end-to-end
# Wait until the new hostname resolves publicly before querying it locally: an early
# lookup lets the local resolver cache NXDOMAIN, and stegodon (which resolves remote
# instances through the same resolver) would then fail for minutes.
if command -v dig &> /dev/null; then
    print_info "Waiting for DNS of ${PUBLIC_DOMAIN}..."
    for _ in $(seq 1 60); do
        if [ -n "$(dig +short @1.1.1.1 "$PUBLIC_DOMAIN" 2>/dev/null | head -n 1)" ]; then
            break
        fi
        sleep 1
    done
    sleep 2
fi

if command -v curl &> /dev/null; then
    if curl -fsS --max-time 15 "https://${PUBLIC_DOMAIN}/.well-known/nodeinfo" >/dev/null 2>&1; then
        print_success "Tunnel reaches stegodon (/.well-known/nodeinfo OK)"
    else
        print_warning "Could not reach https://${PUBLIC_DOMAIN}/.well-known/nodeinfo yet (DNS may need a few seconds)"
    fi
fi

echo ""
echo "======================================================================"
echo -e "${GREEN}Federation Testing Ready${NC}"
echo "======================================================================"
echo "Public URL:    https://${PUBLIC_DOMAIN}"
echo "Local:         http://localhost:${LOCAL_PORT}"
if [ -n "$CF_TUNNEL" ]; then
    echo "Tunnel:        ${CF_TUNNEL} (named)"
else
    echo "Tunnel:        quick tunnel (domain changes on every run)"
fi
echo "======================================================================"
echo ""

print_info "Connect via SSH: ${GREEN}ssh localhost -p ${SSH_PORT}${NC}"
print_info "Web UI:          ${GREEN}https://${PUBLIC_DOMAIN}${NC}"
echo ""
print_info "To stop: Press Ctrl+C (stops both stegodon and cloudflared)"
echo ""

print_success "Ready for federation testing!"
echo ""

# Wait for either process to exit
wait $STEGODON_PID $TUNNEL_PID
