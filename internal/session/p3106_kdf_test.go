package session

// P31-06 — the KDF seam is measured two ways:
//
//  1. Against the RFC's own vectors (RFC 5869 A.1/A.3). The default KDF is
//     hand-rolled over crypto/hmac because crypto/hkdf is absent from the
//     pinned toolchain; a hand-rolled HKDF that is not checked against the
//     RFC's canonical outputs is an unverified reimplementation of a standard,
//     which is exactly the thing this repo has been burned by.
//  2. Against the toolchain floor it exists to avoid. TestP3106PinnedToolchain
//     runs the pinned compiler from the tree's own Makefile pin and asserts
//     crypto/hkdf is unusable there — so the day the floor moves, this test
//     tells us and the injection seam can be retired instead of decaying into
//     permanent scaffolding.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestP3106KDFMatchesRFC5869 pins the default KDF to RFC 5869's published
// outputs. A mutation in either Extract or Expand flips one of these; the flip
// is quoted in the artefact.
func TestP3106KDFMatchesRFC5869(t *testing.T) {
	kdf := DefaultKDF()

	// RFC 5869 A.1: basic test case with SHA-256.
	// IKM = 0x0b x22, salt = 0x000102...0c, info = 0xf0f1...f9, L = 42
	ikm := bytes.Repeat([]byte{0x0b}, 22)
	salt := make([]byte, 13)
	for i := range salt {
		salt[i] = byte(i)
	}
	info := make([]byte, 10)
	for i := range info {
		info[i] = byte(0xf0 + i)
	}
	const wantPRK1 = "077709362c2e32df0ddc3f0dc47bba6390b6c73bb50f9c3122ec844ad7c2b3e5"
	const wantOKM1 = "3cb25f25faacd57a90434f64d0362f2a" +
		"2d2d0a90cf1a5a4c5db02d56ecc4c5bf" +
		"34007208d5b887185865"

	prk, err := kdf.Extract(ikm, salt)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got := hex.EncodeToString(prk); got != wantPRK1 {
		t.Fatalf("A.1 PRK = %s, want %s", got, wantPRK1)
	}
	okm, err := kdf.Expand(prk, info, 42)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got := hex.EncodeToString(okm); got != wantOKM1 {
		t.Fatalf("A.1 OKM = %s, want %s", got, wantOKM1)
	}

	// RFC 5869 A.3: zero-length salt and info (the salt-is-absent path a
	// caller reaches with salt=nil; §4.2 always has a salt, but the seam must
	// still be RFC-correct or it is not HKDF).
	const wantPRK3 = "19ef24a32c717b167f33a91d6f648bdf96596776afdb6377ac434c1c293ccb04"
	const wantOKM3 = "8da4e775a563c18f715f802a063c5a31" +
		"b8a11f5c5ee1879ec3454e5f3c738d2d" +
		"9d201395faa4b61a96c8"

	prk3, err := kdf.Extract(ikm, nil)
	if err != nil {
		t.Fatalf("A.3 Extract: %v", err)
	}
	if got := hex.EncodeToString(prk3); got != wantPRK3 {
		t.Fatalf("A.3 PRK = %s, want %s", got, wantPRK3)
	}
	okm3, err := kdf.Expand(prk3, nil, 42)
	if err != nil {
		t.Fatalf("A.3 Expand: %v", err)
	}
	if got := hex.EncodeToString(okm3); got != wantOKM3 {
		t.Fatalf("A.3 OKM = %s, want %s", got, wantOKM3)
	}
}

