package util

import (
	"strings"
	"testing"
)

func TestSafeText(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"plain", "hello", "hello"},
		{"raw tag", "<b>x</b>", "&lt;b&gt;x&lt;/b&gt;"},
		{"already escaped", "&lt;b&gt;x&lt;/b&gt;", "&lt;b&gt;x&lt;/b&gt;"},
		{"ampersand", "a & b", "a &amp; b"},
		{"escaped ampersand", "a &amp; b", "a &amp; b"},
		{"quote", `say "hi" it's`, "say &#34;hi&#34; it&#39;s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SafeText(tt.in)
			if got != tt.want {
				t.Errorf("SafeText(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if again := SafeText(got); again != got {
				t.Errorf("SafeText not idempotent: %q -> %q", got, again)
			}
		})
	}
}

// Remote Mastodon content arrives with user-typed markup entity-encoded.
// StripHTMLTags decodes the entities, so the result must pass through SafeText
// before being treated as HTML.
func TestRemoteContentPipelineNoXSS(t *testing.T) {
	remote := `<p>&lt;img src=x onerror=alert(1)&gt; &lt;script&gt;alert(2)&lt;/script&gt;</p>`
	out := LinkifyRawURLsHTML(MarkdownLinksToHTML(SafeText(StripHTMLTags(remote))))
	if strings.Contains(out, "<img") || strings.Contains(out, "<script") {
		t.Errorf("pipeline produced live HTML: %s", out)
	}
}

func TestMarkdownLinksToHTML_SchemeAllowlist(t *testing.T) {
	tests := []struct {
		in       string
		wantLink bool
	}{
		{"[x](https://example.com)", true},
		{"[x](HTTP://example.com)", true},
		{"[x](javascript:alert(1))", false},
		{"[x](JavaScript:alert(1))", false},
		{"[x](data:text/html,hi)", false},
		{"[x](//evil.example)", false},
	}
	for _, tt := range tests {
		out := MarkdownLinksToHTML(tt.in)
		hasLink := strings.Contains(out, "<a ")
		if hasLink != tt.wantLink {
			t.Errorf("MarkdownLinksToHTML(%q) = %q, wantLink=%v", tt.in, out, tt.wantLink)
		}
	}
}

func TestLinksNotDoubleEscaped(t *testing.T) {
	// Local notes are stored escaped, so & in URLs arrives as &amp;
	escaped := SafeText("see [docs](https://example.com/?a=1&b=2) and https://example.com/?c=3&d=4")
	out := LinkifyRawURLsHTML(MarkdownLinksToHTML(escaped))
	if strings.Contains(out, "&amp;amp;") {
		t.Errorf("double-escaped output: %s", out)
	}
	if !strings.Contains(out, `href="https://example.com/?a=1&amp;b=2"`) {
		t.Errorf("markdown link href wrong: %s", out)
	}
	if !strings.Contains(out, `href="https://example.com/?c=3&amp;d=4"`) {
		t.Errorf("raw link href wrong: %s", out)
	}
}
