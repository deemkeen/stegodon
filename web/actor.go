package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/deemkeen/stegodon/db"
	"github.com/deemkeen/stegodon/domain"
	"github.com/deemkeen/stegodon/util"
	"github.com/google/uuid"
)

type action uint

const (
	id action = iota
	inbox
	outbox
	followers
	following
	sharedInbox
)

func GetActor(actor string, conf *util.AppConfig) (error, string) {
	err, acc := db.GetDB().ReadAccByUsername(actor)
	if err != nil {
		return err, "{}"
	}
	doc, err := buildActorJSON(acc, conf.Conf.SslDomain)
	if err != nil {
		return err, "{}"
	}
	return nil, doc
}

type actorImage struct {
	Type      string `json:"type"`
	MediaType string `json:"mediaType"`
	URL       string `json:"url"`
}

type actorEndpoints struct {
	SharedInbox string `json:"sharedInbox"`
}

type actorPublicKey struct {
	ID           string `json:"id"`
	Owner        string `json:"owner"`
	PublicKeyPem string `json:"publicKeyPem"`
}

type actorDocument struct {
	Context                   []string       `json:"@context"`
	ID                        string         `json:"id"`
	Type                      string         `json:"type"`
	PreferredUsername         string         `json:"preferredUsername"`
	Name                      string         `json:"name"`
	Summary                   string         `json:"summary"`
	Inbox                     string         `json:"inbox"`
	Outbox                    string         `json:"outbox"`
	Followers                 string         `json:"followers"`
	Following                 string         `json:"following"`
	URL                       string         `json:"url"`
	ManuallyApprovesFollowers bool           `json:"manuallyApprovesFollowers"`
	Discoverable              bool           `json:"discoverable"`
	Icon                      actorImage     `json:"icon"`
	Endpoints                 actorEndpoints `json:"endpoints"`
	PublicKey                 actorPublicKey `json:"publicKey"`
}