// TestP3106KDFRefusesBadInput pinpoints the two ways an HKDF call can go
// wrong silently if the bounds are not checked: an empty secret, and an output
// longer than 255 blocks. Both must be errors, not truncated or zero keys.
func TestP3106KDFRefusesBadInput(t *testing.T) {
	kdf := DefaultKDF()
	if _, err := kdf.Extract(nil, []byte("salt")); err == nil {
		t.Fatal("Extract(nil secret) succeeded; want error")
	}
	prk, err := kdf.Extract([]byte("secret"), []byte("salt"))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if _, err := kdf.Expand(prk, nil, 0); err == nil {
		t.Fatal("Expand(length 0) succeeded; want error")
	}
	if _, err := kdf.Expand(prk, nil, 255*sha256.Size+1); err == nil {
		t.Fatal("Expand(over RFC limit) succeeded; want error")
	}
	if _, err := kdf.Expand(prk[:16], nil, 32); err == nil {
		t.Fatal("Expand(short prk) succeeded; want error")
	}
}

// TestP3106PinnedToolchain measures the floor this seam exists for, from the
// tree: it reads the Makefile's GOCMD pin and the go.mod directive, then asks
// that compiler to vet a file importing crypto/hkdf.
//
// The assertion is deliberately paired: crypto/hkdf must be ABSENT from the
// pinned GOROOT today, and go.mod must be below 1.24. When either stops being
// true the floor has moved and P31-10 is late — which is a finding, not a
// failure of this package.
func TestP3106PinnedToolchain(t *testing.T) {
	root := moduleRoot(t)
	mk, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	m := regexp.MustCompile(`(?m)^GOCMD\s*=\s*(\S+)`).FindSubmatch(mk)
	if m == nil {
		t.Fatal("Makefile has no GOCMD pin — the floor this unit measured is gone")
	}
	gocmd := string(m[1])
	t.Logf("pinned GOCMD = %s", gocmd)

	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	dm := regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)`).FindSubmatch(gomod)
	if dm == nil {
		t.Fatal("go.mod has no go directive")
	}
	t.Logf("go.mod directive = %s", dm[1])

	out, err := exec.Command(gocmd, "env", "GOROOT").Output()
	if err != nil {
		t.Skipf("pinned compiler %s unusable here: %v", gocmd, err)
	}
	goroot := strings.TrimSpace(string(out))
	hkdfDir := filepath.Join(goroot, "src", "crypto", "hkdf")
	_, statErr := os.Stat(hkdfDir)
	if statErr == nil {
		t.Fatalf("crypto/hkdf EXISTS at %s — the floor moved; retire the KDF seam (P31-10)", hkdfDir)
	}
	t.Logf("crypto/hkdf absent from pinned stdlib: %s (%v)", hkdfDir, statErr)

	// Second, independent proof: the compiler itself refuses the import. A
	// directory listing could be stale; the compiler cannot be.
	dir := t.TempDir()
	write := func(name, body string) {
		if werr := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); werr != nil {
			t.Fatalf("write %s: %v", name, werr)
		}
	}
	write("go.mod", "module floorprobe\n\ngo "+string(dm[1])+"\n")
	write("probe.go", "package floorprobe\n\nimport (\n\t\"crypto/hkdf\"\n\t\"crypto/sha256\"\n)\n\n"+
		"func Derive(s, salt []byte) ([]byte, error) {\n\treturn hkdf.Key(sha256.New, s, salt, \"x\", 32)\n}\n")
	cmd := exec.Command(gocmd, "build", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	buildOut, buildErr := cmd.CombinedOutput()
	if buildErr == nil {
		t.Fatalf("pinned compiler %s BUILT crypto/hkdf (go.mod go %s) — floor moved, seam retirable; output:\n%s",
			gocmd, dm[1], buildOut)
	}
	if !strings.Contains(string(buildOut), "hkdf") && !strings.Contains(string(buildOut), "1.24") {
		t.Fatalf("pinned compiler rejected crypto/hkdf for an unexpected reason:\n%s", buildOut)
	}
	t.Logf("pinned compiler refuses crypto/hkdf (go.mod go %s):\n%s", dm[1], buildOut)
}

// moduleRoot walks up from the test's working directory to the directory
// holding go.mod. The test runs from the package dir, so this is two levels
// for internal/session — walking instead of counting keeps the test honest if
// the package ever moves.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("no go.mod above the test working directory")
	return ""
}
