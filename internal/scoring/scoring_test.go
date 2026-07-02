package scoring

import "testing"

func TestMixedTokens(t *testing.T) {
	got := MixedTokens("今天 we review product roadmap.")
	want := []string{"今", "天", "we", "review", "product", "roadmap"}
	if len(got) != len(want) {
		t.Fatalf("len mismatch: got %#v want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("token %d: got %q want %q", i, got[i], want[i])
		}
	}
}

func TestCompute(t *testing.T) {
	scores := Compute("hello world", "hello")
	if scores.WER != 0.5 {
		t.Fatalf("WER got %v want 0.5", scores.WER)
	}
}
