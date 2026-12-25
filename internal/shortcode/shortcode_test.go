package shortcode

import "testing"

// TestGenerateUniqueLeavesAFullLength: the codes of deleted links are never
// released, so every code of a short length can be in use.
func TestGenerateUniqueLeavesAFullLength(t *testing.T) {
	code, err := GenerateUnique(MinLength, func(code string) (bool, error) { return len(code) == MinLength, nil })
	if err != nil {
		t.Fatalf("GenerateUnique: %v", err)
	}
	if len(code) != MinLength+1 {
		t.Errorf("code %q, want one of length %d", code, MinLength+1)
	}
}
