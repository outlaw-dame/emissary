package model

import (
	"github.com/benpate/form"
	"github.com/benpate/rosetta/schema"
)

// DomainSchema returns the rosetta schema that describes a Domain
func DomainSchema() schema.Element {
	return schema.Object{
		Properties: schema.ElementMap{
			"domainId":             schema.String{Format: "objectId"},
			"iconId":               schema.String{Format: "objectId"},
			"imageId":              schema.String{Format: "objectId"},
			"iconUrl":              schema.String{}, // virtual field
			"imageUrl":             schema.String{}, // virtual field
			"themeId":              schema.String{MaxLength: 128},
			"registrationId":       schema.String{MaxLength: 128},
			"inboxId":              schema.String{MaxLength: 128},
			"outboxId":             schema.String{MaxLength: 128},
			"label":                schema.String{MaxLength: 128},
			"description":          schema.String{MaxLength: 1024},
			"forward":              schema.String{Format: "url", Required: false},
			"data":                 schema.Object{Wildcard: schema.String{Format: "unsafe-any", MaxLength: 4096}}, // verbatim: keys and flags
			"themeData":            schema.Object{Wildcard: schema.Any{}},                                         // each theme's form validates its own keys, which include CSS and booleans
			"colorMode":            schema.String{Enum: []string{DomainColorModeAuto, DomainColorModeLight, DomainColorModeDark}},
			"mlsMode":              schema.String{Enum: []string{DomainMLSModeAll, DomainMLSModeGroups, DomainMLSModeNone}},
			"defaultAnonymous":     schema.String{MaxLength: 128},
			"defaultAuthenticated": schema.String{MaxLength: 128},
			"defaultOwner":         schema.String{MaxLength: 128},
			"mlsGroupIds":          schema.String{MaxLength: 2048},
			"syndication":          schema.Array{Items: form.LookupCodeSchema()},
			"registrationData":     schema.Object{Wildcard: schema.String{Format: "unsafe-any", MaxLength: 8192}}, // verbatim: signup settings and keys
			"startupTasks":         schema.Array{Items: schema.String{MaxLength: 32}, MaxLength: 16},
			"stateId":              schema.String{Enum: []string{DomainStateStartup, DomainStateLive}},
			"allowAiCrawlers":      schema.Boolean{},
			"blockAiCrawlers":      schema.Boolean{}, // Virtual: the inverse of allowAiCrawlers, for a toggle that reads "Block AI crawlers"
			"directRemoteMedia":    schema.Boolean{},
			"proxyRemoteMedia":     schema.Boolean{}, // Virtual: the inverse of directRemoteMedia, for a toggle that reads "Serve other servers' pictures from here"
		},
	}
}

/********************************
 * Getter/Setter Interfaces
 ********************************/

// GetBoolOK returns the named property. Implements schema.BoolGetter.
func (domain Domain) GetBoolOK(name string) (bool, bool) {

	switch name {

	case "allowAiCrawlers":
		return domain.AllowAICrawlers, true

	case "blockAiCrawlers":
		return !domain.AllowAICrawlers, true

	case "directRemoteMedia":
		return domain.DirectRemoteMedia, true

	case "proxyRemoteMedia":
		return domain.ProxyRemoteMedia(), true
	}

	return false, false
}

// GetStringOK returns the named property. Implements schema.StringGetter.
func (domain Domain) GetStringOK(name string) (string, bool) {

	switch name {

	case "domainId":
		return domain.DomainID.Hex(), true

	case "iconId":
		return domain.IconID.Hex(), true

	case "imageId":
		return domain.ImageID.Hex(), true

	case "iconUrl":
		return domain.IconURL(), true

	case "imageUrl":
		return domain.ImageURL(), true

	case "mlsGroupIds":
		return domain.MLSGroupIDs.Join(","), true
	}

	return "", false
}
