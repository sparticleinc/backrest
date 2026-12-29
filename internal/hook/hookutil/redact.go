package hookutil

import (
	"errors"
	"net/url"
	"strings"
)

// Hook URLs carry credentials in the userinfo, path or query (e.g. slack and discord webhooks,
// telegram bot tokens). Hook logs and errors are shown in the UI, so they must not contain them.

const redacted = "[redacted]"

// RedactURL reduces a URL to its scheme and host.
func RedactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return redacted
	}
	// For schemes other than http(s), e.g. shoutrrr's, the host part can be a token as well.
	if u.Scheme != "http" && u.Scheme != "https" {
		return u.Scheme + "://" + redacted
	}
	return u.Scheme + "://" + u.Host
}

// StripURL removes the URL that net/http and net/url put into their errors.
func StripURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// ScrubURLSecrets removes all parts of rawURL from msg. Used for libraries which build their own
// URLs, and error messages, from the components of rawURL.
func ScrubURLSecrets(msg string, rawURL string) string {
	msg = strings.ReplaceAll(msg, rawURL, redacted)
	u, err := url.Parse(rawURL)
	if err != nil {
		return redacted // can not tell which parts of the message are sensitive
	}

	parts := []string{u.Host, u.Hostname(), u.User.Username()}
	if password, ok := u.User.Password(); ok {
		parts = append(parts, password)
	}
	parts = append(parts, strings.Split(u.Path, "/")...)
	for _, values := range u.Query() {
		parts = append(parts, values...)
	}
	for _, part := range parts {
		// Replacing very short parts would garble the message without protecting anything.
		if len(part) < 4 {
			continue
		}
		msg = strings.ReplaceAll(msg, part, redacted)
		msg = strings.ReplaceAll(msg, url.QueryEscape(part), redacted)
		msg = strings.ReplaceAll(msg, url.PathEscape(part), redacted)
	}
	return msg
}
