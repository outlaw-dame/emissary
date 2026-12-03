package queries

import (
	"reflect"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestRemoteProfileFields_WritesEveryField pins that one read of an actor writes (or removes) every field
// the model stores, so recommendableCriteria can filter on any of them.  FEP-268d's searchable and
// FEP-5e53's robots fields were once filtered on but never written, so the query passed every profile.
func TestRemoteProfileFields_WritesEveryField(t *testing.T) {

	// Fields that this write never owns: the identity, the per-source map, and the journal
	notWritten := map[string]bool{"_id": true, "actorId": true, "sources": true}

	for _, profile := range []model.RemoteProfile{remoteProfileAllSet(), {}} {

		set, unset := remoteProfileFields(&profile, 1)

		profileType := reflect.TypeOf(profile)

		for index := 0; index < profileType.NumField(); index++ {

			tag := strings.Split(profileType.Field(index).Tag.Get("bson"), ",")[0]

			if (tag == "") || notWritten[tag] {
				continue
			}

			_, inSet := set[tag]
			_, inUnset := unset[tag]
			require.True(t, inSet || inUnset, "field %q is neither set nor unset", tag)
			require.False(t, inSet && inUnset, "field %q is both set and unset", tag)
		}
	}
}

// TestRemoteProfileFields_ConsentSignals stores the FEP-268d and FEP-5e53 signals only while published
func TestRemoteProfileFields_ConsentSignals(t *testing.T) {

	profile := remoteProfileAllSet()
	set, unset := remoteProfileFields(&profile, 1)

	require.Equal(t, false, set["searchable"])
	require.Equal(t, true, set["isRobotsRefused"])
	require.Equal(t, true, set["hasPrivacyControl"])
	require.Equal(t, []string{"noai"}, set["robots"])
	require.NotContains(t, unset, "searchable")

	empty := model.RemoteProfile{}
	set, unset = remoteProfileFields(&empty, 1)

	for _, name := range []string{"searchable", "isRobotsRefused", "hasPrivacyControl", "robots"} {
		require.NotContains(t, set, name)
		require.Contains(t, unset, name, "an actor that stopped publishing %s must not keep its old value", name)
	}
}

// remoteProfileAllSet returns a profile with every optional consent signal present
func remoteProfileAllSet() model.RemoteProfile {

	no := false

	return model.RemoteProfile{
		Discoverable:      &no,
		Indexable:         &no,
		CanFeature:        &no,
		Searchable:        &no,
		Robots:            []string{"noai"},
		IsRobotsRefused:   true,
		HasPrivacyControl: true,
		UnavailableCode:   404,
	}
}
