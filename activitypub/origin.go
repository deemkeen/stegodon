package activitypub

import (
	"fmt"
	"net/url"
	"strings"
)

// hostOf returns the lower-cased host (including port, if any) of an absolute
// http(s) URI, or "" if the URI is empty, relative or not http(s).
func hostOf(uri string) string {
	if uri == "" {
		return ""
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

// sameHost reports whether two absolute http(s) URIs share the same host.
// Returns false if either URI is empty or unparseable.
func sameHost(a, b string) bool {
	ha := hostOf(a)
	return ha != "" && ha == hostOf(b)
}

// firstAttributedTo extracts the attributedTo value from an object.
// attributedTo may be a string, an object with an id, or an array of either.
// Returns "" if absent.
func firstAttributedTo(v any) string {
	switch at := v.(type) {
	case string:
		return at
	case map[string]any:
		if id, ok := at["id"].(string); ok {
			return id
		}
	case []any:
		for _, item := range at {
			if s := firstAttributedTo(item); s != "" {
				return s
			}
		}
	}
	return ""
}

// checkObjectOrigin verifies that an embedded object in a Create/Update activity
// plausibly originates from the (already authenticated) activity actor:
//   - the object id must be on the same host as the actor
//   - if attributedTo is present, it must equal the actor
//
// Actor objects (Person, Service, ...) updated by themselves are allowed when obj.id == actor.
func checkObjectOrigin(actorURI string, obj map[string]any) error {
	objID, _ := obj["id"].(string)
	if objID == "" {
		return fmt.Errorf("embedded object has no id")
	}

	if objID == actorURI {
		// Actor updating its own profile
		return nil
	}

	if !sameHost(objID, actorURI) {
		return fmt.Errorf("object %s is not on the same host as actor %s", objID, actorURI)
	}

	if attributedTo := firstAttributedTo(obj["attributedTo"]); attributedTo != "" && attributedTo != actorURI {
		return fmt.Errorf("object %s is attributed to %s, not to actor %s", objID, attributedTo, actorURI)
	}

	return nil
}

// relayForwardableTypes are the activity types a subscribed relay may deliver
// on behalf of another actor (signer differs from activity actor).
var relayForwardableTypes = map[string]bool{
	"Create":   true,
	"Announce": true,
	"Update":   true,
	"Delete":   true,
}
