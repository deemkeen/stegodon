package activitypub

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/deemkeen/stegodon/domain"
	"github.com/deemkeen/stegodon/util"
	"github.com/google/uuid"
)

// inboxTestEnv bundles a mock database, mock HTTP client and local account for
// end-to-end tests of HandleInboxWithDeps (signature verification + authorization).
type inboxTestEnv struct {
	t    *testing.T
	db   *MockDatabase
	http *MockHTTPClient
	conf *util.AppConfig
	deps *InboxDeps
}

func newInboxTestEnv(t *testing.T) *inboxTestEnv {
	t.Helper()
	mockDB := NewMockDatabase()
	mockDB.AddAccount(&domain.Account{Id: uuid.New(), Username: "alice"})
	mockHTTP := NewMockHTTPClient()
	conf := &util.AppConfig{}
	conf.Conf.SslDomain = "local.example.com"
	return &inboxTestEnv{
		t:    t,
		db:   mockDB,
		http: mockHTTP,
		conf: conf,
		deps: &InboxDeps{Database: mockDB, HTTPClient: mockHTTP},
	}
}

// addRemoteActor generates a key pair and serves an actor document at actorURI.
func (e *inboxTestEnv) addRemoteActor(actorURI string) *TestKeyPair {
	e.t.Helper()
	kp, err := GenerateTestKeyPair()
	if err != nil {
		e.t.Fatalf("GenerateTestKeyPair: %v", err)
	}
	actor := ActorResponse{
		ID:                actorURI,
		Type:              "Person",
		PreferredUsername: "someone",
		Inbox:             actorURI + "/inbox",
	}
	actor.PublicKey.ID = actorURI + "#main-key"
	actor.PublicKey.Owner = actorURI
	actor.PublicKey.PublicKeyPem = kp.PublicPEM
	if err := e.http.SetJSONResponse(actorURI, 200, actor); err != nil {
		e.t.Fatalf("SetJSONResponse: %v", err)
	}
	return kp
}

// post signs body with kp under keyId and delivers it to alice's inbox.
func (e *inboxTestEnv) post(body string, kp *TestKeyPair, keyId string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest("POST", "https://local.example.com/users/alice/inbox", bytes.NewReader([]byte(body)))
	hash := sha256.Sum256([]byte(body))
	req.Header.Set("Content-Type", "application/activity+json")
	req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	req.Header.Set("Host", "local.example.com")
	req.Header.Set("Digest", "SHA-256="+base64.StdEncoding.EncodeToString(hash[:]))
	if err := SignRequest(req, kp.PrivateKey, keyId); err != nil {
		e.t.Fatalf("SignRequest: %v", err)
	}
	rec := httptest.NewRecorder()
	HandleInboxWithDeps(rec, req, "alice", e.conf, e.deps)
	return rec
}

func createActivityJSON(activityID, actor, objectID, attributedTo string) string {
	return `{
		"@context": "https://www.w3.org/ns/activitystreams",
		"id": "` + activityID + `",
		"type": "Create",
		"actor": "` + actor + `",
		"object": {
			"id": "` + objectID + `",
			"type": "Note",
			"content": "<p>hello</p>",
			"published": "2026-01-01T00:00:00Z",
			"attributedTo": "` + attributedTo + `"
		}
	}`
}

func TestInboxAuth_SignerNotActor_NoRelay_Rejected(t *testing.T) {
	env := newInboxTestEnv(t)
	attacker := "https://evil.example/users/mallory"
	victim := "https://victim.example/users/bob"
	kp := env.addRemoteActor(attacker)

	body := createActivityJSON(victim+"/statuses/1/activity", victim, victim+"/statuses/1", victim)
	rec := env.post(body, kp, attacker+"#main-key")

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d (%s)", rec.Code, rec.Body.String())
	}
	if len(env.db.Activities) != 0 {
		t.Errorf("expected no stored activities, got %d", len(env.db.Activities))
	}
}

