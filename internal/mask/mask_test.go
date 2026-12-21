package mask

import "testing"

func TestMask(t *testing.T) {
	m := New([]string{"s3cr3t-valor", "s3cr3t", "", "ab"})
	got := m.Mask("clave=s3cr3t-valor y s3cr3t, ab\n")
	want := "clave=[MASKED] y [MASKED], ab\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	var none *Masker
	if none.Mask("x") != "x" {
		t.Fatal("nil masker")
	}
}
