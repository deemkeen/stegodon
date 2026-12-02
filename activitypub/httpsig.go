package activitypub

import (
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"code.superseriousbusiness.org/httpsig"
)

// Accepted age of a signed request, same window as Mastodon: signatures older
// than 12 hours or more than 1 hour in the future are rejected (replay protection).
const (
	signatureMaxAge     = 12 * time.Hour
	signatureClockSkew  = 1 * time.Hour
	signatureHeaderName = "Signature"
)

// SignRequest signs an outgoing HTTP request with the given private key
// keyId format: "https://example.com/users/alice#main-key"
func SignRequest(req *http.Request, privateKey *rsa.PrivateKey, keyId string) error {
	// Create signer with required headers
	signer, _, err := httpsig.NewSigner(
		[]httpsig.Algorithm{httpsig.RSA_SHA256},
		httpsig.DigestSha256,
		[]string{"(request-target)", "host", "date", "digest"},
		httpsig.Signature,
		0,
	)
	if err != nil {
		return fmt.Errorf("failed to create signer: %w", err)
	}

	// Sign the request
	return signer.SignRequest(privateKey, keyId, req, nil)
}

// VerifyRequest verifies the HTTP signature on an incoming request
// Returns the actor URI if valid, error otherwise
func VerifyRequest(req *http.Request, publicKeyPem string) (string, error) {
	// Create verifier from request
	verifier, err := httpsig.NewVerifier(req)
	if err != nil {
		return "", fmt.Errorf("failed to create verifier: %w", err)
	}

	// Parse public key from PEM - support both PKIX (PKCS#8) and PKCS#1 formats
	block, _ := pem.Decode([]byte(publicKeyPem))
	if block == nil {
		return "", fmt.Errorf("failed to parse PEM block")
	}

	var rsaPubKey *rsa.PublicKey

	// Try PKIX format first (standard format, used by new keys)
	pubKey, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		// Try PKCS#1 format (old stegodon instances)
		pkcs1Key, pkcs1Err := x509.ParsePKCS1PublicKey(block.Bytes)
		if pkcs1Err != nil {
			return "", fmt.Errorf("failed to parse public key (tried PKIX and PKCS#1): PKIX error: %v, PKCS#1 error: %v", err, pkcs1Err)
		}
		rsaPubKey = pkcs1Key
	} else {
		// PKIX succeeded, cast to RSA
		var ok bool
		rsaPubKey, ok = pubKey.(*rsa.PublicKey)
		if !ok {
			return "", fmt.Errorf("not an RSA public key")
		}
	}

	// Verify the signature
	err = verifier.Verify(rsaPubKey, httpsig.RSA_SHA256)
	if err != nil {
		return "", fmt.Errorf("signature verification failed: %w", err)
	}

	// Extract keyId from signature header
	keyId := verifier.KeyId()

	// Extract actor URI from keyId
	// keyId is usually "https://example.com/users/alice#main-key"
	// We want "https://example.com/users/alice"
	actorURI, _, _ := strings.Cut(keyId, "#")

	return actorURI, nil
}

// ParsePrivateKey converts PEM string to *rsa.PrivateKey
// Supports both PKCS#1 (old format) and PKCS#8 (new format) for backwards compatibility
func ParsePrivateKey(pemString string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemString))
	if block == nil {
		return nil, fmt.Errorf("failed to parse PEM block")
	}

	// Try PKCS#8 first (new standard format)
	if block.Type == "PRIVATE KEY" {
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("failed to parse PKCS#8 private key: %w", err)
		}
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("parsed key is not an RSA private key")
		}
		return rsaKey, nil
	}

	// Fallback to PKCS#1 (old format) for backwards compatibility
	if block.Type == "RSA PRIVATE KEY" {
		privateKey, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("failed to parse PKCS#1 private key: %w", err)
		}
		return privateKey, nil
	}

	return nil, fmt.Errorf("unsupported private key type: %s", block.Type)
}