func TestInboxAuth_SignerNotActor_DeleteRejected(t *testing.T) {
	env := newInboxTestEnv(t)
	attacker := "https://evil.example/users/mallory"
	victim := "https://victim.example/users/bob"
	kp := env.addRemoteActor(attacker)

	// Victim has a stored post
	env.db.AddActivity(&domain.Activity{
		Id:           uuid.New(),
		ActivityURI:  victim + "/statuses/1/activity",
		ActivityType: "Create",
		ActorURI:     victim,
		ObjectURI:    victim + "/statuses/1",
	})

	body := `{"id":"https://evil.example/d/1","type":"Delete","actor":"` + victim + `","object":"` + victim + `/statuses/1"}`
	rec := env.post(body, kp, attacker+"#main-key")

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	if _, act := env.db.ReadActivityByObjectURI(victim + "/statuses/1"); act == nil {
		t.Error("victim's post must not be deleted")
	}
}

func TestInboxAuth_SignerEqualsActor_Accepted(t *testing.T) {
	env := newInboxTestEnv(t)
	bob := "https://remote.example/users/bob"
	kp := env.addRemoteActor(bob)

	// A reply to one of our posts is accepted without a follow relationship;
	// the key point here is that authentication passes.
	body := `{"id":"https://remote.example/likes/1","type":"Like","actor":"` + bob + `","object":"https://local.example.com/notes/` + uuid.New().String() + `"}`
	rec := env.post(body, kp, bob+"#main-key")

	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("expected request to pass authentication, got 401 (%s)", rec.Body.String())
	}
}

func TestInboxAuth_KeyIdPathVariant_Accepted(t *testing.T) {
	// GoToSocial-style keyId: https://host/users/bob/main-key (path, not fragment)
	env := newInboxTestEnv(t)
	bob := "https://gts.example/users/bob"
	kp, err := GenerateTestKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	keyURL := bob + "/main-key"
	actor := ActorResponse{ID: bob, Type: "Person", PreferredUsername: "bob", Inbox: bob + "/inbox"}
	actor.PublicKey.ID = keyURL
	actor.PublicKey.Owner = bob
	actor.PublicKey.PublicKeyPem = kp.PublicPEM
	if err := env.http.SetJSONResponse(keyURL, 200, actor); err != nil {
		t.Fatal(err)
	}

	body := `{"id":"https://gts.example/likes/1","type":"Like","actor":"` + bob + `","object":"https://local.example.com/notes/` + uuid.New().String() + `"}`
	rec := env.post(body, kp, keyURL)

	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("path-style keyId on the actor's host should authenticate, got 401 (%s)", rec.Body.String())
	}
}

func TestInboxAuth_RelayForwardedCreate_Accepted(t *testing.T) {
	env := newInboxTestEnv(t)
	relayActor := "https://relay.example/actor"
	author := "https://remote.example/users/carol"
	kp := env.addRemoteActor(relayActor)
	env.addRemoteActor(author)
	env.db.CreateRelay(&domain.Relay{Id: uuid.New(), ActorURI: relayActor, InboxURI: "https://relay.example/inbox", Status: "active"})

	body := createActivityJSON(author+"/statuses/9/activity", author, author+"/statuses/9", author)
	rec := env.post(body, kp, relayActor+"#main-key")

	if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("expected relay content to be accepted, got %d (%s)", rec.Code, rec.Body.String())
	}
	_, stored := env.db.ReadActivityByURI(author + "/statuses/9/activity")
	if stored == nil {
		t.Fatal("relay-forwarded Create should be stored")
	}
	if !stored.FromRelay {
		t.Error("expected FromRelay=true")
	}
}

func TestInboxAuth_PausedRelay_NotStored(t *testing.T) {
	env := newInboxTestEnv(t)
	relayActor := "https://relay.example/actor"
	author := "https://remote.example/users/carol"
	kp := env.addRemoteActor(relayActor)
	env.db.CreateRelay(&domain.Relay{Id: uuid.New(), ActorURI: relayActor, InboxURI: "https://relay.example/inbox", Status: "active", Paused: true})

	body := createActivityJSON(author+"/statuses/9/activity", author, author+"/statuses/9", author)
	rec := env.post(body, kp, relayActor+"#main-key")

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for paused relay, got %d", rec.Code)
	}
	if len(env.db.Activities) != 0 {
		t.Errorf("paused relay content must not be stored, got %d activities", len(env.db.Activities))
	}
}

