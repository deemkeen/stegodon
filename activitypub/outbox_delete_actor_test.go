package activitypub

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/deemkeen/stegodon/domain"
	"github.com/deemkeen/stegodon/util"
	"github.com/google/uuid"
)

// recordingHTTPClient is a concurrency-safe HTTP client that records POSTed bodies.
type recordingHTTPClient struct {
	mu     sync.Mutex
	bodies map[string][]byte
	sigs   map[string]string
	fail   map[string]bool
}

func (c *recordingHTTPClient) Do(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies[req.URL.String()] = body
	c.sigs[req.URL.String()] = req.Header.Get("Signature")
	status := http.StatusAccepted
	if c.fail[req.URL.String()] {
		status = http.StatusInternalServerError
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
}

func TestSendDeleteActorWithDeps(t *testing.T) {
	mockDB := NewMockDatabase()
	keypair, err := GenerateTestKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	account := CreateTestAccount("alice", keypair)
	mockDB.AddAccount(account)

	addRemote := func(name, inbox string) *domain.RemoteAccount {
		r := &domain.RemoteAccount{
			Id:       uuid.New(),
			Username: name,
			Domain:   "remote.example",
			ActorURI: "https://remote.example/users/" + name,
			InboxURI: inbox,
		}
		mockDB.AddRemoteAccount(r)
		return r
	}
	follower := addRemote("bob", "https://remote.example/users/bob/inbox")
	followed := addRemote("carol", "https://other.example/users/carol/inbox")
	// Same inbox as the follower: must be deduplicated
	sharedFollower := addRemote("dave", "https://remote.example/users/bob/inbox")
	failing := addRemote("erin", "https://down.example/inbox")

	mockDB.AddFollow(&domain.Follow{Id: uuid.New(), AccountId: follower.Id, TargetAccountId: account.Id, Accepted: true, CreatedAt: time.Now()})
	mockDB.AddFollow(&domain.Follow{Id: uuid.New(), AccountId: sharedFollower.Id, TargetAccountId: account.Id, Accepted: true, CreatedAt: time.Now()})
	mockDB.AddFollow(&domain.Follow{Id: uuid.New(), AccountId: failing.Id, TargetAccountId: account.Id, Accepted: true, CreatedAt: time.Now()})
	mockDB.AddFollow(&domain.Follow{Id: uuid.New(), AccountId: account.Id, TargetAccountId: followed.Id, Accepted: true, CreatedAt: time.Now()})
	mockDB.CreateRelay(&domain.Relay{Id: uuid.New(), ActorURI: "https://relay.example/actor", InboxURI: "https://relay.example/inbox", Status: "active"})

	conf := &util.AppConfig{}
	conf.Conf.SslDomain = "local.example.com"

	client := &recordingHTTPClient{
		bodies: map[string][]byte{},
		sigs:   map[string]string{},
		fail:   map[string]bool{"https://down.example/inbox": true},
	}

	sent, failed := SendDeleteActorWithDeps(account, conf, mockDB, client)

	wantInboxes := []string{
		"https://remote.example/users/bob/inbox",
		"https://other.example/users/carol/inbox",
		"https://relay.example/inbox",
		"https://down.example/inbox",
	}
	if len(client.bodies) != len(wantInboxes) {
		t.Fatalf("delivered to %d inboxes, want %d: %v", len(client.bodies), len(wantInboxes), client.bodies)
	}
	if sent != 3 || failed != 1 {
		t.Errorf("sent=%d failed=%d, want 3/1", sent, failed)
	}

	actorURI := "https://local.example.com/users/alice"
	for _, inbox := range wantInboxes {
		body, ok := client.bodies[inbox]
		if !ok {
			t.Errorf("no delivery to %s", inbox)
			continue
		}
		var activity map[string]any
		if err := json.Unmarshal(body, &activity); err != nil {
			t.Fatalf("invalid JSON to %s: %v", inbox, err)
		}
		if activity["type"] != "Delete" || activity["actor"] != actorURI || activity["object"] != actorURI {
			t.Errorf("unexpected activity to %s: %v", inbox, activity)
		}
		if client.sigs[inbox] == "" {
			t.Errorf("delivery to %s is not signed", inbox)
		}
	}
}
