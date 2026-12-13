package view

import "testing"

// The empty listing's ID, an empty directory's ID, is the C4 ID of zero
// bytes: a fixed value, whichever core the operator is built against.
func TestTheEmptyListingIsTheIDOfZeroBytes(t *testing.T) {
	const zeroBytes = "c459dsjfscH38cYeXXYogktxf4Cd9ibshE3BHUo6a58hBXmRQdZrAkZzsWcbWtDg5oQstpDuni4Hirj75GEmTc1sFT"
	if got := EmptyID().String(); got != zeroBytes {
		t.Fatalf("EmptyID() = %s, want the C4 ID of zero bytes %s", got, zeroBytes)
	}
}
