package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The first-run checklist uses the same owner-only picker as the admin page.
// Keep only one theme mutation action, which validates that a theme is installed.
func TestStartupUsesGuardedAdminThemePicker(t *testing.T) {
	templates := loadProfileTabsTemplates(t, nil)
	startup := templates.templatePrep["admin-startup"]
	page := startup.HTMLTemplate.Lookup("page")
	require.NotNil(t, page)
	source := page.Tree.Root.String()
	require.Contains(t, source, `hx-get="/admin/domain/themes"`)
	require.NotContains(t, source, "/startup/choose")
	require.NotContains(t, startup.Actions, "choose-theme")
	require.NotContains(t, startup.Actions, "choose")
	admin := templates.templatePrep["admin-domain"]
	require.Contains(t, admin.Actions, "themes")
	require.Contains(t, admin.Actions, "theme-confirm")
	require.Contains(t, admin.Actions, "theme-switch")
}
