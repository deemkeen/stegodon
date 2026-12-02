package web

import (
	"strings"
	"testing"

	"github.com/deemkeen/stegodon/util"
)

func TestRenderMessageHTML_RemoteReplyNoXSS(t *testing.T) {
	// Remote reply content as delivered by Mastodon (user-typed markup is entity-encoded)
	remote := `<p>&lt;script&gt;alert(1)&lt;/script&gt; &lt;img src=x onerror=alert(2)&gt; #tag https://example.com</p>`
	out := string(renderMessageHTML(util.StripHTMLTags(remote), "local.example.com"))

	if strings.Contains(out, "<script") || strings.Contains(out, "<img") {
		t.Fatalf("rendered HTML contains live markup: %s", out)
	}
	if !strings.Contains(out, `<a href="/tags/tag"`) {
		t.Errorf("hashtag should still be linked: %s", out)
	}
	if !strings.Contains(out, `<a href="https://example.com"`) {
		t.Errorf("URL should still be linked: %s", out)
	}
}

func TestRenderMessageHTML_LocalEscapedNote(t *testing.T) {
	// Local TUI notes are stored escaped; legacy CLI notes were stored raw.
	for _, msg := range []string{"&lt;b&gt;bold&lt;/b&gt; &amp; more", "<b>bold</b> & more"} {
		out := string(renderMessageHTML(msg, "local.example.com"))
		if out != "&lt;b&gt;bold&lt;/b&gt; &amp; more" {
			t.Errorf("renderMessageHTML(%q) = %q", msg, out)
		}
	}
}

func TestRenderMessageHTML_JavascriptLinkDropped(t *testing.T) {
	out := string(renderMessageHTML("[click](javascript:alert(1))", "local.example.com"))
	if strings.Contains(out, "javascript:") && strings.Contains(out, "href") {
		t.Errorf("javascript: link must not be rendered: %s", out)
	}
}
