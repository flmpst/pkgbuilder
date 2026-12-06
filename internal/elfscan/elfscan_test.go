package elfscan

import "testing"

func TestPickHighestSymVersion(t *testing.T) {
	vers := []string{"GLIBC_2.2.5", "GLIBC_2.34", "GLIBC_2.44", "GLIBC_2.17"}
	got := pickHighestSymVersion(vers)
	if got != "GLIBC_2.44" {
		t.Fatalf("got %q, want GLIBC_2.44", got)
	}
}

func TestStripSymVersion(t *testing.T) {
	got := stripSymVersion("libc.so.6(GLIBC_2.44)(x86_64)")
	if got != "libc.so.6(x86_64)" {
		t.Fatalf("got %q, want libc.so.6(x86_64)", got)
	}
}