// ParsePublicKey converts PEM string to *rsa.PublicKey
// Supports both PKIX (PKCS#8) and PKCS#1 formats for backwards compatibility
func ParsePublicKey(pemString string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(pemString))
	if block == nil {
		return nil, fmt.Errorf("failed to parse PEM block")
	}

	// Try PKIX format first (standard format)
	pubKey, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		// Try PKCS#1 format (old stegodon instances)
		pkcs1Key, pkcs1Err := x509.ParsePKCS1PublicKey(block.Bytes)
		if pkcs1Err != nil {
			return nil, fmt.Errorf("failed to parse public key (tried PKIX and PKCS#1): PKIX error: %v, PKCS#1 error: %v", err, pkcs1Err)
		}
		return pkcs1Key, nil
	}

	rsaPubKey, ok := pubKey.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("not an RSA public key")
	}

	return rsaPubKey, nil
}

// signatureParams parses the key="value" pairs of a Signature header.
func signatureParams(signature string) map[string]string {
	params := make(map[string]string)
	for part := range strings.SplitSeq(signature, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		params[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"")
	}
	return params
}

// signedHeaders returns the lower-cased header names covered by the signature.
// Per the draft-cavage spec the default is just "date" when the parameter is missing.
func signedHeaders(signature string) map[string]bool {
	list := signatureParams(signature)["headers"]
	if list == "" {
		list = "date"
	}
	covered := make(map[string]bool)
	for h := range strings.FieldsSeq(strings.ToLower(list)) {
		covered[h] = true
	}
	return covered
}

// VerifyRequestFreshnessAndBody checks what the signature itself does not:
//   - the signature covers (request-target) and host, so it cannot be replayed
//     against another endpoint or server,
//   - it covers date (or (created)) and that time is recent (replay protection),
//   - for requests with a body, it covers digest and the Digest header matches the
//     SHA-256 of the body, so the signed request cannot carry a different activity.
//
// Call it after VerifyRequest succeeded; now is passed in for testability.
func VerifyRequestFreshnessAndBody(req *http.Request, body []byte, now time.Time) error {
	signature := req.Header.Get(signatureHeaderName)
	if signature == "" {
		return errors.New("missing Signature header")
	}
	covered := signedHeaders(signature)

	for _, h := range []string{"(request-target)", "host"} {
		if !covered[h] {
			return fmt.Errorf("signature does not cover %s", h)
		}
	}

	// Freshness
	var signedAt time.Time
	switch {
	case covered["date"]:
		t, err := http.ParseTime(req.Header.Get("Date"))
		if err != nil {
			return fmt.Errorf("invalid Date header: %w", err)
		}
		signedAt = t
	case covered["(created)"]:
		created, err := strconv.ParseInt(signatureParams(signature)["created"], 10, 64)
		if err != nil {
			return fmt.Errorf("invalid created parameter: %w", err)
		}
		signedAt = time.Unix(created, 0)
	default:
		return errors.New("signature covers neither date nor (created)")
	}
	if age := now.Sub(signedAt); age > signatureMaxAge {
		return fmt.Errorf("signature too old (%s)", age.Round(time.Second))
	} else if -age > signatureClockSkew {
		return fmt.Errorf("signature date is %s in the future", (-age).Round(time.Second))
	}

	// Body integrity
	if len(body) > 0 || req.Header.Get("Digest") != "" {
		if !covered["digest"] {
			return errors.New("signature does not cover digest")
		}
		if err := verifyDigestHeader(req.Header.Get("Digest"), body); err != nil {
			return err
		}
	}
	return nil
}

// verifyDigestHeader checks a Digest header (RFC 3230) against body. The header may
// list several algorithms; a SHA-256 entry is required and must match.
func verifyDigestHeader(header string, body []byte) error {
	if header == "" {
		return errors.New("missing Digest header")
	}
	sum := sha256.Sum256(body)
	for entry := range strings.SplitSeq(header, ",") {
		algo, value, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok || !strings.EqualFold(algo, "SHA-256") {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return fmt.Errorf("malformed SHA-256 digest: %w", err)
		}
		if subtle.ConstantTimeCompare(got, sum[:]) != 1 {
			return errors.New("digest does not match request body")
		}
		return nil
	}
	return errors.New("no SHA-256 digest in Digest header")
}
