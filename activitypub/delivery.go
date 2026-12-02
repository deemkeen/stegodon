package activitypub

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/deemkeen/stegodon/domain"
	"github.com/deemkeen/stegodon/util"
)

// DeliveryDeps holds dependencies for delivery operations
type DeliveryDeps struct {
	Database   Database
	HTTPClient HTTPClient
}

// StartDeliveryWorker starts a background worker that processes the delivery queue.
// Returns a stop function that can be called to gracefully stop the worker.
func StartDeliveryWorker(conf *util.AppConfig) func() {
	slog.Info("Starting ActivityPub delivery worker", "component", "delivery")

	ticker := time.NewTicker(10 * time.Second)
	stop := make(chan struct{})

	go func() {
		for {
			select {
			case <-ticker.C:
				processDeliveryQueue(conf)
			case <-stop:
				ticker.Stop()
				slog.Info("ActivityPub delivery worker stopped", "component", "delivery")
				return
			}
		}
	}()

	return func() {
		close(stop)
	}
}

// processDeliveryQueue processes pending deliveries from the queue.
// This is the production wrapper that uses the default database.
func processDeliveryQueue(conf *util.AppConfig) {
	deps := &DeliveryDeps{
		Database:   NewDBWrapper(),
		HTTPClient: defaultHTTPClient,
	}
	processDeliveryQueueWithDeps(conf, deps)
}

// processDeliveryQueueWithDeps processes pending deliveries from the queue.
// This version accepts dependencies for testing.
func processDeliveryQueueWithDeps(conf *util.AppConfig, deps *DeliveryDeps) {
	database := deps.Database

	// Get pending deliveries (max 50 at a time)
	err, items := database.ReadPendingDeliveries(50)
	if err != nil {
		slog.Error("Failed to read delivery queue", "component", "delivery", "error", err)
		return
	}

	if items == nil || len(*items) == 0 {
		return
	}

	slog.Info("Processing pending deliveries", "component", "delivery", "count", len(*items))

	for _, item := range *items {
		if err := deliverActivityWithDeps(&item, conf, deps); err != nil {
			// Failed delivery - retry with exponential backoff
			item.Attempts++
			backoffMinutes := []int{1, 5, 15, 60, 240, 1440}[min(item.Attempts-1, 5)]
			item.NextRetryAt = time.Now().Add(time.Duration(backoffMinutes) * time.Minute)

			if item.Attempts >= 10 {
				// Give up after 10 attempts
				slog.Warn("Giving up on delivery", "component", "delivery", "inbox", item.InboxURI, "attempts", item.Attempts)
				database.DeleteDelivery(item.Id)
			} else {
				slog.Warn("Delivery failed, will retry", "component", "delivery", "inbox", item.InboxURI, "attempts", item.Attempts, "retry_in_minutes", backoffMinutes, "error", err)
				database.UpdateDeliveryAttempt(item.Id, item.Attempts, item.NextRetryAt)
			}
		} else {
			// Successful delivery - remove from queue
			slog.Info("Delivered activity", "component", "delivery", "inbox", item.InboxURI)
			database.DeleteDelivery(item.Id)
		}
	}
}

// deliverActivity attempts to deliver a single activity to an inbox.
// This is the production wrapper that uses the default database and HTTP client.
func deliverActivity(item *domain.DeliveryQueueItem, conf *util.AppConfig) error {
	deps := &DeliveryDeps{
		Database:   NewDBWrapper(),
		HTTPClient: defaultHTTPClient,
	}
	return deliverActivityWithDeps(item, conf, deps)
}

// deliverActivityWithDeps attempts to deliver a single activity to an inbox.
// This version accepts dependencies for testing.
func deliverActivityWithDeps(item *domain.DeliveryQueueItem, conf *util.AppConfig, deps *DeliveryDeps) error {
	// Parse the activity JSON
	var activity map[string]any
	if err := json.Unmarshal([]byte(item.ActivityJSON), &activity); err != nil {
		return fmt.Errorf("failed to parse activity JSON: %w", err)
	}

	// Extract actor from activity
	actor, ok := activity["actor"].(string)
	if !ok {
		return fmt.Errorf("activity missing actor field")
	}

	// Extract username from actor URI
	// actor format: "https://example.com/users/alice"
	parts := strings.Split(actor, "/")
	if len(parts) < 2 {
		return fmt.Errorf("invalid actor URI: %s", actor)
	}
	username := parts[len(parts)-1]

	// Get local account
	database := deps.Database
	err, localAccount := database.ReadAccByUsername(username)
	if err != nil {
		return fmt.Errorf("failed to get local account: %w", err)
	}

	// Parse private key
	privateKey, err := ParsePrivateKey(localAccount.WebPrivateKey)
	if err != nil {
		return fmt.Errorf("failed to parse private key: %w", err)
	}

	// Calculate digest for HTTP signature
	activityBytes := []byte(item.ActivityJSON)
	hash := sha256.Sum256(activityBytes)
	digest := "SHA-256=" + base64.StdEncoding.EncodeToString(hash[:])

	// Create HTTP request
	req, err := http.NewRequest("POST", item.InboxURI, bytes.NewReader(activityBytes))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/activity+json")
	req.Header.Set("Accept", "application/activity+json")
	req.Header.Set("User-Agent", "stegodon/1.0 ActivityPub")
	req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("Digest", digest)

	// Sign request
	keyID := fmt.Sprintf("https://%s/users/%s#main-key", conf.Conf.SslDomain, username)
	if err := SignRequest(req, privateKey, keyID); err != nil {
		return fmt.Errorf("failed to sign request: %w", err)
	}

	// Send request
	client := deps.HTTPClient
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("remote server returned status: %d", resp.StatusCode)
	}

	return nil
}

// min returns the minimum of two integers
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
