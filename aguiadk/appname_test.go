package aguiadk

import "testing"

// Stored memories are filed under this value, so a new one orphans them all.
func TestAppNameIsTheStoredLiteral(t *testing.T) {
	if AppName != "aguiadk" {
		t.Errorf("AppName = %q, want %q", AppName, "aguiadk")
	}
}
