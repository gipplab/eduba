package kubo

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBrowserCommand(t *testing.T) {
	const url = "http://127.0.0.1:5001/eduba"
	for goos, want := range map[string][]string{
		"darwin":  {"open", url},
		"windows": {"rundll32", "url.dll,FileProtocolHandler", url},
		"linux":   {"xdg-open", url},
		"freebsd": {"xdg-open", url},
	} {
		name, args := browserCommand(goos, url)
		assert.Equal(t, want, append([]string{name}, args...), goos)
	}
}