func TestInboxAuth_RelayCannotForwardFollow(t *testing.T) {
	env := newInboxTestEnv(t)
	relayActor := "https://relay.example/actor"
	victim := "https://remote.example/users/carol"
	kp := env.addRemoteActor(relayActor)
	env.db.CreateRelay(&domain.Relay{Id: uuid.New(), ActorURI: relayActor, InboxURI: "https://relay.example/inbox", Status: "active"})

	for _, typ := range []string{"Follow", "Like", "Undo"} {
		body := `{"id":"https://remote.example/x/` + typ + `","type":"` + typ + `","actor":"` + victim + `","object":"https://local.example.com/users/alice"}`
		rec := env.post(body, kp, relayActor+"#main-key")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s forwarded by relay: expected 401, got %d", typ, rec.Code)
		}
	}
}

func TestInboxAuth_CreateObjectOnForeignHost_Rejected(t *testing.T) {
	env := newInboxTestEnv(t)
	bob := "https://remote.example/users/bob"
	kp := env.addRemoteActor(bob)

	body := createActivityJSON(bob+"/statuses/1/activity", bob, "https://victim.example/users/eve/statuses/1", bob)
	rec := env.post(body, kp, bob+"#main-key")

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestInboxAuth_CreateAttributedToOther_Rejected(t *testing.T) {
	env := newInboxTestEnv(t)
	bob := "https://remote.example/users/bob"
	kp := env.addRemoteActor(bob)

	body := createActivityJSON(bob+"/statuses/1/activity", bob, bob+"/statuses/1", "https://remote.example/users/eve")
	rec := env.post(body, kp, bob+"#main-key")

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestHandleUpdateActivity_ForeignNote_Rejected(t *testing.T) {
	mockDB := NewMockDatabase()
	owner := "https://remote.example/users/bob"
	attacker := "https://remote.example/users/eve"
	noteID := "https://remote.example/users/bob/statuses/1"
	original := `{"original":true}`
	mockDB.AddActivity(&domain.Activity{
		Id:           uuid.New(),
		ActivityURI:  noteID + "/activity",
		ActivityType: "Create",
		ActorURI:     owner,
		ObjectURI:    noteID,
		RawJSON:      original,
	})
	deps := &InboxDeps{Database: mockDB, HTTPClient: NewMockHTTPClient()}

	body := []byte(`{"id":"https://remote.example/u/1","type":"Update","actor":"` + attacker + `","object":{"id":"` + noteID + `","type":"Note","content":"pwned"}}`)
	if err := handleUpdateActivityWithDeps(body, "alice", deps); err == nil {
		t.Fatal("expected unauthorized error")
	}
	_, act := mockDB.ReadActivityByObjectURI(noteID)
	if act == nil || act.RawJSON != original {
		t.Error("foreign Update must not modify the stored note")
	}
}

func TestFetchRemoteActor_IDOnForeignHost_Rejected(t *testing.T) {
	mockDB := NewMockDatabase()
	mockHTTP := NewMockHTTPClient()

	victim := "https://victim.example/users/bob"
	victimAcc := &domain.RemoteAccount{
		Id:            uuid.New(),
		Username:      "bob",
		Domain:        "victim.example",
		ActorURI:      victim,
		InboxURI:      victim + "/inbox",
		PublicKeyPem:  "ORIGINAL-KEY",
		LastFetchedAt: time.Now(),
	}
	mockDB.AddRemoteAccount(victimAcc)

	// Attacker serves a document at its own URL claiming the victim's id
	attackerURL := "https://evil.example/users/mallory"
	doc := ActorResponse{ID: victim, Type: "Person", PreferredUsername: "bob", Inbox: "https://evil.example/inbox"}
	doc.PublicKey.ID = victim + "#main-key"
	doc.PublicKey.Owner = victim
	doc.PublicKey.PublicKeyPem = "ATTACKER-KEY"
	if err := mockHTTP.SetJSONResponse(attackerURL, 200, doc); err != nil {
		t.Fatal(err)
	}

	if _, err := FetchRemoteActorWithDeps(attackerURL, mockHTTP, mockDB); err == nil {
		t.Fatal("expected error for actor id on a different host")
	}
	_, acc := mockDB.ReadRemoteAccountByURI(victim)
	if acc == nil || acc.PublicKeyPem != "ORIGINAL-KEY" || acc.InboxURI != victim+"/inbox" {
		t.Error("victim's cached actor must not be overwritten")
	}
}

func TestFetchRemoteActor_KeyOwnerMismatch_Rejected(t *testing.T) {
	mockDB := NewMockDatabase()
	mockHTTP := NewMockHTTPClient()

	actorURI := "https://remote.example/users/bob"
	doc := ActorResponse{ID: actorURI, Type: "Person", PreferredUsername: "bob", Inbox: actorURI + "/inbox"}
	doc.PublicKey.ID = actorURI + "#main-key"
	doc.PublicKey.Owner = "https://remote.example/users/eve"
	doc.PublicKey.PublicKeyPem = "KEY"
	if err := mockHTTP.SetJSONResponse(actorURI, 200, doc); err != nil {
		t.Fatal(err)
	}

	if _, err := FetchRemoteActorWithDeps(actorURI, mockHTTP, mockDB); err == nil {
		t.Fatal("expected error for publicKey.owner mismatch")
	}
}

func TestCheckObjectOrigin(t *testing.T) {
	actor := "https://remote.example/users/bob"
	tests := []struct {
		name    string
		obj     map[string]any
		wantErr bool
	}{
		{"same host, attributed", map[string]any{"id": actor + "/statuses/1", "attributedTo": actor}, false},
		{"same host, no attributedTo", map[string]any{"id": actor + "/statuses/1"}, false},
		{"attributedTo array", map[string]any{"id": actor + "/statuses/1", "attributedTo": []any{actor}}, false},
		{"attributedTo object", map[string]any{"id": actor + "/statuses/1", "attributedTo": map[string]any{"id": actor}}, false},
		{"profile update", map[string]any{"id": actor, "type": "Person"}, false},
		{"foreign host", map[string]any{"id": "https://other.example/notes/1", "attributedTo": actor}, true},
		{"other author", map[string]any{"id": actor + "/statuses/1", "attributedTo": "https://remote.example/users/eve"}, true},
		{"missing id", map[string]any{"attributedTo": actor}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkObjectOrigin(actor, tt.obj)
			if (err != nil) != tt.wantErr {
				t.Errorf("checkObjectOrigin() err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestSameHost(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"https://a.example/x", "https://a.example/y", true},
		{"https://A.example/x", "https://a.example/y", true},
		{"https://a.example/x", "https://b.example/x", false},
		{"https://a.example:8443/x", "https://a.example/x", false},
		{"", "https://a.example/x", false},
		{"javascript:alert(1)", "javascript:alert(2)", false},
		{"/relative", "/relative", false},
	}
	for _, tt := range tests {
		if got := sameHost(tt.a, tt.b); got != tt.want {
			t.Errorf("sameHost(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestInboxDeleteActor_RemovesActivities(t *testing.T) {
	env := newInboxTestEnv(t)
	bob := "https://remote.example/users/bob"
	kp := env.addRemoteActor(bob)
	other := "https://remote.example/users/carol"

	env.db.AddActivity(&domain.Activity{Id: uuid.New(), ActivityURI: bob + "/statuses/1/activity", ActivityType: "Create", ActorURI: bob, ObjectURI: bob + "/statuses/1"})
	env.db.AddActivity(&domain.Activity{Id: uuid.New(), ActivityURI: bob + "/statuses/2/activity", ActivityType: "Create", ActorURI: bob, ObjectURI: bob + "/statuses/2"})
	env.db.AddActivity(&domain.Activity{Id: uuid.New(), ActivityURI: other + "/statuses/1/activity", ActivityType: "Create", ActorURI: other, ObjectURI: other + "/statuses/1"})

	body := `{"id":"` + bob + `#delete","type":"Delete","actor":"` + bob + `","object":"` + bob + `"}`
	rec := env.post(body, kp, bob+"#main-key")
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("expected Delete(Actor) to be accepted, got %d (%s)", rec.Code, rec.Body.String())
	}

	for _, a := range env.db.Activities {
		if a.ActorURI == bob && a.ActivityType == "Create" {
			t.Errorf("activity %s of deleted actor still stored", a.ActivityURI)
		}
	}
	if _, a := env.db.ReadActivityByObjectURI(other + "/statuses/1"); a == nil {
		t.Error("other actor's activity must remain")
	}
	if _, acc := env.db.ReadRemoteAccountByActorURI(bob); acc != nil {
		t.Error("remote account should be removed")
	}
}
