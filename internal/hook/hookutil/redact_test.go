package hookutil

import (
	"strings"
	"testing"
)

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://hooks.example.com/services/s3cret?t=s3cret": "https://hooks.example.com",
		"https://u:s3cret@example.com:8443/x":                "https://example.com:8443",
		"telegram://s3cret@telegram?chats=1":                 "telegram://[redacted]",
		"s3cret":                                             "[redacted]",
		"http://s3cret:%zz":                                  "[redacted]",
	} {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPostRequestErrorHasNoSecrets(t *testing.T) {
	for _, u := range []string{"http://127.0.0.1:1/bots3cret/send?token=s3cret", "http://127.0.0.1:bad/s3cret"} {
		_, err := PostRequest(u, "text/plain", strings.NewReader(""))
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("error leaks the url: %v", err)
		}
	}
}

func TestScrubURLSecrets(t *testing.T) {
	got := ScrubURLSecrets(`failed: Post "https://api.telegram.org/bot12:s3cret/sendMessage": timeout`, "telegram://12:s3cret@telegram?chats=1")
	if strings.Contains(got, "s3cret") || !strings.Contains(got, "timeout") {
		t.Errorf("unexpected message %q", got)
	}
}
