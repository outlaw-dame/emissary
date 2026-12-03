package handler

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRobotsTxt blocks the AI crawlers in one group by default, and leaves them out when the Domain allows them
func TestRobotsTxt(t *testing.T) {

	blocked := robotsTxt(true)

	for _, userAgent := range []string{"GPTBot", "ClaudeBot", "CCBot", "Google-Extended", "Applebot-Extended", "Bytespider"} {
		require.Contains(t, blocked, "User-agent: "+userAgent+"\n")
	}

	// The AI crawlers are one group: their User-agent lines, then one Disallow: /
	group := blocked[strings.Index(blocked, "User-agent: AI2Bot"):]
	group = group[:strings.Index(group, "\n\n")]
	require.True(t, strings.HasSuffix(group, "Disallow: /"), group)
	require.Equal(t, len(robotsAICrawlers), strings.Count(group, "User-agent: "))

	// Everyone else keeps the same rules either way
	allowed := robotsTxt(false)
	require.NotContains(t, allowed, "GPTBot")
	require.NotContains(t, allowed, "Disallow: /\n")

	for _, document := range []string{blocked, allowed} {
		require.Contains(t, document, "User-agent: *\nCrawl-delay: 1000\nDisallow: /admin/\nDisallow: /startup/\n")
	}
}
