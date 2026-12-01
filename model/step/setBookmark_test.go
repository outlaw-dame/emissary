package step

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestSetBookmark verifies that a "set-bookmark" step parses, with or without its attributes
func TestSetBookmark(t *testing.T) {

	step, err := NewSetBookmark(mapof.Any{}, nil)
	require.NoError(t, err)
	require.NotNil(t, step.URL)
	require.NotNil(t, step.Value)
	require.Equal(t, "set-bookmark", step.Name())
	require.Equal(t, "", step.RequiredModel())
	require.Equal(t, []string{}, step.RequiredStates())
	require.Equal(t, []string{}, step.RequiredRoles())

	_, err = NewSetBookmark(mapof.Any{"url": "{{.Data `url`}}", "value": "true"}, nil)
	require.NoError(t, err)

	_, err = NewSetBookmark(mapof.Any{"url": "{{ .Unclosed"}, nil)
	require.Error(t, err)
}
