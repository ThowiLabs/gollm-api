package admin

import "testing"

// Monthly caps are optional: empty must save as no cap (0), never
// block the owner who does not know a provider's limits.
func TestCapValueOptional(t *testing.T) {
	if got := capValue(nil); got != 0 {
		t.Fatalf("empty cap = %d, want 0 (sin límite)", got)
	}
	zero, five, negative := int64(0), int64(5), int64(-3)
	if capValue(&zero) != 0 || capValue(&five) != 5 || capValue(&negative) != 0 {
		t.Fatal("capValue conversion")
	}
	if capLabel(nil) != "sin límite" || capLabel(&zero) != "sin límite" || capLabel(&five) != "5" {
		t.Fatal("capLabel")
	}
}
