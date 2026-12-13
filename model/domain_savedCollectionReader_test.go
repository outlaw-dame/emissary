package model

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestDomain_SavedCollectionReader is off unless asked, and holds every limit between 1 and its ceiling
func TestDomain_SavedCollectionReader(t *testing.T) {

	domain := func(data mapof.String) Domain {
		result := NewDomain()
		result.Data = data
		return result
	}

	t.Run("off and conservative by default", func(t *testing.T) {
		settings := domain(nil).SavedCollectionReader()
		require.False(t, settings.Enabled)
		require.Equal(t, SavedCollectionReaderSettings{MaxMembers: 30, MaxPerHost: 5, MaxPages: 2, MaxItems: 20, MaxSaved: 10}, settings)
	})

	t.Run("only the word on turns it on", func(t *testing.T) {
		for value, want := range map[string]bool{"on": true, " ON ": true, "": false, "off": false, "true": false, "1": false, "none": false, "yes": false} {
			settings := domain(mapof.String{DomainDataSavedCollectionReader: value}).SavedCollectionReader()
			require.Equal(t, want, settings.Enabled, "value %q", value)
		}
	})

	t.Run("overrides are clamped", func(t *testing.T) {

		settings := domain(mapof.String{
			DomainDataSavedCollectionMaxMembers: "9999999",
			DomainDataSavedCollectionMaxPerHost: "0",
			DomainDataSavedCollectionMaxPages:   "-4",
			DomainDataSavedCollectionMaxItems:   "49",
			DomainDataSavedCollectionMaxSaved:   "500",
		}).SavedCollectionReader()

		require.Equal(t, 200, settings.MaxMembers)
		require.Equal(t, 1, settings.MaxPerHost)
		require.Equal(t, 1, settings.MaxPages)
		require.Equal(t, 49, settings.MaxItems)
		require.Equal(t, 20, settings.MaxSaved)
	})

	t.Run("a value that is not a number falls back to the default", func(t *testing.T) {

		settings := domain(mapof.String{
			DomainDataSavedCollectionMaxMembers: "lots",
			DomainDataSavedCollectionMaxPerHost: "",
			DomainDataSavedCollectionMaxPages:   "2.5",
			DomainDataSavedCollectionMaxItems:   "99999999999999999999999",
			DomainDataSavedCollectionMaxSaved:   "many",
		}).SavedCollectionReader()

		require.Equal(t, 30, settings.MaxMembers)
		require.Equal(t, 5, settings.MaxPerHost)
		require.Equal(t, 2, settings.MaxPages)
		require.Equal(t, 20, settings.MaxItems)
		require.Equal(t, 10, settings.MaxSaved)
	})
}