// buildActorJSON renders the ActivityPub Person document for a local account.
// It is marshalled with encoding/json: display name and bio are user input and
// must not be able to break out of their JSON strings and add fields.
func buildActorJSON(acc *domain.Account, sslDomain string) (string, error) {
	username := acc.Username

	// Use DisplayName if available, otherwise use username
	displayName := acc.DisplayName
	if displayName == "" {
		displayName = username
	}

	// Use custom avatar if set, otherwise fall back to default logo
	avatarURL := fmt.Sprintf("https://%s/static/stegologo.png", sslDomain)
	if acc.AvatarURL != "" {
		// AvatarURL is a relative path like /avatars/uuid.png
		avatarURL = fmt.Sprintf("https://%s%s", sslDomain, acc.AvatarURL)
	}

	actorID := getIRI(sslDomain, username, id)
	doc := actorDocument{
		Context:           []string{"https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"},
		ID:                actorID,
		Type:              "Person",
		PreferredUsername: username,
		Name:              displayName,
		// summary is HTML in ActivityPub; the bio is plain text
		Summary:      util.SafeText(acc.Summary),
		Inbox:        getIRI(sslDomain, username, inbox),
		Outbox:       getIRI(sslDomain, username, outbox),
		Followers:    getIRI(sslDomain, username, followers),
		Following:    getIRI(sslDomain, username, following),
		URL:          fmt.Sprintf("https://%s/u/%s", sslDomain, username),
		Discoverable: true,
		Icon:         actorImage{Type: "Image", MediaType: "image/png", URL: avatarURL},
		Endpoints:    actorEndpoints{SharedInbox: getIRI(sslDomain, username, sharedInbox)},
		PublicKey: actorPublicKey{
			ID:           actorID + "#main-key",
			Owner:        actorID,
			PublicKeyPem: acc.WebPublicKey,
		},
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func getIRI(domain string, username string, action action) string {

	prefix := fmt.Sprintf("https://%s/users/%s", domain, username)
	switch action {
	case inbox:
		return fmt.Sprintf("%s/inbox", prefix)
	case outbox:
		return fmt.Sprintf("%s/outbox", prefix)
	case followers:
		return fmt.Sprintf("%s/followers", prefix)
	case following:
		return fmt.Sprintf("%s/following", prefix)
	case id:
		return prefix
	case sharedInbox:
		return fmt.Sprintf("https://%s/inbox", domain)
	default:
		return ""
	}
}

// GetNoteObject returns a Note object as ActivityPub JSON
func GetNoteObject(noteId uuid.UUID, conf *util.AppConfig) (error, string) {
	database := db.GetDB()
	err, note := database.ReadNoteId(noteId)
	if err != nil {
		return err, "{}"
	}

	// Get the account to build actor URI
	err, account := database.ReadAccByUsername(note.CreatedBy)
	if err != nil {
		return err, "{}"
	}

	actorURI := fmt.Sprintf("https://%s/users/%s", conf.Conf.SslDomain, account.Username)
	noteURI := fmt.Sprintf("https://%s/notes/%s", conf.Conf.SslDomain, note.Id.String())
	baseURL := fmt.Sprintf("https://%s", conf.Conf.SslDomain)

	// Convert Markdown links and raw URLs to HTML for ActivityPub content
	contentHTML := util.MarkdownLinksToHTML(util.SafeText(note.Message))
	contentHTML = util.LinkifyRawURLsHTML(contentHTML)

	// Build cc list - start with followers
	ccList := []string{
		fmt.Sprintf("https://%s/users/%s/followers", conf.Conf.SslDomain, account.Username),
	}

	// Extract hashtags and build tag array
	hashtags := util.ParseHashtags(note.Message)
	tags := make([]map[string]any, 0)

	for _, tag := range hashtags {
		tags = append(tags, map[string]any{
			"type": "Hashtag",
			"href": fmt.Sprintf("%s/tags/%s", baseURL, tag),
			"name": "#" + tag,
		})
	}

	// Convert hashtags to ActivityPub HTML
	contentHTML = util.HashtagsToActivityPubHTML(contentHTML, baseURL)

	// Extract mentions and try to resolve from stored data or WebFinger
	mentions := util.ParseMentions(note.Message)
	mentionURIs := make(map[string]string)

	// First try to get stored mentions from database
	err, storedMentions := database.ReadMentionsByNoteId(noteId)
	if err == nil && len(storedMentions) > 0 {
		for _, stored := range storedMentions {
			mentionKey := fmt.Sprintf("@%s@%s", stored.MentionedUsername, stored.MentionedDomain)
			mentionURIs[mentionKey] = stored.MentionedActorURI
			ccList = append(ccList, stored.MentionedActorURI)
			tags = append(tags, map[string]any{
				"type": "Mention",
				"href": stored.MentionedActorURI,
				"name": mentionKey,
			})
		}
	} else {
		// Fall back to WebFinger resolution for mentions not in database
		for _, mention := range mentions {
			// Skip local mentions
			if strings.EqualFold(mention.Domain, conf.Conf.SslDomain) {
				continue
			}

			// Try to resolve via WebFinger
			resolvedURI, err := ResolveWebFinger(mention.Username, mention.Domain)
			if err != nil {
				continue
			}

			mentionKey := fmt.Sprintf("@%s@%s", mention.Username, mention.Domain)
			mentionURIs[mentionKey] = resolvedURI
			ccList = append(ccList, resolvedURI)
			tags = append(tags, map[string]any{
				"type": "Mention",
				"href": resolvedURI,
				"name": mentionKey,
			})
		}
	}

	// Convert mentions to ActivityPub HTML
	if len(mentionURIs) > 0 {
		contentHTML = util.MentionsToActivityPubHTML(contentHTML, mentionURIs)
	}

	// Build the Note object
	noteObj := map[string]any{
		"@context":     "https://www.w3.org/ns/activitystreams",
		"id":           noteURI,
		"type":         "Note",
		"attributedTo": actorURI,
		"content":      contentHTML,
		"mediaType":    "text/html",
		"published":    note.CreatedAt.Format(time.RFC3339),
		"url":          fmt.Sprintf("%s/u/%s/%s", baseURL, account.Username, note.Id.String()),
		"to": []string{
			"https://www.w3.org/ns/activitystreams#Public",
		},
		"cc": ccList,
	}

	// Add tag array if we have hashtags or mentions
	if len(tags) > 0 {
		noteObj["tag"] = tags
	}

	// Add updated field if note was edited
	if note.EditedAt != nil {
		noteObj["updated"] = note.EditedAt.Format(time.RFC3339)
	}

	jsonBytes, err := json.Marshal(noteObj)
	if err != nil {
		return err, "{}"
	}

	return nil, string(jsonBytes)
}

// GetFollowersCollection returns an ActivityPub OrderedCollection of followers
// Always uses paging for compatibility with Mastodon and other servers
func GetFollowersCollection(actor string, conf *util.AppConfig, followerURIs []string) string {
	collectionURI := fmt.Sprintf("https://%s/users/%s/followers", conf.Conf.SslDomain, actor)

	// Always use paging (Mastodon expects this)
	collection := map[string]any{
		"@context":   "https://www.w3.org/ns/activitystreams",
		"id":         collectionURI,
		"type":       "OrderedCollection",
		"totalItems": len(followerURIs),
		"first":      fmt.Sprintf("%s?page=1", collectionURI),
	}

	jsonBytes, err := json.Marshal(collection)
	if err != nil {
		return "{}"
	}
	return string(jsonBytes)
}

// GetFollowingCollection returns an ActivityPub OrderedCollection of following
// Always uses paging for compatibility with Mastodon and other servers
func GetFollowingCollection(actor string, conf *util.AppConfig, followingURIs []string) string {
	collectionURI := fmt.Sprintf("https://%s/users/%s/following", conf.Conf.SslDomain, actor)

	// Always use paging (Mastodon expects this)
	collection := map[string]any{
		"@context":   "https://www.w3.org/ns/activitystreams",
		"id":         collectionURI,
		"type":       "OrderedCollection",
		"totalItems": len(followingURIs),
		"first":      fmt.Sprintf("%s?page=1", collectionURI),
	}

	jsonBytes, err := json.Marshal(collection)
	if err != nil {
		return "{}"
	}
	return string(jsonBytes)
}

// GetFollowersPage returns an OrderedCollectionPage for followers
func GetFollowersPage(actor string, conf *util.AppConfig, followerURIs []string, page int) string {
	collectionURI := fmt.Sprintf("https://%s/users/%s/followers", conf.Conf.SslDomain, actor)
	pageURI := fmt.Sprintf("%s?page=%d", collectionURI, page)

	collectionPage := map[string]any{
		"@context":     "https://www.w3.org/ns/activitystreams",
		"id":           pageURI,
		"type":         "OrderedCollectionPage",
		"partOf":       collectionURI,
		"orderedItems": followerURIs,
		"totalItems":   len(followerURIs),
	}

	jsonBytes, err := json.Marshal(collectionPage)
	if err != nil {
		return "{}"
	}
	return string(jsonBytes)
}

// GetFollowingPage returns an OrderedCollectionPage for following
func GetFollowingPage(actor string, conf *util.AppConfig, followingURIs []string, page int) string {
	collectionURI := fmt.Sprintf("https://%s/users/%s/following", conf.Conf.SslDomain, actor)
	pageURI := fmt.Sprintf("%s?page=%d", collectionURI, page)

	collectionPage := map[string]any{
		"@context":     "https://www.w3.org/ns/activitystreams",
		"id":           pageURI,
		"type":         "OrderedCollectionPage",
		"partOf":       collectionURI,
		"orderedItems": followingURIs,
		"totalItems":   len(followingURIs),
	}

	jsonBytes, err := json.Marshal(collectionPage)
	if err != nil {
		return "{}"
	}
	return string(jsonBytes)
}
