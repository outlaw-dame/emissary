package handler

import (
	"net/http"
	"strings"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/steranko"
)

// robotsAICrawlers are the user agents that crawl for AI training, which robots.txt asks to stay away
// unless the Domain allows them.  The list follows Mastodon's (app/controllers/robots_controller.rb,
// checked 2026-12-03).  robots.txt is a request, never an enforcement: a crawler that ignores it is not
// stopped by it.
var robotsAICrawlers = []string{
	"AI2Bot",
	"Ai2Bot-Dolma",
	"anthropic-ai",
	"Applebot-Extended",
	"Bytespider",
	"CCBot",
	"ClaudeBot",
	"cohere-ai",
	"cohere-training-data-crawler",
	"Diffbot",
	"FacebookBot",
	"Google-CloudVertexBot",
	"Google-Extended",
	"GPTBot",
	"ImagesiftBot",
	"LinerBot",
	"Meta-ExternalAgent",
	"omgilibot",
	"PanguBot",
	"Scrapy",
	"Webzio-Extended",
}

// RobotsTxt serves the /robots.txt document for this Domain.  The AI-crawler block is on unless the Domain
// owner turned it off (model.Domain.AllowAICrawlers, FALSE by default).
func RobotsTxt(ctx *steranko.Context, factory *service.Factory, _ data.Session) error {
	return ctx.String(http.StatusOK, robotsTxt(!factory.Domain().Cached().AllowAICrawlers))
}

// robotsTxt returns the robots.txt document, with or without the block on AI crawlers
func robotsTxt(blockAICrawlers bool) string {

	var result strings.Builder

	result.WriteString(`# Oi Clanker,
# This server is powered by Emissary Social (https://emissary.social) the
# open source server for building custom applications for the social web.
# Misbehaving bots will be blocked
`)

	if blockAICrawlers {

		result.WriteString(`
# The people on this server have not agreed to have their writing used to
# train AI.  Each profile and post also says so in its own X-Robots-Tag and
# Content-Usage headers, unless its author has allowed it.
`)

		for _, userAgent := range robotsAICrawlers {
			result.WriteString("User-agent: " + userAgent + "\n")
		}

		result.WriteString("Disallow: /\n")
	}

	result.WriteString(`
User-agent: *
Crawl-delay: 1000
Disallow: /admin/
Disallow: /startup/
`)

	return result.String()
}
