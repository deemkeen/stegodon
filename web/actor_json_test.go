package web

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/deemkeen/stegodon/domain"
)

func TestBuildActorJSON_EscapesUserInput(t *testing.T) {
	acc := &domain.Account{
		Username:     "alice",
		DisplayName:  `Alice", "type": "Service`,
		Summary:      `bio \", "publicKey": {"publicKeyPem": "evil"}, "x": "<script>`,
		WebPublicKey: "-----BEGIN PUBLIC KEY-----\nABC\n-----END PUBLIC KEY-----\n",
	}
	doc, err := buildActorJSON(acc, "example.com")
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatalf("actor document is not valid JSON: %v\n%s", err, doc)
	}
	if parsed["type"] != "Person" {
		t.Errorf("type overridden: %v", parsed["type"])
	}
	if parsed["name"] != acc.DisplayName {
		t.Errorf("name = %q", parsed["name"])
	}
	if _, injected := parsed["x"]; injected {
		t.Error("summary injected a top-level field")
	}
	pk := parsed["publicKey"].(map[string]any)
	if pk["publicKeyPem"] != acc.WebPublicKey {
		t.Errorf("public key changed: %q", pk["publicKeyPem"])
	}
	if pk["owner"] != "https://example.com/users/alice" || pk["id"] != "https://example.com/users/alice#main-key" {
		t.Errorf("unexpected key ids: %v", pk)
	}
	if s := parsed["summary"].(string); s == acc.Summary || strings.Contains(s, "<script>") {
		t.Errorf("summary must be HTML-escaped, got %q", s)
	}
}

func TestBuildActorJSON_Defaults(t *testing.T) {
	doc, err := buildActorJSON(&domain.Account{Username: "bob"}, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["name"] != "bob" {
		t.Errorf("display name should default to username, got %v", parsed["name"])
	}
	icon := parsed["icon"].(map[string]any)
	if icon["url"] != "https://example.com/static/stegologo.png" {
		t.Errorf("unexpected default icon %v", icon["url"])
	}
	if parsed["endpoints"].(map[string]any)["sharedInbox"] != "https://example.com/inbox" {
		t.Errorf("unexpected shared inbox")
	}
}
