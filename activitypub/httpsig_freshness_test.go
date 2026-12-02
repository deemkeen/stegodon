package activitypub

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func digestOf(body string) string {
	sum := sha256.Sum256([]byte(body))
	return "SHA-256=" + base64.StdEncoding.EncodeToString(sum[:])
}

// signedTestRequest builds a POST signed over the default header set with the given Date.
func signedTestRequest(t *testing.T, kp *TestKeyPair, body string, date time.Time) *http.Request {
	t.Helper()
	req := httptest.NewRequest("POST", "https://local.example.com/users/alice/inbox", bytes.NewReader([]byte(body)))
	req.Header.Set("Date", date.UTC().Format(http.TimeFormat))
	req.Header.Set("Host", "local.example.com")
	req.Header.Set("Digest", digestOf(body))
	if err := SignRequest(req, kp.PrivateKey, "https://remote.example/users/bob#main-key"); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestVerifyRequestFreshnessAndBody(t *testing.T) {
	kp, err := GenerateTestKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	body := `{"type":"Like"}`

	t.Run("valid", func(t *testing.T) {
		req := signedTestRequest(t, kp, body, now)
		if err := VerifyRequestFreshnessAndBody(req, []byte(body), now); err != nil {
			t.Fatalf("expected valid request, got %v", err)
		}
	})

	t.Run("body swapped", func(t *testing.T) {
		req := signedTestRequest(t, kp, body, now)
		if err := VerifyRequestFreshnessAndBody(req, []byte(`{"type":"Delete"}`), now); err == nil {
			t.Fatal("expected digest mismatch")
		}
	})

	t.Run("too old", func(t *testing.T) {
		req := signedTestRequest(t, kp, body, now.Add(-13*time.Hour))
		if err := VerifyRequestFreshnessAndBody(req, []byte(body), now); err == nil {
			t.Fatal("expected old signature to be rejected")
		}
	})

	t.Run("in the future", func(t *testing.T) {
		req := signedTestRequest(t, kp, body, now.Add(2*time.Hour))
		if err := VerifyRequestFreshnessAndBody(req, []byte(body), now); err == nil {
			t.Fatal("expected future signature to be rejected")
		}
	})

	t.Run("small clock skew accepted", func(t *testing.T) {
		req := signedTestRequest(t, kp, body, now.Add(5*time.Minute))
		if err := VerifyRequestFreshnessAndBody(req, []byte(body), now); err != nil {
			t.Fatalf("expected small skew to pass, got %v", err)
		}
	})

	t.Run("digest not signed", func(t *testing.T) {
		req := signedTestRequest(t, kp, body, now)
		sig := req.Header.Get("Signature")
		req.Header.Set("Signature", strings.Replace(sig, `headers="(request-target) host date digest"`, `headers="(request-target) host date"`, 1))
		if err := VerifyRequestFreshnessAndBody(req, []byte(body), now); err == nil {
			t.Fatal("expected missing digest coverage to be rejected")
		}
	})

	t.Run("missing digest header", func(t *testing.T) {
		req := signedTestRequest(t, kp, body, now)
		req.Header.Del("Digest")
		if err := VerifyRequestFreshnessAndBody(req, []byte(body), now); err == nil {
			t.Fatal("expected missing Digest header to be rejected")
		}
	})
}

func TestSignedHeadersDefault(t *testing.T) {
	covered := signedHeaders(`keyId="k",algorithm="rsa-sha256",signature="x"`)
	if !covered["date"] || len(covered) != 1 {
		t.Fatalf("default signed headers should be just date, got %v", covered)
	}
}

func TestVerifyDigestHeader_MultipleAlgorithms(t *testing.T) {
	body := []byte("hello")
	header := "MD5=XUFAKrxLKna5cZ2REBfFkg==, " + digestOf("hello")
	if err := verifyDigestHeader(header, body); err != nil {
		t.Fatalf("expected SHA-256 entry to be found: %v", err)
	}
	if err := verifyDigestHeader("MD5=XUFAKrxLKna5cZ2REBfFkg==", body); err == nil {
		t.Fatal("expected error without SHA-256 entry")
	}
}

// End to end through the inbox: a captured, validly signed request cannot be
// reused with a different body.
func TestInbox_SwappedBody_Rejected(t *testing.T) {
	env := newInboxTestEnv(t)
	bob := "https://remote.example/users/bob"
	kp := env.addRemoteActor(bob)

	original := `{"id":"https://remote.example/likes/1","type":"Like","actor":"` + bob + `","object":"https://local.example.com/notes/x"}`
	req := httptest.NewRequest("POST", "https://local.example.com/users/alice/inbox", bytes.NewReader([]byte(original)))
	req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	req.Header.Set("Host", "local.example.com")
	req.Header.Set("Digest", digestOf(original))
	if err := SignRequest(req, kp.PrivateKey, bob+"#main-key"); err != nil {
		t.Fatal(err)
	}

	forged := createActivityJSON(bob+"/statuses/9/activity", bob, bob+"/statuses/9", bob)
	req.Body = httptest.NewRequest("POST", "/", strings.NewReader(forged)).Body

	rec := httptest.NewRecorder()
	HandleInboxWithDeps(rec, req, "alice", env.conf, env.deps)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for swapped body, got %d (%s)", rec.Code, rec.Body.String())
	}
	if len(env.db.Activities) != 0 {
		t.Errorf("expected nothing stored, got %d activities", len(env.db.Activities))
	}
}

func TestInbox_ReplayedOldRequest_Rejected(t *testing.T) {
	env := newInboxTestEnv(t)
	bob := "https://remote.example/users/bob"
	kp := env.addRemoteActor(bob)

	body := createActivityJSON(bob+"/statuses/1/activity", bob, bob+"/statuses/1", bob)
	req := signedTestRequestWithKey(t, kp, body, time.Now().Add(-24*time.Hour), bob+"#main-key")

	rec := httptest.NewRecorder()
	HandleInboxWithDeps(rec, req, "alice", env.conf, env.deps)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for day-old signature, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func signedTestRequestWithKey(t *testing.T, kp *TestKeyPair, body string, date time.Time, keyId string) *http.Request {
	t.Helper()
	req := httptest.NewRequest("POST", "https://local.example.com/users/alice/inbox", bytes.NewReader([]byte(body)))
	req.Header.Set("Date", date.UTC().Format(http.TimeFormat))
	req.Header.Set("Host", "local.example.com")
	req.Header.Set("Digest", digestOf(body))
	if err := SignRequest(req, kp.PrivateKey, keyId); err != nil {
		t.Fatal(err)
	}
	return req
}
