package elfscan

import (
	"debug/elf"
	"strings"
	"testing"
)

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

func TestParseVerDef(t *testing.T) {
	var ef *elf.File
	var err error
	for _, cand := range []string{"/lib/x86_64-linux-gnu/libc.so.6", "/usr/lib/libc.so.6", "/lib64/libc.so.6"} {
		ef, err = elf.Open(cand)
		if err == nil {
			defer ef.Close()
			break
		}
	}
	if ef == nil {
		t.Skip("libc.so.6 not found in standard paths")
	}
	vers := parseVerDef(ef)
	foundGlibc := false
	for _, v := range vers {
		if strings.HasPrefix(v, "GLIBC_2.") {
			foundGlibc = true
			break
		}
	}
	if !foundGlibc {
		t.Fatalf("expected GLIBC_2.* symbol versions from libc.so.6, got %v", vers)
	}
	t.Logf("found %d defined symbol versions on libc.so.6 (sample: %v)", len(vers), vers[:minInt(len(vers), 5)])
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
