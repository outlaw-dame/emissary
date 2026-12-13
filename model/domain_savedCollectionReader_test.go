package model

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestDomain_SavedCollectionReader is on unless the domain says off, and holds every limit between 1 and its ceiling
func TestDomain_SavedCollectionReader(t *testing.T) {

	domain := func(data mapof.String) Domain {
		result := NewDomain()
		result.Data = data
		return result
	}

	defaults := SavedCollectionReaderSettings{Enabled: true, MaxMembers: 30, MaxPerHost: 5, MaxPages: 2, MaxItems: 20, MaxSaved: 10}

	t.Run("on by default, with conservative limits", func(t *testing.T) {
		require.Equal(t, defaults, domain(nil).SavedCollectionReader())
		require.Equal(t, defaults, domain(mapof.String{}).SavedCollectionReader())
		require.Equal(t, defaults, NewDomain().SavedCollectionReader())
		require.Equal(t, defaults, domain(mapof.String{DomainDataSavedCollectionReader: ""}).SavedCollectionReader())
		require.Equal(t, defaults, domain(mapof.String{DomainDataSavedCollectionReader: "   "}).SavedCollectionReader())
	})

	t.Run("explicit on stays on", func(t *testing.T) {
		for _, value := range []string{"on", " ON ", "On", "true", "yes", "1", "enabled"} {
			require.Equal(t, defaults, domain(mapof.String{DomainDataSavedCollectionReader: value}).SavedCollectionReader(), "value %q", value)
		}
	})

	t.Run("only the off words turn it off", func(t *testing.T) {
		for _, value := range []string{"off", "OFF", " Off ", "false", "False", "no", "NO", "0", "disabled", "\tDisabled\n"} {
			settings := domain(mapof.String{DomainDataSavedCollectionReader: value}).SavedCollectionReader()
			require.False(t, settings.Enabled, "value %q", value)

			// Turning it off never changes a limit
			settings.Enabled = true
			require.Equal(t, defaults, settings, "value %q", value)
		}
	})

	t.Run("a typo or an unknown word does not turn it off", func(t *testing.T) {
		for _, value := range []string{"of", "offf", "nope", "00", "-1", "none", "disable", "off please"} {
			require.True(t, domain(mapof.String{DomainDataSavedCollectionReader: value}).SavedCollectionReader().Enabled, "value %q", value)
		}
	})

	t.Run("off keeps the limits it was given", func(t *testing.T) {
		settings := domain(mapof.String{DomainDataSavedCollectionReader: "off", DomainDataSavedCollectionMaxMembers: "7", DomainDataSavedCollectionMaxPerHost: "999"}).SavedCollectionReader()
		require.False(t, settings.Enabled)
		require.Equal(t, 7, settings.MaxMembers)
		require.Equal(t, 20, settings.MaxPerHost)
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

// TestDomain_SavedCollectionReaderUnrecognized reports only a value that is neither an on word nor an off word
func TestDomain_SavedCollectionReaderUnrecognized(t *testing.T) {

	value := func(text string) string {
		result := NewDomain()
		result.Data = mapof.String{DomainDataSavedCollectionReader: text}
		return result.SavedCollectionReaderUnrecognized()
	}

	for _, recognized := range []string{"", "  ", "on", "ON", "true", "yes", "1", "enabled", "off", " Off ", "false", "no", "0", "disabled"} {
		require.Empty(t, value(recognized), recognized)
	}

	for _, typo := range []string{"disable", "none", "n", "of", "offf", "2"} {
		require.Equal(t, typo, value(typo))
		require.True(t, func() bool {
			result := NewDomain()
			result.Data = mapof.String{DomainDataSavedCollectionReader: typo}
			return result.SavedCollectionReader().Enabled
		}(), "an unrecognized value keeps the reader on: "+typo)
	}

	require.Empty(t, NewDomain().SavedCollectionReaderUnrecognized(), "no data at all")
}
