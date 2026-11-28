package ids

import "testing"

func TestGeneratorsAndValidators(t *testing.T) {
	tests := []struct {
		name  string
		gen   func() string
		valid func(string) bool
	}{
		{"session", NewSession, ValidSession},
		{"topic", NewTopic, ValidTopic},
		{"viz", NewViz, ValidViz},
		{"asset", NewAsset, ValidAsset},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seen := map[string]bool{}
			for range 32 {
				id := tt.gen()
				if !tt.valid(id) {
					t.Fatalf("generated invalid id %q", id)
				}
				if seen[id] {
					t.Fatalf("duplicate id %q", id)
				}
				seen[id] = true
			}
		})
	}

	if seg := NewSegment(); len(seg) < 10 {
		t.Fatalf("unexpected segment id %q", seg)
	}
}

func TestInvalidIDs(t *testing.T) {
	bad := []string{"", "s_", "x_abc", "v_abc-def", "t_123_456", "a_!@#"}
	for _, id := range bad {
		if ValidSession(id) || ValidTopic(id) || ValidViz(id) || ValidAsset(id) {
			t.Errorf("expected %q to be invalid", id)
		}
	}
}
