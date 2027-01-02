package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestServerActors_Images pins the shape of "icon" and "image" on the two actors that stand for this
// server.  buzzrelay parses "icon" into a struct with a required "url", and refuses every Follow from an
// actor whose icon is a bare URL, so the JSON is read back here the way that relay reads it.
func TestServerActors_Images(t *testing.T) {

	domainService, session := newTestDomainService(t, "example.com")
	domainService.publish(storeTestDomain(t, session, "example.com"))

	searchDomainService := SearchDomain{host: "https://example.com", domainService: domainService}

	check := func(name string, document any, err error) {
		t.Run(name, func(t *testing.T) {

			require.NoError(t, err)

			encoded, err := json.Marshal(document)
			require.NoError(t, err)

			actor := struct {
				Icon  *struct{ Type, URL string }
				Image *struct{ Type, URL string }
			}{}

			require.NoError(t, json.Unmarshal(encoded, &actor))
			require.NotNil(t, actor.Icon)
			require.Equal(t, "Image", actor.Icon.Type)
			require.Equal(t, domainService.Cached().IconURL(), actor.Icon.URL)
			require.NotNil(t, actor.Image)
			require.Equal(t, "Image", actor.Image.Type)
			require.NotEmpty(t, actor.Image.URL)
		})
	}

	application, err := domainService.GetJSONLD(session)
	check("application", application, err)

	search, err := searchDomainService.GetJSONLD(session)
	check("search", search, err)
}
