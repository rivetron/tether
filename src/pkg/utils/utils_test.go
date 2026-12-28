package utils

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetClientIP(t *testing.T) {
	tests := []struct {
		name       string
		headers    map[string]string
		remoteAddr string
		expected   string
	}{
		{"first forwarded address", map[string]string{"X-Forwarded-For": "203.0.113.1, 10.0.0.1"}, "10.0.0.9:1234", "203.0.113.1"},
		{"invalid forwarded address falls through", map[string]string{"X-Forwarded-For": "nope", "X-Real-IP": "203.0.113.2"}, "10.0.0.9:1234", "203.0.113.2"},
		{"X-Forwarded for= entry", map[string]string{"X-Forwarded": "proto=https, for=203.0.113.3"}, "10.0.0.9:1234", "203.0.113.3"},
		{"remote address", nil, "10.0.0.9:1234", "10.0.0.9"},
		{"remote address without port", nil, "10.0.0.9", "10.0.0.9"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tt.remoteAddr
			for key, value := range tt.headers {
				req.Header.Set(key, value)
			}

			assert.Equal(t, tt.expected, GetClientIP(req))
		})
	}
}

func TestGenerateShortCode(t *testing.T) {
	code, err := GenerateShortCode(12)
	require.NoError(t, err)
	assert.Len(t, code, 12)
	assert.True(t, IsValidShortCode(code))

	code, err = GenerateShortCode(0)
	require.NoError(t, err)
	assert.Len(t, code, 7, "non-positive lengths use the default")
}

func TestIsValidShortCode(t *testing.T) {
	assert.True(t, IsValidShortCode("abcXYZ019"))
	assert.False(t, IsValidShortCode(""))
	assert.False(t, IsValidShortCode("has-dash"))
	assert.False(t, IsValidShortCode("a b"))
}

func TestIsValidURL(t *testing.T) {
	for url, expected := range map[string]bool{
		"https://example.com/path?q=1": true,
		"http://example.com":           true,
		"":                             false,
		"example.com":                  false,
		"ftp://example.com":            false,
		"https://":                     false,
		"https://exa mple.com":         false,
	} {
		assert.Equal(t, expected, IsValidURL(url), url)
	}
}

func TestNormalizeURL(t *testing.T) {
	assert.Equal(t, "", NormalizeURL(""))
	assert.Equal(t, "https://example.com", NormalizeURL("example.com"))
	assert.Equal(t, "http://example.com/a", NormalizeURL("http://example.com/a"))
	assert.Equal(t, "https://exa mple.com", NormalizeURL("https://exa mple.com"), "unparsable URLs are returned unchanged")
}

func TestIsBlockedDomain(t *testing.T) {
	blocked := []string{"Bad.example", "*.evil.example"}

	for url, expected := range map[string]bool{
		"https://bad.example/x":            true,
		"https://BAD.example:8443/x":       true,
		"https://sub.bad.example":          true,
		"https://notbad.example":           false,
		"https://evil.example":             true,
		"https://a.b.evil.example":         true,
		"https://notevil.example":          false,
		"https://evil.example.org":         false,
		"https://good.example/bad.example": false,
		"https://exa mple.com":             true,
	} {
		assert.Equal(t, expected, IsBlockedDomain(url, blocked), url)
	}

	assert.False(t, IsBlockedDomain("https://bad.example", nil))
}

func TestSanitizeCustomCode(t *testing.T) {
	assert.Equal(t, "", SanitizeCustomCode(""))
	assert.Equal(t, "mycode", SanitizeCustomCode("  MyCode "))
}
