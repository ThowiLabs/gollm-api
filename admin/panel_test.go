package admin_test

import (
	"testing"

	"halogenhq.dev/halogen/halogentest"

	"app/admin"
)

// TestThePanelBoots fails on what would stop the panel from booting: its
// resources' and pages' slugs, what each resource's declarations get wrong,
// its render hooks, its Content Security Policy and its plugins.
func TestThePanelBoots(t *testing.T) {
	halogentest.AssertPanelBoots(t, admin.Panel())
}
